package homeci

// What prepareHost checks and installs on each host.

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

type windowsPrepare struct {
	ready   bool
	err     error
	scripts []string
	winget  []string
}

func prepareWindowsWith(t *testing.T, found P) windowsPrepare {
	var result windowsPrepare
	ps := replacePowerShell(t, func(script string, params P) (any, error) {
		if script == windowsCheck {
			return found, nil
		}
		return nil, nil
	})
	saved := wingetInstall
	wingetInstall = func(pkg, installed string, extra ...string) error {
		result.winget = append(result.winget, pkg)
		return nil
	}
	defer func() { wingetInstall = saved }()
	quiet(t)
	result.ready, result.err = prepareWindows()
	result.scripts = ps.scripts()
	return result
}

// quiet sends what the code prints to nowhere while a test runs.
func quiet(t *testing.T) {
	saved := os.Stdout
	null, err := os.Open(os.DevNull)
	must(t, err)
	os.Stdout = null
	t.Cleanup(func() {
		os.Stdout = saved
		null.Close()
	})
}

func TestAPCWithoutHyperVIsToldWhichEditionsHaveIt(t *testing.T) {
	if r := prepareWindowsWith(t, P{"hyperv": "", "virtualization": true}); r.err == nil ||
		!strings.Contains(r.err.Error(), "Windows 11 Pro") {
		t.Fatalf("error %v", r.err)
	}
}

func TestVirtualizationOffInTheFirmwareSaysWhereToTurnItOn(t *testing.T) {
	if r := prepareWindowsWith(t, P{"hyperv": "Disabled", "virtualization": false}); r.err == nil ||
		!strings.Contains(r.err.Error(), "UEFI or BIOS") {
		t.Fatalf("error %v", r.err)
	}
}

func TestHyperVIsTurnedOnAndWindowsMustRestart(t *testing.T) {
	r := prepareWindowsWith(t, P{"hyperv": "Disabled", "virtualization": true})
	// Before the restart, so that one run at the PC does all that needs winget.
	if r.ready || r.err != nil || !slices.Contains(r.scripts, enableHyperV) || len(r.winget) != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestAPendingRestartIsNotTurnedOnAgain(t *testing.T) {
	r := prepareWindowsWith(t, P{"hyperv": "EnablePending", "virtualization": true})
	if r.ready || r.err != nil || slices.Contains(r.scripts, enableHyperV) {
		t.Fatalf("%+v", r)
	}
}

func TestAReadyPCGetsItsTools(t *testing.T) {
	r := prepareWindowsWith(t, P{"hyperv": "Enabled", "virtualization": true})
	if !r.ready || r.err != nil || !slices.Equal(r.winget, []string{"starkSV.msdl"}) {
		t.Fatalf("%+v", r)
	}
}

func TestWingetInstallsOnlyWhatIsMissing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake winget is a shell script")
	}
	folder := t.TempDir()
	here := filepath.Join(folder, "here.exe")
	must(t, os.WriteFile(here, nil, 0o644))
	calls := filepath.Join(folder, "calls")
	t.Setenv("PATH", folder)
	must(t, winget("A.Here", here))
	if err := winget("B.Missing", filepath.Join(folder, "missing.exe")); err == nil || !strings.Contains(err.Error(), "winget is missing") {
		t.Fatalf("error %v", err)
	}
	fakeProgram(t, "winget", `echo "$*" > "`+calls+`"; exit 1`)
	quiet(t)
	err := winget("B.Missing", filepath.Join(folder, "missing.exe"), "--scope", "machine")
	if err == nil || !strings.Contains(err.Error(), "B.Missing") || !strings.Contains(err.Error(), "SSH") {
		t.Fatalf("error %v", err)
	}
	if args, _ := os.ReadFile(calls); !strings.Contains(string(args), "--scope machine") {
		t.Fatalf("args %q", args)
	}
}

// fakeBrew is a Homebrew whose list fails for the formulas not in $INSTALLED.
const fakeBrew = `echo "brew $*" >> "$CALLS"
if [ "$1" = list ]; then
  case " $INSTALLED " in *" $3 "*) exit 0 ;; *) exit 1 ;; esac
fi
`

type macPrepare struct {
	t       *testing.T
	calls   string
	softnet string
}

func newMacPrepare(t *testing.T, version string) *macPrepare {
	if runtime.GOOS == "windows" {
		t.Skip("the fake Homebrew is a shell script")
	}
	m := &macPrepare{t: t, calls: filepath.Join(t.TempDir(), "calls")}
	t.Setenv("CALLS", m.calls)
	fakeProgram(t, "brew", fakeBrew)
	fakeProgram(t, "sw_vers", "echo "+version)
	fakeProgram(t, "sudo", `echo "sudo $*" >> "$CALLS"`)
	m.softnet = fakeProgram(t, "softnet", "")
	quiet(t)
	return m
}

func (m *macPrepare) run(installed []string, upgrade bool) []string {
	m.t.Setenv("INSTALLED", strings.Join(installed, " "))
	must(m.t, prepareMac(upgrade))
	data, _ := os.ReadFile(m.calls)
	return splitLines(string(data))
}

