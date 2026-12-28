// Package setup tests the setup action, index.js, which runs in a job before
// its steps (docs/images.md, Faster jobs with mise).
package setup

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// The test binary is the fake mise when HOMECI_FAKE_MISE names its folder.
// It answers as mise 2026.12 does, writes each call to calls.txt, and its
// `apply` installs the packages.
func TestMain(m *testing.M) {
	if folder := os.Getenv("HOMECI_FAKE_MISE"); folder != "" {
		os.Exit(fakeMise(folder, os.Args[1:]))
	}
	os.Exit(m.Run())
}

type object = map[string]any

func fakeMise(here string, args []string) int {
	calls, _ := os.OpenFile(filepath.Join(here, "calls.txt"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	fmt.Fprintln(calls, strings.Join(args, " "))
	calls.Close()
	stateFile := filepath.Join(here, "state.json")
	var state struct {
		Packages map[string]struct {
			Available bool     `json:"available"`
			Packages  []object `json:"packages"`
		} `json:"packages"`
	}
	data, _ := os.ReadFile(stateFile)
	json.Unmarshal(data, &state)
	show := func(value any) {
		text, _ := json.Marshal(value)
		fmt.Println(string(text))
	}
	is := func(words ...string) bool { return len(args) >= len(words) && slices.Equal(args[:len(words)], words) }
	switch {
	case is("bootstrap", "packages", "status"):
		show(state.Packages)
	case is("bootstrap", "packages", "apply"):
		for _, info := range state.Packages {
			for _, item := range info.Packages {
				item["state"] = "installed"
			}
		}
		text, _ := json.Marshal(state)
		os.WriteFile(stateFile, text, 0o644)
	case is("env", "--json"):
		show(object{"PATH": "/x", "HELLO": "from mise", "HOME": os.Getenv("HOME")})
	case is("env", "--paths"):
		fmt.Println("/tools/jq\n/tools/rg")
	case is("config", "ls"):
		workspace := filepath.Join(here, "..", "workspace")
		configs := []object{{"path": filepath.Clean(filepath.Join(workspace, "mise.toml")), "tools": []string{"rust"}}}
		if os.Getenv("MISE_ENV") == "test" {
			configs = append([]object{{"path": filepath.Clean(filepath.Join(workspace, "mise.test.toml")), "tools": []string{"rust"}}}, configs...)
		}
		show(configs)
	case is("lock"):
		name := "mise.lock"
		if os.Getenv("MISE_ENV") == "test" {
			name = "mise.test.lock"
		}
		os.WriteFile(filepath.Join(here, "..", "workspace", name), []byte(multiRustLock), 0o644)
	case is("ls"):
		// In mise's order, which a Go map would sort.
		active := func(version string) string {
			return `[{"version": "` + version + `", "installed": true, "active": true}]`
		}
		rust := active("1.100.1")
		if os.Getenv("INPUT_TEST_MULTIPLE") == "true" {
			source := filepath.Clean(filepath.Join(here, "..", "workspace", "mise.toml"))
			if os.Getenv("MISE_ENV") == "test" {
				source = filepath.Clean(filepath.Join(here, "..", "workspace", "mise.test.toml"))
			}
			rust = fmt.Sprintf(`[{"version":"1.100.1","active":true,"installed":true,"source":{"path":%q}},{"version":"stable","active":true,"installed":true,"source":{"path":%q}}]`, source, source)
		}
		fmt.Println(`{"jq": ` + active("1.7.1") + `, "github:BurntSushi/ripgrep": ` + active("14.1.1") +
			`, "rust": ` + rust + `, "xcode": ` + active("27.3.0") + `}`)
	case is("tool", "jq"):
		fmt.Fprintln(os.Stderr, "mise ERROR jq is not known")
		return 1
	case is("tool"):
		options := object{"os": nil, "depends": nil, "install_env": object{}, "lazy": nil, "lazy_bins": []any{},
			"auto_update": nil}
		if args[1] == "rust" && os.Getenv("INPUT_TEST_MULTIPLE") == "true" {
			options["targets"] = []string{"aarch64-linux-android", "x86_64-linux-android"}
			options["profile"] = "minimal"
			options["postinstall"] = "do-not-replay"
		}
		if args[1] == "github:BurntSushi/ripgrep" {
			options["bin_path"], options["os"] = ".", "linux"
		}
		if args[1] == "xcode" {
			options["platforms"], options["components"] = []string{"iOS", "iOS@26.0"}, []string{}
			options["os"] = []string{"macos"}
		}
		info := object{"tool_options": options}
		if args[1] == "rust" && os.Getenv("INPUT_TEST_MULTIPLE") == "true" {
			info["active_versions"] = []string{"stable", "1.100.1"}
		}
		show(info)
	}
	return 0
}

func pkg(name, state, version string) object {
	return object{"package": name, "requested_version": version, "desired_state": "present", "state": state,
		"installed_version": ""}
}

type actionRun struct {
	calls, lines, paths []string
	env                 string
	lockExists          bool
}

func runAction(t *testing.T, packages object, lockfile *string, inputs map[string]string) actionRun {
	if _, err := exec.LookPath("node"); err != nil || runtime.GOOS == "windows" {
		t.Skip("node is not installed")
	}
	folder := t.TempDir()
	bin := filepath.Join(folder, "bin")
	must(t, os.MkdirAll(bin, 0o755))
	self, err := os.Executable()
	must(t, err)
	must(t, os.WriteFile(filepath.Join(bin, "mise"),
		[]byte(fmt.Sprintf("#!/bin/sh\nHOMECI_FAKE_MISE=%q exec %q \"$@\"\n", bin, self)), 0o755))
	state, _ := json.Marshal(object{"packages": packages})
	must(t, os.WriteFile(filepath.Join(bin, "state.json"), state, 0o644))
	workspace := filepath.Join(folder, "workspace")
	must(t, os.MkdirAll(workspace, 0o755))
	must(t, os.WriteFile(filepath.Join(workspace, "mise.toml"), nil, 0o644))
	lockName := "mise.lock"
	if inputs["test_environment"] == "true" {
		lockName = "mise.test.lock"
		must(t, os.WriteFile(filepath.Join(workspace, "mise.test.toml"), nil, 0o644))
	}
	if lockfile != nil {
		must(t, os.WriteFile(filepath.Join(workspace, lockName), []byte(*lockfile), 0o644))
	}
	envFile, pathFile := filepath.Join(folder, "env"), filepath.Join(folder, "path")
	command := exec.Command("node", "index.js")
	command.Env = []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + folder,
		"GITHUB_WORKSPACE=" + workspace, "GITHUB_ENV=" + envFile, "GITHUB_PATH=" + pathFile}
	if inputs["test_environment"] == "true" {
		command.Env = append(command.Env, "MISE_ENV=test")
	}
	for name, value := range inputs {
		command.Env = append(command.Env, "INPUT_"+strings.ToUpper(name)+"="+value)
	}
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("index.js: %v\n%s", err, output)
	}
	var run actionRun
	calls, _ := os.ReadFile(filepath.Join(bin, "calls.txt"))
	run.calls = split(string(calls))
	for _, line := range split(string(output)) {
		if strings.HasPrefix(line, "HOMECI ") {
			run.lines = append(run.lines, line)
		}
	}
	env, _ := os.ReadFile(envFile)
	run.env = string(env)
	paths, _ := os.ReadFile(pathFile)
	run.paths = split(string(paths))
	_, err = os.Stat(filepath.Join(workspace, lockName))
	run.lockExists = err == nil
	return run
}

