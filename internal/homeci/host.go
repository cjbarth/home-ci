package homeci

// What a host needs before it builds images: checked, and installed, here.
//
// The commands that build images or check their sources call prepareHost
// first (cli.go); the boot service does not, because the install that made
// it prepared the host.

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// restartExit is what a Windows installer exits with when it succeeded and
// Windows must restart to finish.
const restartExit = 3010

const windowsCheck = `
$feature = Get-WindowsOptionalFeature -Online -FeatureName Microsoft-Hyper-V-All -ErrorAction SilentlyContinue
# A running hypervisor hides the firmware setting, so either one will do.
$hypervisor = (Get-CimInstance Win32_ComputerSystem).HypervisorPresent
$firmware = @(Get-CimInstance Win32_Processor | Where-Object { $_.VirtualizationFirmwareEnabled }).Count -gt 0
@{ hyperv = $(if ($feature) { $feature.State.ToString() } else { '' }); virtualization = [bool]($hypervisor -or $firmware) } |
    ConvertTo-Json
`

const enableHyperV = "Enable-WindowsOptionalFeature -Online -FeatureName Microsoft-Hyper-V-All -All -NoRestart | Out-Null"

// Formulas of other taps run only once Homebrew trusts them (brew trust).
var (
	macTaps     = []string{"openai/tools", "starkSV/msdl"}
	macFormulas = []string{"openai/tools/tart", "openai/tools/softnet", "qemu", "starkSV/msdl/msdl-cli"}
)

// prepareHost checks this host and installs its tools; false when Windows
// must restart first. upgrade also brings the Mac's tools up to date, as a
// build does.
var prepareHost = func(upgrade bool) (bool, error) {
	switch runtime.GOOS {
	case "windows":
		return prepareWindows()
	case "darwin":
		return true, prepareMac(upgrade)
	}
	return true, nil
}

func prepareWindows() (bool, error) {
	var found struct {
		HyperV         string `json:"hyperv"`
		Virtualization bool   `json:"virtualization"`
	}
	if err := powershell(windowsCheck, 5*time.Minute, nil, &found); err != nil {
		return false, err
	}
	if found.HyperV == "" {
		return false, errors.New("this PC has no Hyper-V, which home-ci runs its VMs in. Hyper-V comes with Windows 11 " +
			"Pro, Enterprise and Education; Settings, System, About shows this PC's edition")
	}
	if !found.Virtualization {
		return false, errors.New("virtualization is turned off in this PC's firmware. Turn on Intel VT-x or AMD-V " +
			"(also called SVM) in its UEFI or BIOS settings, then run this again")
	}
	// Before the restart, so that one run at the PC does all that needs winget
	// (docs/hosts.md, Set up a host over SSH). MSDL finds Windows' ISO. Machine
	// scope: the boot service runs as SYSTEM.
	if err := wingetInstall("starkSV.msdl", filepath.Join(programFiles(), "WinGet", "Links", "msdl.exe"), "--scope", "machine"); err != nil {
		return false, err
	}
	if found.HyperV != "Enabled" {
		if found.HyperV != "EnablePending" {
			fmt.Println("Turning on Hyper-V...")
			if err := powershell(enableHyperV, 30*time.Minute, nil, nil); err != nil {
				return false, err
			}
		}
		fmt.Println("Hyper-V is turned on. Restart Windows, then run this command again.")
		return false, nil
	}
	return true, nil
}

// wingetInstall is winget; tests replace it.
var wingetInstall = winget

func winget(pkg, installed string, extra ...string) error {
	if exists(installed) {
		return nil
	}
	path, err := exec.LookPath("winget")
	if err != nil {
		return errors.New("winget is missing. Install App Installer from the Microsoft Store, then run this again")
	}
	fmt.Printf("Installing %s with winget...\n", pkg)
	args := append([]string{"install", "--id", pkg, "--exact", "--source", "winget", "--silent",
		"--accept-package-agreements", "--accept-source-agreements"}, extra...)
	command := exec.Command(path, args...)
	command.Stdout, command.Stderr = os.Stdout, os.Stderr
	if err := command.Run(); err != nil {
		code := -1
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		}
		// WinGet cannot open its source in an SSH session until its version
		// 1.31 (microsoft/winget-cli#6584); then the manual step can go.
		return fmt.Errorf("winget could not install %s (exit %d). In an SSH session, run this command once at the PC "+
			"itself (docs/hosts.md, Set up a host over SSH)", pkg, code)
	}
	return nil
}

// run runs a command with its output on the terminal.
func run(name string, args ...string) error {
	command := exec.Command(name, args...)
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := command.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}