func TestAnOlderMacOSIsToldToUpdate(t *testing.T) {
	newMacPrepare(t, "15.6")
	if err := prepareMac(false); err == nil || !strings.Contains(err.Error(), "macOS 26 or later") ||
		!strings.Contains(err.Error(), "15.6") {
		t.Fatalf("error %v", err)
	}
}

func TestMissingFormulasAreInstalledAndOthersUpgradedOnABuild(t *testing.T) {
	m := newMacPrepare(t, "26.1")
	calls := m.run([]string{"qemu"}, true)
	if !slices.Contains(calls, "brew install openai/tools/tart") || !slices.Contains(calls, "brew upgrade qemu") ||
		slices.Contains(calls, "brew upgrade openai/tools/tart") {
		t.Fatalf("calls %q", calls)
	}
	os.Remove(m.calls)
	for _, call := range m.run(macFormulas, false) {
		if strings.HasPrefix(call, "brew install") || strings.HasPrefix(call, "brew upgrade") {
			t.Fatalf("call %q", call)
		}
	}
}

func TestSoftnetGetsItsSetuidBitFromSudo(t *testing.T) {
	m := newMacPrepare(t, "26.1")
	softnet, _ := filepath.EvalSymlinks(m.softnet)
	if calls := m.run(macFormulas, false); !slices.Contains(calls, "sudo chmod u+s "+softnet) {
		t.Fatalf("calls %q", calls)
	}
}

func TestSwiftCanBuildXTool(t *testing.T) {
	for _, tc := range []struct {
		output string
		want   bool
	}{
		{"Apple Swift version 6.1.2 (swiftlang-6.1.2)", false},
		{"Apple Swift version 6.2 (swiftlang-6.2)", true},
		{"Swift version 6.10.1", true},
		{"Swift version 7.0", true},
		{"", false},
	} {
		if got := swiftCanBuildXTool(tc.output); got != tc.want {
			t.Errorf("%q: got %v", tc.output, got)
		}
	}
}

