package guest

// The guest files: that they parse, and what bake-tools.sh does with a fake
// mise.

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func examples(t *testing.T, pattern string) []string {
	found, err := filepath.Glob(filepath.Join("..", "examples", "setup", pattern))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func needBash(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil || runtime.GOOS == "windows" {
		t.Skip("bash is not installed")
	}
}

func TestShellScriptsParse(t *testing.T) {
	needBash(t)
	scripts := append([]string{"linux-base.sh", "bake-tools.sh", "job-agent.sh", "macos-base.sh", "homeci-status.sh"},
		examples(t, "*.sh")...)
	for _, script := range scripts {
		if output, err := exec.Command("bash", "-n", script).CombinedOutput(); err != nil {
			t.Fatalf("%s: %s", script, output)
		}
	}
}

func TestPowerShellIsASCII(t *testing.T) {
	// Windows PowerShell 5.1 reads a .ps1 with no BOM in the ANSI code page.
	own, _ := filepath.Glob("*.ps1")
	for _, script := range append(own, examples(t, "*.ps1")...) {
		data, err := os.ReadFile(script)
		if err != nil {
			t.Fatal(err)
		}
		for i, b := range data {
			if b > 0x7f {
				t.Fatalf("%s: byte %d is not ASCII", script, i)
			}
		}
	}
}

func TestEveryGuestFileIsEmbedded(t *testing.T) {
	entries, err := Files.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var embedded []string
	for _, entry := range entries {
		embedded = append(embedded, entry.Name())
	}
	files, _ := os.ReadDir(".")
	for _, file := range files {
		if !strings.HasSuffix(file.Name(), ".go") && !slices.Contains(embedded, file.Name()) {
			t.Fatalf("%s is not embedded", file.Name())
		}
	}
}

// fakeMise can install everything except a tool or package named missing,
// and its SDK manager knows one NDK and exits with 0 for any other, as the
// real one. It writes the config of a package install.
const fakeMise = `#!/bin/bash
echo "$@" >> "$0.calls"
case "$*" in
  "-C "*" bootstrap packages apply --yes")
    grep '=' "$2/mise.toml" >> "$0.calls"
    if grep -q missing "$2/mise.toml"; then exit 1; fi ;;
  "where missing@"*) exit 1 ;;
  "where android-sdk@"*) echo "$0.sdk"; exit ;;
  install*missing*) echo "mise ERROR" >&2; exit 1 ;;
  *"sdkmanager --sdk_root=$0.sdk ndk;28.2.1") mkdir -p "$0.sdk/ndk/28.2.1" ;;
esac
echo "mise output"
`

func bake(t *testing.T, tools []string) ([]string, []string) {
	needBash(t)
	folder := t.TempDir()
	mise := filepath.Join(folder, "mise")
	if err := os.WriteFile(mise, []byte(fakeMise), 0o755); err != nil {
		t.Fatal(err)
	}
	recorded := filepath.Join(folder, "tools.txt")
	text := ""
	for _, tool := range tools {
		text += tool + "\n"
	}
	if err := os.WriteFile(recorded, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("bash", "bake-tools.sh", recorded)
	command.Env = []string{"PATH=" + folder + ":/usr/bin:/bin", "HOMECI_XCODE=27.3.0"}
	output, err := command.Output()
	if err != nil {
		t.Fatalf("bake-tools.sh: %v", err)
	}
	calls, _ := os.ReadFile(mise + ".calls")
	return lines(string(output)), lines(string(calls))
}

func lines(text string) []string {
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func TestOneInstallAndALineForEachTool(t *testing.T) {
	rust := `rust[components="clippy,rustfmt",targets="wasm32-unknown-unknown"]@1.100.1`
	output, calls := bake(t, []string{"missing@1.0.0", "ruby@4.0.10", rust})
	if !slices.Equal(output, []string{"not installed: missing@1.0.0", "baked ruby@4.0.10", "baked " + rust}) ||
		calls[0] != "install --system missing@1.0.0 ruby@4.0.10 "+rust {
		t.Fatalf("%q %q", output, calls)
	}
}

func TestNDKIsInstalledIntoTheSDKByItsOwnManager(t *testing.T) {
	output, calls := bake(t, []string{"android-ndk@28.2.1", "android-ndk@28.9.9", "android-sdk@24.0", "just@1.58.0"})
	if !slices.Equal(output, []string{"baked android-sdk@24.0", "baked just@1.58.0", "baked android-ndk@28.2.1",
		"not installed: android-ndk@28.9.9"}) || calls[0] != "install --system android-sdk@24.0 just@1.58.0" {
		t.Fatalf("%q %q", output, calls)
	}
}

func TestNothingRecordedRunsNothing(t *testing.T) {
	output, calls := bake(t, nil)
	if !slices.Equal(output, []string{"no job has recorded a tool or package"}) || calls != nil {
		t.Fatalf("%q %q", output, calls)
	}
}

func TestEachPackageInstallsFromItsOwnConfigBeforeTheTools(t *testing.T) {
	output, calls := bake(t, []string{"package apt:missing", "package apt:curl=1:8.5.0-2ubuntu10~24.04",
		"package brew:openssl@3", "jq@1.7.1"})
	if !slices.Equal(output, []string{"not installed: package apt:missing",
		"baked package apt:curl=1:8.5.0-2ubuntu10~24.04", "baked package brew:openssl@3", "baked jq@1.7.1"}) {
		t.Fatalf("output %q", output)
	}
	var configs []string
	last := 0
	for i, call := range calls {
		if strings.Contains(call, " = ") {
			configs, last = append(configs, call), i
		}
	}
	if !slices.Equal(configs, []string{`"apt:missing" = "latest"`, `"apt:curl" = "1:8.5.0-2ubuntu10~24.04"`,
		`"brew:openssl@3" = "latest"`}) || slices.Index(calls, "install --system jq@1.7.1") < last {
		t.Fatalf("calls %q", calls)
	}
}

func TestXcodeIsBakedWithTheVersionOfTheImage(t *testing.T) {
	output, _ := bake(t, []string{`xcode[platforms=["iOS","iOS@26.0"]]@27.2.0`, "xcodegen@2.44.1", "xcode@27.2.0"})
	if !slices.Equal(output, []string{`baked xcode[platforms=["iOS","iOS@26.0"]]@27.3.0`, "baked xcodegen@2.44.1",
		"baked xcode@27.3.0"}) {
		t.Fatalf("%q", output)
	}
}
