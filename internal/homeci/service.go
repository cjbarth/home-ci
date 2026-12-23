package homeci

// Runs the controller at boot, with nobody logged in.
//
// On Windows the controller is a scheduled task that runs as SYSTEM. A
// separate account would not contain a compromised controller: a Hyper-V
// administrator can attach any host disk to a VM, so it is equivalent to an
// administrator.
//
// On the Mac it is a launchd daemon that runs as the user who installed it,
// who owns the VMs. Tart and QEMU need no root; Softnet gets it from its
// setuid bit (host.go).

import (
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	taskName     = "HomeCI"
	launchdLabel = "org.homeci.controller"
	launchdPlist = "/Library/LaunchDaemons/" + launchdLabel + ".plist"
)

const windowsTask = "\n$action = New-ScheduledTaskAction -Execute $p.program -Argument 'serve' -WorkingDirectory $p.app\n" +
	"$trigger = New-ScheduledTaskTrigger -AtStartup\n" +
	"$principal = New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount -RunLevel Highest\n" +
	"$settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -RestartCount 999 `\n" +
	"    -RestartInterval (New-TimeSpan -Minutes 1) -MultipleInstances IgnoreNew -StartWhenAvailable `\n" +
	"    -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries\n" +
	"Register-ScheduledTask -TaskName $p.task -Action $action -Trigger $trigger -Principal $principal `\n" +
	"    -Settings $settings -Force | Out-Null\n"

func programName() string {
	if runtime.GOOS == "windows" {
		return "home-ci.exe"
	}
	return "home-ci"
}

// appProgram is the copy of home-ci that the boot service runs.
func appProgram(root string) string { return filepath.Join(root, "app", programName()) }