func xtoolAuthFixture(t *testing.T, source string) {
	t.Helper()
	dir := filepath.Join(source, "Sources", "XKit", "GrandSlam", "Anisette")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for file, data := range map[string]string{
		"OmnisetteADIProvider.swift": "https://ani.sidestore.io\nclientInfo: clientInfo.clientInfo,\n",
		"ADIDataProvider.swift":      `"mac-omnisette"`,
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPatchXToolAuth(t *testing.T) {
	source := t.TempDir()
	xtoolAuthFixture(t, source)
	if err := patchXToolAuth(source); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(source, "Sources", "XKit", "GrandSlam", "Anisette")
	for file, want := range map[string]string{
		"OmnisetteADIProvider.swift": "https://mac-ani.jkcoxson.com\n" +
			`clientInfo: clientInfo.clientInfo.replacingOccurrences(of: "<macOS;", with: "<Mac OS X;"),` + "\n",
		"ADIDataProvider.swift": `"mac-omnisette-homeci-1"`,
	} {
		data, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil || string(data) != want {
			t.Fatalf("%s: %q, %v", file, data, err)
		}
	}
	if err := patchXToolAuth(source); err == nil {
		t.Fatal("accepted a source tree that does not match the patch")
	}
}

func TestInstallXTool(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Mac host install")
	}
	for _, tc := range []struct {
		name, swift, revision  string
		failBuild, badVersion  bool
		wantClones, wantBuilds int
		wantErr                string
	}{
		{"success", "Swift version 6.2", xtoolRevision, false, false, 1, 1, ""},
		{"old tools", "Swift version 6.1", xtoolRevision, false, false, 0, 0, "Swift 6.2"},
		{"wrong source", "Swift version 6.2", "wrong", false, false, 1, 0, "source revision"},
		{"unexpected patch source", "Swift version 6.2", xtoolRevision, false, false, 1, 0, "authentication patch does not match"},
		{"build failure", "Swift version 6.2", xtoolRevision, true, false, 1, 1, "build failed"},
		{"wrong binary version", "Swift version 6.2", xtoolRevision, false, true, 1, 1, "got \"xtool wrong\""},
		{"startup failure", "Swift version 6.2", xtoolRevision, false, false, 1, 1, "Library not loaded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			binary := iosBinary(root)
			if err := os.MkdirAll(filepath.Dir(binary), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(binary, []byte("xtool old"), 0o755); err != nil {
				t.Fatal(err)
			}
			clones, builds := 0, 0
			var source, binPath string
			b := xtoolBuild{
				read: func(env []string, name string, args ...string) (string, error) {
					switch name {
					case "xcode-select":
						return "/Library/Developer/CommandLineTools", nil
					case "git":
						return tc.revision + "\n", nil
					case "swift":
						if slices.Equal(args, []string{"--version"}) {
							return tc.swift, nil
						}
						if !slices.Equal(args, []string{"build", "--package-path", source, "-c", "release", "--show-bin-path"}) {
							t.Fatalf("unexpected Swift args: %v", args)
						}
						return binPath + "\n", nil
					default:
						data, err := os.ReadFile(name)
						if err == nil && string(data) != "xtool old" {
							if exists(source) {
								t.Fatal("version check still has access to the source tree")
							}
							for _, relative := range []string{"usbmuxd.framework/usbmuxd", "libexample.dylib", "Example.bundle/resource"} {
								if !exists(filepath.Join(filepath.Dir(name), relative)) {
									t.Fatalf("runtime is missing %s", relative)
								}
							}
							if tc.name == "startup failure" {
								return "", errors.New("dyld: Library not loaded")
							}
						}
						return string(data), err
					}
				},
				show: func(_ time.Duration, env []string, name string, args ...string) error {
					switch name {
					case "git":
						clones++
						source = args[len(args)-1]
						if !slices.Equal(args, []string{"clone", "--depth", "1", "--branch", xtoolTag, xtoolRepository, source}) {
							t.Fatalf("unexpected clone: %v", args)
						}
						xtoolAuthFixture(t, source)
						if tc.name == "unexpected patch source" {
							return os.WriteFile(filepath.Join(source, "Sources", "XKit", "GrandSlam", "Anisette", "OmnisetteADIProvider.swift"), []byte("unexpected"), 0o600)
						}
						return nil
					case "swift":
						builds++
						if !slices.Contains(env, "XTOOL_VERSION="+xtoolVersion) || !slices.Contains(env, "XTL_SYSTEM_LIBRARIES=0") {
							t.Fatal("build environment missing")
						}
						data, err := os.ReadFile(filepath.Join(source, "Sources", "XKit", "GrandSlam", "Anisette", "ADIDataProvider.swift"))
						if err != nil || !strings.Contains(string(data), "mac-omnisette-homeci-1") {
							t.Fatalf("source was not patched before compiling: %q, %v", data, err)
						}
						if !slices.Equal(args, []string{"build", "--package-path", source, "-c", "release", "--product", "xtool"}) {
							t.Fatalf("unexpected build: %v", args)
						}
						if tc.failBuild {
							return errors.New("build failed")
						}
						binPath = filepath.Join(source, "build-bin")
						if err := os.MkdirAll(binPath, 0o700); err != nil {
							return err
						}
						version := "xtool " + xtoolVersion
						if tc.badVersion {
							version = "xtool wrong"
						}
						framework := filepath.Join(binPath, "usbmuxd.framework")
						if err := os.MkdirAll(filepath.Join(framework, "Versions", "A"), 0o700); err != nil {
							return err
						}
						if err := os.Symlink("A", filepath.Join(framework, "Versions", "Current")); err != nil {
							return err
						}
						if err := os.Symlink("Versions/Current/usbmuxd", filepath.Join(framework, "usbmuxd")); err != nil {
							return err
						}
						if err := os.Mkdir(filepath.Join(binPath, "Example.bundle"), 0o700); err != nil {
							return err
						}
						for _, relative := range []string{"usbmuxd.framework/Versions/A/usbmuxd", "libexample.dylib", "Example.bundle/resource", "unused.o"} {
							if err := os.WriteFile(filepath.Join(binPath, relative), []byte("fixture"), 0o600); err != nil {
								return err
							}
						}
						return os.WriteFile(filepath.Join(binPath, "xtool"), []byte(version), 0o600)
					case "ditto":
						if len(args) != 2 || filepath.Dir(args[0]) != binPath || filepath.Base(args[0]) != filepath.Base(args[1]) {
							t.Fatalf("unexpected runtime copy: %v", args)
						}
						return exec.Command("cp", "-R", args[0], args[1]).Run()
					default:
						t.Fatalf("unexpected command: %s", name)
						return nil
					}
				},
			}
			err := b.install(root)
			if (err != nil) != (tc.wantErr != "") || err != nil && !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("unexpected error: %v", err)
			}
			want := "xtool " + xtoolVersion
			if tc.wantErr != "" {
				want = "xtool old"
			}
			got, err := os.ReadFile(binary)
			if err != nil || string(got) != want {
				t.Fatalf("installed: %q, %v", got, err)
			}
			if tc.wantErr == "" {
				if err := b.install(root); err != nil {
					t.Fatal(err)
				}
				if info, err := os.Stat(binary); err != nil || info.Mode().Perm() != 0o755 {
					t.Fatalf("wrong installed mode: %v, %v", info, err)
				}
				if target, err := os.Readlink(filepath.Join(filepath.Dir(binary), "usbmuxd.framework", "usbmuxd")); err != nil || target != "Versions/Current/usbmuxd" {
					t.Fatalf("framework link: %q, %v", target, err)
				}
				if exists(filepath.Join(filepath.Dir(binary), "unused.o")) {
					t.Fatal("installed a build object")
				}
			}
			if clones != tc.wantClones || builds != tc.wantBuilds {
				t.Fatalf("clones=%d builds=%d", clones, builds)
			}
			if files, err := os.ReadDir(filepath.Dir(filepath.Dir(binary))); err != nil || len(files) != 1 {
				t.Fatalf("build files not cleaned up: %v, %v", files, err)
			}
		})
	}
}
