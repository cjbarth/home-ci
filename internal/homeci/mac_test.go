//go:build !windows

package homeci

// The Mac backends, with fake tart and QEMU programs on the PATH, and the
// launchd daemon.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// --- QEMU --------------------------------------------------------------------------

func qemuTestArgs(name, status string, screen bool) []string {
	return qemuCommand(name, filepath.Join("/vm", name), "/fw/code.fd", 4, 8192, "02:11:22:33:44:55", 7,
		[]string{"/vm/job.iso"}, status, screen)
}

func TestFirmwareUsesInstalledDescriptor(t *testing.T) {
	root := t.TempDir()
	share := filepath.Join(root, "share", "qemu")
	must(t, os.MkdirAll(filepath.Join(share, "firmware"), 0o755))
	code := filepath.Join(share, "edk2-aarch64-code.fd")
	must(t, os.WriteFile(code, nil, 0o644))
	must(t, os.MkdirAll(filepath.Join(root, "bin"), 0o755))
	must(t, os.WriteFile(filepath.Join(root, "bin", "qemu-system-aarch64"), []byte("#!/bin/sh\n"), 0o755))
	t.Setenv("PATH", filepath.Join(root, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, variablesName := range []string{"edk2-arm-vars.fd", "edk2-aarch64-vars.fd"} {
		for _, absolute := range []bool{true, false} {
			variables := filepath.Join(share, variablesName)
			must(t, os.WriteFile(variables, nil, 0o644))
			prefix := "@DATADIR@"
			if absolute {
				prefix = share
			}
			descriptor, _ := json.Marshal(object{"mapping": object{"device": "flash",
				"executable":     object{"filename": prefix + "/" + filepath.Base(code), "format": "raw"},
				"nvram-template": object{"filename": prefix + "/" + variablesName, "format": "raw"}}})
			must(t, os.WriteFile(filepath.Join(share, "firmware", "60-edk2-aarch64.json"), descriptor, 0o644))
			gotCode, gotVariables, err := qemuFirmware()
			wantCode, _ := filepath.EvalSymlinks(code)
			wantVariables, _ := filepath.EvalSymlinks(variables)
			if err != nil || gotCode != wantCode || gotVariables != wantVariables {
				t.Fatalf("%s %s %v", gotCode, gotVariables, err)
			}
			os.Remove(variables)
		}
	}
}

func TestJobVMUsesSoftnetSocketAndClones(t *testing.T) {
	name := newName("windows-arm64")
	folder := filepath.Join("/vm", name)
	args := qemuTestArgs(name, "/vm/status.raw", false)
	for _, want := range []string{"dgram,id=net,local.type=fd,local.str=7", "virtio-net-pci,netdev=net,mac=02:11:22:33:44:55",
		"if=none,id=system,format=raw,discard=unmap,file=" + filepath.Join(folder, "disk.raw"),
		"if=pflash,format=raw,file=" + filepath.Join(folder, "vars.fd"),
		"if=none,id=cd0,format=raw,media=cdrom,readonly=on,file=/vm/job.iso",
		"if=none,id=status,format=raw,file=/vm/status.raw"} {
		if !slices.Contains(args, want) {
			t.Fatalf("no %s in %v", want, args)
		}
	}
	if slices.Contains(args, "-vnc") || slices.Contains(args, "-qmp") {
		t.Fatal("a job VM shows a screen")
	}
}

func TestBaseBuildAddsStatusDiskAndLocalVNC(t *testing.T) {
	args := qemuTestArgs(newName("base-windows-arm64"), "/vm/status.raw", true)
	at := slices.Index(args, "-vnc")
	if at < 0 || args[at+1] != "127.0.0.1:1" || slices.Contains(args, "-qmp") ||
		!slices.Contains(args, "if=none,id=status,format=raw,file=/vm/status.raw") {
		t.Fatalf("args %v", args)
	}
}

func TestQemuRejectsNamesItDidNotMake(t *testing.T) {
	q := NewQemu(t.TempDir(), nil)
	if _, err := q.start("Windows", t.TempDir(), nil, "", false); err == nil {
		t.Fatal("started a VM it did not name")
	}
}

func TestMACAddressIsLocalUnicast(t *testing.T) {
	for range 64 {
		var first int
		if _, err := fmt.Sscanf(strings.Split(macAddress(), ":")[0], "%x", &first); err != nil || first&0x03 != 0x02 {
			t.Fatalf("address %s", macAddress())
		}
	}
}

func TestStatusTextStopsAtPadding(t *testing.T) {
	folder := t.TempDir()
	disk := filepath.Join(folder, "status.raw")
	must(t, os.WriteFile(disk, append([]byte("HOMECI base-step updates\r\nHOMECI base-ready\r\n"), make([]byte, 4096)...), 0o644))
	if !strings.HasSuffix(qemuStatusText(disk), "HOMECI base-ready\r\n") || qemuStatusText(filepath.Join(folder, "missing")) != "" {
		t.Fatalf("status %q", qemuStatusText(disk))
	}
}

func TestJobStatusSurvivesVMRemoval(t *testing.T) {
	q := NewQemu(t.TempDir(), nil)
	name := newName("windows-arm64")
	vm := filepath.Join(q.jobsDir, name)
	must(t, os.MkdirAll(vm, 0o755))
	disk, err := statusDisk(vm)
	must(t, err)
	if info, _ := os.Stat(disk); info.Size() != statusBytes {
		t.Fatalf("status disk of %d bytes", info.Size())
	}
	must(t, os.WriteFile(disk, append([]byte("HOMECI job-step connect-runner\r\n"), make([]byte, 512)...), 0o644))
	if running, _ := q.JobRunning(name); running {
		t.Fatal("a VM with no process runs")
	}
	must(t, os.WriteFile(disk, append([]byte("HOMECI job-step connect-runner\r\nHOMECI job-exit 1\r\n"), make([]byte, 512)...), 0o644))
	must(t, q.Discard(name))
	if exists(vm) {
		t.Fatal("the VM folder stayed")
	}
	if saved, _ := os.ReadFile(filepath.Join(q.logs, name+".log")); !strings.Contains(string(saved), "HOMECI job-exit 1") {
		t.Fatalf("log %q", saved)
	}
}

// --- Tart --------------------------------------------------------------------------

// fakeTart is a tart that logs its calls. run writes a job status to its
// serial console and waits for $STOP, or, with no serial console, ends with
// $RUN_EXIT; exec prints $OUTPUT and ends with $EXEC_EXIT.
const fakeTart = `echo "$*" >> "$CALLS"
case "$1" in
  list) echo '[]' ;;
  run)
    for arg in "$@"; do
      case "$arg" in --serial-path=*) serial="${arg#--serial-path=}" ;; esac
    done
    if [ -n "$serial" ]; then
      echo "HOMECI job-exit 0" > "$serial"
      while [ ! -e "$STOP" ]; do sleep 0.05; done
    else
      sleep 0.2
      exit "${RUN_EXIT:-0}"
    fi ;;
  exec)
    shift
    if [ "$1" = -i ]; then shift; echo "stdin: $(cat)" >> "$CALLS"; fi
    printf '%s' "$OUTPUT"
    exit "${EXEC_EXIT:-0}" ;;
esac
`

type tartTest struct {
	t     *testing.T
	tart  *Tart
	calls string
	stop  string
}

func newTartTest(t *testing.T) *tartTest {
	folder := t.TempDir()
	test := &tartTest{t: t, calls: filepath.Join(folder, "calls"), stop: filepath.Join(folder, "stop")}
	fakeProgram(t, "tart", fakeTart)
	t.Setenv("CALLS", test.calls)
	t.Setenv("STOP", test.stop)
	test.tart = NewTart(filepath.Join(folder, "root"), nil)
	captureLog(t)
	return test
}

func (test *tartTest) called() []string {
	data, _ := os.ReadFile(test.calls)
	return splitLines(string(data))
}

func TestBothGuestTypesUseTheSameSerialLog(t *testing.T) {
	test := newTartTest(t)
	for _, osName := range []string{"linux", "macos"} {
		name := newName("ci")
		os.Remove(test.stop)
		must(t, test.tart.StartJob(Record{"name": "hc-base-ci-1", "os": osName}, name, "job"))
		if running, _ := test.tart.JobRunning(name); !running {
			t.Fatal("the job is not running")
		}
		must(t, os.WriteFile(test.stop, nil, 0o644))
		deadline := time.Now().Add(10 * time.Second)
		for running, _ := test.tart.JobRunning(name); running; running, _ = test.tart.JobRunning(name) {
			if time.Now().After(deadline) {
				t.Fatal("the job did not end")
			}
			time.Sleep(20 * time.Millisecond)
		}
		must(t, test.tart.Discard(name))
		if saved, _ := os.ReadFile(filepath.Join(test.tart.logs, name+".log")); !strings.Contains(string(saved), "HOMECI job-exit 0") {
			t.Fatalf("%s log %q", osName, saved)
		}
	}
}

func TestMacOSBaseWaitsForTheShutdownThatItsScriptSchedules(t *testing.T) {
	test := newTartTest(t)
	source := Record{"source": "example.invalid/macos:latest", "source_digest": "sha256:" + strings.Repeat("a", 64)}
	saved := macosSourceOf
	macosSourceOf = func() (Record, error) { return source, nil }
	t.Cleanup(func() { macosSourceOf = saved })
	t.Setenv("OUTPUT", "HOMECI base-ready\n")
	name := newName("base-macos-arm64")
	must(t, os.MkdirAll(test.tart.logs, 0o755))
	record, err := test.tart.buildMacOS(name, Bake{Tools: []string{"just@1.58.0"}})
	if err != nil || str(record, "source_digest") != str(source, "source_digest") {
		t.Fatalf("%v %v", record, err)
	}
	calls := test.called()
	if !slices.Contains(calls, "clone example.invalid/macos@sha256:"+strings.Repeat("a", 64)+" "+name) ||
		!slices.Contains(calls, "exec -i "+name+` sh -c cat > "`+guestStage+`/tools.txt"`) ||
		!slices.Contains(calls, "stdin: just@1.58.0") ||
		calls[len(calls)-1] != "exec "+name+" sudo bash "+guestStage+"/macos-base.sh" {
		t.Fatalf("calls %q", calls)
	}
	t.Setenv("RUN_EXIT", "1")
	if _, err := test.tart.buildMacOS(name, Bake{}); err == nil || !strings.Contains(err.Error(), "Tart exited with 1") {
		t.Fatalf("error %v", err)
	}
}

func TestAShutdownCommandNeedsTheReadyMarkerEvenIfTheAgentDisconnects(t *testing.T) {
	test := newTartTest(t)
	name := newName("base-macos-arm64")
	must(t, os.MkdirAll(test.tart.logs, 0o755))
	// A marker from an earlier guest command must not count.
	must(t, os.WriteFile(filepath.Join(test.tart.logs, name+".log"), []byte("HOMECI base-ready\n"), 0o644))
	t.Setenv("EXEC_EXIT", "1")
	for _, output := range []string{"connection lost\n", "HOMECI base-ready\nHOMECI base-failed 1\n"} {
		t.Setenv("OUTPUT", output)
		if _, err := test.tart.exec(name, nil, true, "sudo", "bash", "setup.sh"); err == nil {
			t.Fatalf("accepted %q", output)
		}
	}
	output := "HOMECI base-ready\nconnection lost\n"
	t.Setenv("OUTPUT", output)
	if _, err := test.tart.exec(name, nil, false, "true"); err == nil {
		t.Fatal("a failed command passed")
	}
	if text, err := test.tart.exec(name, nil, true, "sudo", "bash", "setup.sh"); err != nil || text != output {
		t.Fatalf("%q %v", text, err)
	}
}

// --- the boot service --------------------------------------------------------------

func TestTheInstalledServiceRunsACopyOfThisProgram(t *testing.T) {
	root := t.TempDir()
	program, err := installApp(root)
	must(t, err)
	exe, _ := thisProgram()
	copied, _ := os.ReadFile(program)
	original, _ := os.ReadFile(exe)
	if string(copied) != string(original) || installedVersion(root) != version() {
		t.Fatal("the copy differs")
	}
	// A second install replaces it.
	if _, err := installApp(root); err != nil {
		t.Fatal(err)
	}
}

func TestTheDaemonRunsAsTheUserWithASession(t *testing.T) {
	plist := string(launchdPlistXML("/u/.home-ci/app/home-ci", "/u/.home-ci/app", "/u/.home-ci", "chris & co", "/u"))
	for _, want := range []string{"<key>UserName</key>\n\t<string>chris &amp; co</string>",
		"<key>SessionCreate</key>\n\t<true/>", "<key>SuccessfulExit</key>\n\t\t<false/>",
		"<array>\n\t\t<string>/u/.home-ci/app/home-ci</string>\n\t\t<string>serve</string>\n\t</array>",
		"<key>PATH</key>\n\t\t<string>/opt/homebrew/bin:"} {
		if !strings.Contains(plist, want) {
			t.Fatalf("no %q in\n%s", want, plist)
		}
	}
	if _, err := exec.LookPath("plutil"); err == nil {
		path := filepath.Join(t.TempDir(), "daemon.plist")
		must(t, os.WriteFile(path, []byte(plist), 0o644))
		if output, err := exec.Command("plutil", "-lint", path).CombinedOutput(); err != nil {
			t.Fatalf("plutil: %s", output)
		}
	}
}

func TestSudoAuthenticatesSeparatelyFromPrivilegedCommands(t *testing.T) {
	calls := filepath.Join(t.TempDir(), "calls")
	t.Setenv("CALLS", calls)
	fakeProgram(t, "sudo", `printf '%s\n' "$*" >> "$CALLS"
case "$*" in
  "-n -v") exit 0 ;;
  "-n launchctl kickstart system/org.homeci.controller") exit 0 ;;
  *) exit 1 ;;
esac`)
	_, err := sudo("launchctl", "kickstart", "system/"+launchdLabel)
	must(t, err)
	data, err := os.ReadFile(calls)
	must(t, err)
	if string(data) != "-n -v\n-n launchctl kickstart system/org.homeci.controller\n" {
		t.Fatalf("sudo calls: %q", data)
	}
}

func TestSudoWithoutTerminalDoesNotWaitForPassword(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "stdin")
	must(t, err)
	defer file.Close()
	saved := os.Stdin
	os.Stdin = file
	defer func() { os.Stdin = saved }()
	fakeProgram(t, "sudo", `exit 1`)
	if _, err := sudo("launchctl", "kickstart", "system/"+launchdLabel); err == nil ||
		!strings.Contains(err.Error(), "sudo -v") {
		t.Fatalf("error %v", err)
	}
}