// installedVersion is the version of the controller that the boot service
// runs; "" when it has none.
func installedVersion(root string) string {
	data, err := os.ReadFile(filepath.Join(root, "app", "version.txt"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func sameFile(a, b string) bool {
	first, err := os.Stat(a)
	if err != nil {
		return false
	}
	second, err := os.Stat(b)
	return err == nil && os.SameFile(first, second)
}

// installApp copies this program into the state folder, so that an upgrade
// or a moved download cannot change what the boot service runs.
func installApp(root string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	target := appProgram(root)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", err
	}
	if !sameFile(exe, target) {
		fresh := target + ".new"
		if err := copyFile(exe, fresh); err != nil {
			return "", err
		}
		if err := os.Chmod(fresh, 0o755); err != nil {
			return "", err
		}
		if err := replaceProgram(fresh, target); err != nil {
			return "", err
		}
	}
	return target, os.WriteFile(filepath.Join(filepath.Dir(target), "version.txt"), []byte(version()+"\n"), 0o644)
}

// replaceProgram moves fresh to target. Windows does not replace a program
// that runs, but it renames one: the old one moves aside and goes at the
// next replacement.
func replaceProgram(fresh, target string) error {
	if runtime.GOOS == "windows" && exists(target) {
		matches, _ := filepath.Glob(target + ".old*")
		for _, old := range matches {
			os.Remove(old)
		}
		aside := target + ".old"
		if exists(aside) {
			aside = fmt.Sprintf("%s.old-%d", target, time.Now().UnixNano())
		}
		if err := os.Rename(target, aside); err != nil {
			return err
		}
	}
	return os.Rename(fresh, target)
}

// secureRoot: only SYSTEM and administrators can read the key, the bases and
// job discs.
func secureRoot(root string) error {
	if runtime.GOOS == "windows" {
		// SYSTEM, Administrators, and read for Hyper-V's VM worker processes
		// (NT VIRTUAL MACHINE\Virtual Machines), which open the discs.
		_, err := runTool(10*time.Minute, nil, nil, "icacls", root, "/inheritance:r", "/grant:r", "*S-1-5-18:(OI)(CI)F",
			"*S-1-5-32-544:(OI)(CI)F", "*S-1-5-83-0:(OI)(CI)RX")
		return err
	}
	return os.Chmod(root, 0o700)
}

func secureKey(path string) error {
	if runtime.GOOS == "windows" {
		_, err := runTool(time.Minute, nil, nil, "icacls", path, "/inheritance:r", "/grant:r", "*S-1-5-18:F", "*S-1-5-32-544:F")
		return err
	}
	return os.Chmod(path, 0o600)
}

func plistString(value string) string {
	var b strings.Builder
	xml.EscapeText(&b, []byte(value))
	return "<string>" + b.String() + "</string>"
}

func launchdPlistXML(program, app, root, userName, home string) []byte {
	log := plistString(filepath.Join(root, "logs", "launchd.log"))
	lines := []string{
		`<?xml version="1.0" encoding="UTF-8"?>`,
		`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">`,
		`<plist version="1.0">`,
		`<dict>`,
		// A running job VM outlives a controller restart; recovery finds it.
		`	<key>AbandonProcessGroup</key>`, `	<true/>`,
		`	<key>EnvironmentVariables</key>`, `	<dict>`,
		`		<key>HOME</key>`, `		` + plistString(home),
		`		<key>PATH</key>`, `		` + plistString("/opt/homebrew/bin:/opt/homebrew/sbin:/usr/bin:/bin:/usr/sbin:/sbin"),
		`	</dict>`,
		// Restarts after a crash; home-ci stop ends it with exit status 0.
		`	<key>KeepAlive</key>`, `	<dict>`, `		<key>SuccessfulExit</key>`, `		<false/>`, `	</dict>`,
		`	<key>Label</key>`, `	` + plistString(launchdLabel),
		`	<key>ProgramArguments</key>`, `	<array>`, `		` + plistString(program), `		` + plistString("serve"), `	</array>`,
		`	<key>RunAtLoad</key>`, `	<true/>`,
		// Virtualization.framework needs a security session, and a daemon has
		// none of its own while nobody is logged in.
		`	<key>SessionCreate</key>`, `	<true/>`,
		`	<key>StandardErrorPath</key>`, `	` + log,
		`	<key>StandardOutPath</key>`, `	` + log,
		`	<key>UserName</key>`, `	` + plistString(userName),
		`	<key>WorkingDirectory</key>`, `	` + plistString(app),
		`</dict>`,
		`</plist>`,
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

// sudoNote says once why macOS asks for a password, before the first sudo
// that asks.
var sudoNote sync.Once

// Authenticate with the actual terminal, not a subprocess that captures
// output and has no input. Administrative commands must never wait for a
// password behind a captured output buffer.
func authorizeSudo() error {
	check := exec.Command("sudo", "-n", "-v")
	check.Stdin = os.Stdin
	if check.Run() == nil {
		return nil
	}
	if !interactive() {
		return fmt.Errorf("administrator authorization is required; run sudo -v in a Mac terminal and try again")
	}
	sudoNote.Do(func() {
		fmt.Println(wrap("home-ci needs administrator rights: type your Mac password at Password:, " +
			"and press Return. The password does not show."))
	})
	return run("sudo", "-v")
}

func sudo(args ...string) (string, error) {
	if err := authorizeSudo(); err != nil {
		return "", err
	}
	return runTool(10*time.Minute, nil, os.Stdin, "sudo", append([]string{"-n"}, args...)...)
}

// Keep the authorization for this controller-only operation, even if its
// current job takes longer than sudo's credential cache. Do not keep it
// alive once the operation ends.
func authorizeController() (func(), error) {
	if runtime.GOOS != "darwin" {
		return func() {}, nil
	}
	if err := authorizeSudo(); err != nil {
		return nil, err
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				// Noninteractive; a revoked authorization is not recreated.
				_, _ = runTool(10*time.Second, nil, os.Stdin, "sudo", "-n", "-v")
			}
		}
	}()
	return func() { close(stop); <-done }, nil
}

// Start can repair the boot service without rebuilding the existing images.
func ensureControllerInstalled(ctl *Controller, state string, install func(string) error) error {
	if !strings.EqualFold(strings.TrimSpace(state), "Not installed") {
		return nil
	}
	bases, err := ctl.BaseRecords()
	if err != nil {
		return err
	}
	if len(bases) == 0 || ctl.GitHub == nil {
		return fmt.Errorf("connect GitHub and build an image before installing the controller")
	}
	return install(ctl.Root)
}

// installService installs the boot service, which runs the copy of this
// program in the state folder.
func installService(root string) error {
	program, err := installApp(root)
	if err != nil {
		return err
	}
	app := filepath.Dir(program)
	if runtime.GOOS == "windows" {
		return powershell(windowsTask, 0, P{"program": program, "app": app, "task": taskName}, nil)
	}
	account, err := user.Current()
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	staged, err := os.CreateTemp("", "homeci-*.plist")
	if err != nil {
		return err
	}
	defer os.Remove(staged.Name())
	_, err = staged.Write(launchdPlistXML(program, app, root, account.Username, home))
	if closeErr := staged.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if _, err := sudo("install", "-m", "0644", "-o", "root", "-g", "wheel", staged.Name(), launchdPlist); err != nil {
		return err
	}
	sudo("launchctl", "bootout", "system/"+launchdLabel)
	_, err = sudo("launchctl", "bootstrap", "system", launchdPlist)
	return err
}

// uninstallService removes the boot service, once the controller has stopped
// (Controller.DrainAndLock).
func uninstallService() error {
	if runtime.GOOS == "windows" {
		return powershell("Unregister-ScheduledTask -TaskName $p.task -Confirm:$false -ErrorAction SilentlyContinue", 0,
			P{"task": taskName}, nil)
	}
	sudo("launchctl", "bootout", "system/"+launchdLabel)
	_, err := sudo("rm", "-f", launchdPlist)
	return err
}

func startService() error {
	if runtime.GOOS == "windows" {
		return powershell("Start-ScheduledTask -TaskName $p.task", 0, P{"task": taskName}, nil)
	}
	_, err := sudo("launchctl", "kickstart", "system/"+launchdLabel)
	return err
}

// serviceState is the boot service's state: Running, Ready, Not installed.
var serviceState = func() string {
	switch runtime.GOOS {
	case "windows":
		var state string
		err := powershell("$t = Get-ScheduledTask -TaskName $p.task -ErrorAction SilentlyContinue\n"+
			"if ($t) { $t.State.ToString() | ConvertTo-Json } else { 'Not installed' | ConvertTo-Json }", 0,
			P{"task": taskName}, &state)
		if err != nil {
			return "Unknown: " + err.Error()
		}
		return state
	case "darwin":
		output, err := runTool(time.Minute, nil, nil, "launchctl", "print", "system/"+launchdLabel)
		if err != nil {
			return "Not installed"
		}
		for _, line := range splitLines(output) {
			if value, found := strings.CutPrefix(strings.TrimSpace(line), "state = "); found {
				return strings.TrimSpace(value)
			}
		}
		return "Installed"
	}
	return "Not installed"
}