// Pin the standalone CLI, not the macOS app whose Keychain needs a GUI
// login session. The release commit also verifies the source before building it.
const (
	xtoolTag        = "1.26.0"
	xtoolVersion    = xtoolTag + "-homeci.1"
	xtoolRevision   = "6aa880a5d767e75980f0cb7e12d02625f45809f5"
	xtoolRepository = "https://github.com/xtool-org/xtool.git"
)

// Temporary workaround for xtool-org/xtool#538. The previous Mac provider
// advertises its real OS version but uses a spelling GrandSlam rejects.
// Keep the version, build and user agent intact. Use a distinct provider
// ID so xtool re-provisions rather than reusing the old identity.
func patchXToolAuth(source string) error {
	for _, patch := range []struct{ path, old, new string }{
		{"Sources/XKit/GrandSlam/Anisette/OmnisetteADIProvider.swift",
			"https://ani.sidestore.io", "https://mac-ani.jkcoxson.com"},
		{"Sources/XKit/GrandSlam/Anisette/OmnisetteADIProvider.swift",
			"clientInfo: clientInfo.clientInfo,", `clientInfo: clientInfo.clientInfo.replacingOccurrences(of: "<macOS;", with: "<Mac OS X;"),`},
		{"Sources/XKit/GrandSlam/Anisette/ADIDataProvider.swift",
			`"mac-omnisette"`, `"mac-omnisette-homeci-1"`},
	} {
		path := filepath.Join(source, filepath.FromSlash(patch.path))
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Count(string(data), patch.old) != 1 {
			return fmt.Errorf("xtool %s authentication patch does not match %s", xtoolTag, patch.path)
		}
		if err := os.WriteFile(path, []byte(strings.Replace(string(data), patch.old, patch.new, 1)), 0o600); err != nil {
			return err
		}
	}
	return nil
}

var swiftVersionPattern = regexp.MustCompile(`Swift version (\d+)\.(\d+)`)

func swiftCanBuildXTool(output string) bool {
	parts := swiftVersionPattern.FindStringSubmatch(output)
	if len(parts) != 3 {
		return false
	}
	major, _ := strconv.Atoi(parts[1])
	minor, _ := strconv.Atoi(parts[2])
	return major > 6 || major == 6 && minor >= 2
}

// xtoolBuild runs the host's compiler. Tests substitute these commands, not
// the Mac tools or their environment.
type xtoolBuild struct {
	read func(env []string, name string, args ...string) (string, error)
	show func(timeout time.Duration, env []string, name string, args ...string) error
}

func hostXToolBuild() xtoolBuild {
	return xtoolBuild{
		read: func(env []string, name string, args ...string) (string, error) {
			return runTool(time.Minute, env, nil, name, args...)
		},
		show: runShown,
	}
}

func (b xtoolBuild) installed(binary string) bool {
	if !exists(binary) {
		return false
	}
	return b.checkVersion(binary) == nil
}

func (b xtoolBuild) checkVersion(binary string) error {
	version, err := b.read(nil, binary, "--version")
	if err != nil {
		return fmt.Errorf("xtool could not start: %w", err)
	}
	if strings.TrimSpace(version) != "xtool "+xtoolVersion {
		return fmt.Errorf("expected xtool %s, got %q", xtoolVersion, strings.TrimSpace(version))
	}
	return nil
}