func split(text string) []string {
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func startsWith(calls []string, prefix string) bool {
	return slices.ContainsFunc(calls, func(call string) bool { return strings.HasPrefix(call, prefix) })
}

func TestMissingPackagesAreAppliedAndEverythingIsReported(t *testing.T) {
	empty := ""
	run := runAction(t, object{
		"apt": object{"available": true, "packages": []object{pkg("libgtk-3-dev", "missing", "latest"),
			pkg("curl", "installed", "8.5.0-2ubuntu10")}},
		"winget": object{"available": false, "packages": []object{pkg("Git.Git", "skipped", "latest")}}}, &empty, nil)
	apply, install := slices.Index(run.calls, "bootstrap packages apply --yes"), slices.Index(run.calls, "install --locked")
	if apply < 0 || install < apply {
		t.Fatalf("calls %q", run.calls)
	}
	want := []string{"HOMECI package apt:libgtk-3-dev", "HOMECI package apt:curl=8.5.0-2ubuntu10",
		"HOMECI tool jq@1.7.1", `HOMECI tool github:BurntSushi/ripgrep[bin_path="."]@14.1.1`, "HOMECI tool rust@1.100.1",
		`HOMECI tool xcode[platforms=["iOS","iOS@26.0"]]@27.3.0`}
	if !slices.Equal(run.lines, want) {
		t.Fatalf("lines %q", run.lines)
	}
	if !strings.Contains(run.env, "HELLO<<") || strings.Contains(run.env, "PATH<<") || strings.Contains(run.env, "HOME<<") {
		t.Fatalf("env %q", run.env)
	}
	// The runner puts the last line first, so mise's order holds.
	if !slices.Equal(run.paths, []string{"/tools/rg", "/tools/jq"}) {
		t.Fatalf("paths %q", run.paths)
	}
}

func TestNothingIsAppliedWhenEveryPackageIsInstalled(t *testing.T) {
	run := runAction(t, object{"apt": object{"available": true, "packages": []object{pkg("curl", "installed", "latest")}}},
		nil, nil)
	if startsWith(run.calls, "bootstrap packages apply") || !slices.Contains(run.calls, "install") ||
		!slices.Contains(run.lines, "HOMECI package apt:curl") {
		t.Fatalf("%q %q", run.calls, run.lines)
	}
}

func TestOptionsThatMiseDoesNotGiveComeFromTheLockfile(t *testing.T) {
	// As mise lock writes them, here for a Rust pinned by rust-toolchain.toml.
	lock := `lockfile_version = 5

[[tools."github:BurntSushi/ripgrep"]]
version = "14.1.1"
backend = "github:BurntSushi/ripgrep"

[tools."github:BurntSushi/ripgrep".options]
bin_path = "bin"

[[tools.rust]]
version = "1.99.0"
backend = "core:rust"

[tools.rust.options]
targets = "wasm32-unknown-unknown"

[[tools.rust]]
version = "1.100.1"
backend = "core:rust"
specifiers = ["1.100.1"]

[tools.rust.options]
components = "clippy,rustfmt"
note = 'a TOML literal string'
targets = "aarch64-linux-android,wasm32-unknown-unknown"

[tools.rust."platforms.linux-x64"]
checksum = "sha256:0"
`
	run := runAction(t, object{}, &lock, nil)
	if !slices.Contains(run.lines,
		`HOMECI tool rust[components="clippy,rustfmt",targets="aarch64-linux-android,wasm32-unknown-unknown"]@1.100.1`) ||
		// The options of the config come first.
		!slices.Contains(run.lines, `HOMECI tool github:BurntSushi/ripgrep[bin_path="."]@14.1.1`) {
		t.Fatalf("lines %q", run.lines)
	}
}

func TestInputsTurnOffPackagesAndTheLockfile(t *testing.T) {
	empty := ""
	run := runAction(t, object{"apt": object{"available": true, "packages": []object{pkg("curl", "missing", "latest")}}},
		&empty, map[string]string{"packages": "false", "locked": "false"})
	if startsWith(run.calls, "bootstrap") || !slices.Contains(run.calls, "install") || startsWith(run.lines, "HOMECI package") {
		t.Fatalf("%q %q", run.calls, run.lines)
	}
}

const multiRustLock = `lockfile_version = 5
[[tools.rust]]
version = "stable"
backend = "core:rust"
[tools.rust.options]
profile = "minimal"
targets = "aarch64-linux-android,x86_64-linux-android"
[[tools.rust]]
version = "1.100.1"
backend = "core:rust"
[tools.rust.options]
components = "clippy,rustfmt"
profile = "minimal"
`

func TestMultipleVersionsUseTheirOwnOptions(t *testing.T) {
	lock := multiRustLock
	for _, existing := range []*string{nil, &lock} {
		run := runAction(t, object{}, existing, map[string]string{"test_multiple": "true"})
		if !slices.Contains(run.lines, `HOMECI tool rust[targets="aarch64-linux-android,x86_64-linux-android",profile="minimal"]@stable`) &&
			!slices.Contains(run.lines, `HOMECI tool rust[profile="minimal",targets="aarch64-linux-android,x86_64-linux-android"]@stable`) {
			t.Fatalf("lines %q", run.lines)
		}
		if !slices.Contains(run.lines, `HOMECI tool rust[components="clippy,rustfmt",profile="minimal"]@1.100.1`) {
			t.Fatalf("lines %q", run.lines)
		}
		if run.lockExists != (existing != nil) || startsWith(run.calls, "lock --platform") != (existing == nil) {
			t.Fatalf("lock existence %v; calls %v", run.lockExists, run.calls)
		}
	}
}

func TestEnvironmentLockfile(t *testing.T) {
	lock := multiRustLock
	for _, existing := range []*string{nil, &lock} {
		run := runAction(t, object{}, existing, map[string]string{"test_multiple": "true", "test_environment": "true"})
		if !slices.Contains(run.lines, `HOMECI tool rust[components="clippy,rustfmt",profile="minimal"]@1.100.1`) {
			t.Fatalf("lines %q", run.lines)
		}
		if run.lockExists != (existing != nil) || startsWith(run.calls, "lock --platform") != (existing == nil) ||
			slices.Contains(run.calls, "install --locked") != (existing != nil) {
			t.Fatalf("lock existence %v; calls %v", run.lockExists, run.calls)
		}
	}
}
