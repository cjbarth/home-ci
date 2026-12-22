package homeci

// What prepareHost checks and installs on each host.

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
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