func (b xtoolBuild) install(root string) error {
	binary := iosBinary(root)
	if b.installed(binary) {
		return nil
	}
	if _, err := b.read(nil, "xcode-select", "-p"); err != nil {
		return errors.New("Apple's command-line tools are missing. Type xcode-select --install, complete the Apple installer, then select iOS setup again")
	}
	version, err := b.read(nil, "swift", "--version")
	if err != nil || !swiftCanBuildXTool(version) {
		return errors.New("xtool needs Swift 6.2 or later. Update the Mac's Xcode command-line tools in Software Update, then select iOS setup again")
	}
	runtimeDir := filepath.Dir(binary)
	parent := filepath.Dir(runtimeDir)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(parent, "xtool-build-")
	if err != nil {
		return err
	}
	defer removeAll(staging)
	source := filepath.Join(staging, "source")
	if err := b.show(10*time.Minute, nil, "git", "clone", "--depth", "1", "--branch", xtoolTag, xtoolRepository, source); err != nil {
		return err
	}
	revision, err := b.read(nil, "git", "-C", source, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if strings.TrimSpace(revision) != xtoolRevision {
		return fmt.Errorf("the xtool %s source revision does not match the pinned revision", xtoolTag)
	}
	if err := patchXToolAuth(source); err != nil {
		return err
	}
	// Set the version of our locally patched build. Use the package's macOS binary
	// dependencies rather than arbitrary local system libraries.
	env := append(os.Environ(), "XTOOL_VERSION="+xtoolVersion, "XTL_SYSTEM_LIBRARIES=0")
	args := []string{"build", "--package-path", source, "-c", "release", "--product", "xtool"}
	if err := b.show(time.Hour, env, "swift", args...); err != nil {
		return err
	}
	binPath, err := b.read(env, "swift", "build", "--package-path", source, "-c", "release", "--show-bin-path")
	if err != nil {
		return err
	}
	binPath = strings.TrimSpace(binPath)
	if !filepath.IsAbs(binPath) {
		return errors.New("Swift did not report an absolute binary directory")
	}
	// SwiftPM links the binary frameworks with @loader_path. Keep them and
	// the resource bundles alongside the executable, not in the build tree.
	freshDir := filepath.Join(staging, "runtime")
	if err := os.Mkdir(freshDir, 0o700); err != nil {
		return err
	}
	files, err := os.ReadDir(binPath)
	if err != nil {
		return err
	}
	for _, file := range files {
		name := file.Name()
		switch filepath.Ext(name) {
		case ".framework", ".bundle", ".dylib":
			// ditto preserves the versioned framework's symbolic links.
			if err := b.show(5*time.Minute, nil, "ditto", filepath.Join(binPath, name), filepath.Join(freshDir, name)); err != nil {
				return err
			}
		}
	}
	fresh := filepath.Join(freshDir, "xtool")
	if err := copyFile(filepath.Join(binPath, "xtool"), fresh); err != nil {
		return err
	}
	if err := os.Chmod(fresh, 0o755); err != nil {
		return err
	}
	// Check the relocated executable without its original frameworks or
	// resources. Otherwise a successful check could depend on the build tree.
	if err := os.RemoveAll(source); err != nil {
		return err
	}
	if err := b.checkVersion(fresh); err != nil {
		return err
	}
	// A working installation was already reused. Replace an incomplete one
	// only after the new complete runtime passes its startup check.
	previous := filepath.Join(staging, "previous")
	if err := os.Rename(runtimeDir, previous); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(freshDir, runtimeDir); err != nil {
		if exists(previous) {
			if restoreErr := os.Rename(previous, runtimeDir); restoreErr != nil {
				return fmt.Errorf("cannot install xtool: %w; cannot restore previous runtime: %v", err, restoreErr)
			}
		}
		return err
	}
	return nil
}

// brewPath is Homebrew, which the Mac's tools come from.
func brewPath() (string, error) {
	if path, err := exec.LookPath("brew"); err == nil {
		return path, nil
	}
	if exists("/opt/homebrew/bin/brew") {
		return "/opt/homebrew/bin/brew", nil
	}
	return "", errors.New("Homebrew is missing. Install it from https://brew.sh, then run this again")
}

func prepareMac(upgrade bool) error {
	release, err := runTool(time.Minute, nil, nil, "sw_vers", "-productVersion")
	if err != nil {
		return err
	}
	release = strings.TrimSpace(release)
	major, _ := strconv.Atoi(strings.SplitN(release, ".", 2)[0])
	if major < 26 {
		return fmt.Errorf("home-ci needs macOS 26 or later, as Tart does; this Mac has macOS %s. Update it in System "+
			"Settings, General, Software Update", release)
	}
	brew, err := brewPath()
	if err != nil {
		return err
	}
	for _, tap := range macTaps {
		if _, err := runTool(30*time.Minute, nil, nil, brew, "tap", tap); err != nil {
			return err
		}
	}
	if exec.Command(brew, "help", "trust").Run() == nil {
		for _, formula := range macFormulas {
			if strings.Contains(formula, "/") {
				if err := run(brew, "trust", "--formula", formula); err != nil {
					return err
				}
			}
		}
	}
	for _, formula := range macFormulas {
		if exec.Command(brew, "list", "--formula", formula).Run() != nil {
			err = run(brew, "install", formula)
		} else if upgrade {
			err = run(brew, "upgrade", formula)
		}
		if err != nil {
			return err
		}
	}
	// Softnet makes the VM network with root rights and then drops them. An
	// upgrade replaces the binary and its setuid bit, so this is checked each
	// time.
	softnet, err := exec.LookPath("softnet")
	if err != nil {
		softnet = "/opt/homebrew/bin/softnet"
	}
	if resolved, err := filepath.EvalSymlinks(softnet); err == nil {
		softnet = resolved
	}
	info, err := os.Stat(softnet)
	if err != nil {
		return err
	}
	if fileOwner(info) != 0 || info.Mode()&os.ModeSetuid == 0 {
		fmt.Printf("Softnet needs its setuid bit to give VMs a network; sudo sets it on %s\n", softnet)
		if err := run("sudo", "chown", "root", softnet); err != nil {
			return err
		}
		return run("sudo", "chmod", "u+s", softnet)
	}
	return nil
}
