package homeci

// The Hyper-V backend, with PowerShell replaced.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

type psCall struct {
	script string
	params P
}

// fakePowerShell answers each script with the JSON that answers returns. A
// script that reports (powershellReports) gets a report from answers until it
// stops.
type fakePowerShell struct {
	mu      sync.Mutex
	calls   []psCall
	answers func(script string, params P) (any, error)
}

func (f *fakePowerShell) answer(script string, params P, record bool) (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if record {
		f.calls = append(f.calls, psCall{script, params})
	}
	if f.answers == nil {
		return nil, nil
	}
	return f.answers(script, params)
}

func replacePowerShell(t *testing.T, answers func(string, P) (any, error)) *fakePowerShell {
	fake := &fakePowerShell{answers: answers}
	saved, savedReports := powershell, powershellReports
	powershell = func(script string, timeout time.Duration, params P, out any) error {
		value, err := fake.answer(script, params, true)
		if err != nil || out == nil || value == nil {
			return err
		}
		data, _ := json.Marshal(value)
		return json.Unmarshal(data, out)
	}
	powershellReports = func(script string, params P, quiet time.Duration, stop <-chan struct{},
		report func([]byte) (bool, error)) error {
		for i := 0; ; i++ {
			value, err := fake.answer(script, params, i == 0)
			if err != nil {
				return err
			}
			data, _ := json.Marshal(value)
			if more, err := report(data); err != nil || !more {
				return err
			}
			select {
			case <-stop:
				return nil
			case <-time.After(time.Millisecond):
			}
		}
	}
	t.Cleanup(func() { powershell, powershellReports = saved, savedReports })
	return fake
}

func (f *fakePowerShell) scripts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var scripts []string
	for _, c := range f.calls {
		scripts = append(scripts, c.script)
	}
	return scripts
}

const baseName = "hc-base-windows-x64-20261219201755-810171"

func newTestHyperV(t *testing.T) *HyperV {
	h := NewHyperV(t.TempDir(), nil)
	h.sleep = func(time.Duration) {}
	t.Cleanup(h.stopReaders)
	return h
}

func TestDiscardBaseCanRepeatAfterCandidateIsGone(t *testing.T) {
	h := newTestHyperV(t)
	ps := replacePowerShell(t, nil)
	must(t, h.DiscardBase(baseName))
	must(t, h.DiscardBase(baseName))
	if !reflect.DeepEqual(ps.scripts(), []string{removeVM, removeVM}) || ps.calls[0].params["name"] != baseName {
		t.Fatalf("calls %v", ps.calls)
	}
}

func TestReadsBothBootImagesFromTheMountedISO(t *testing.T) {
	h := newTestHyperV(t)
	replacePowerShell(t, func(script string, params P) (any, error) {
		if script != readBootImages || params["iso"] != "/iso/w.iso" ||
			!reflect.DeepEqual(params["images"], windowsBootImages[:]) {
			t.Fatalf("script %q, params %v", script[:20], params)
		}
		outputs := params["outputs"].([]string)
		must(t, os.WriteFile(outputs[0], []byte("prompt"), 0o644))
		must(t, os.WriteFile(outputs[1], []byte("no prompt"), 0o644))
		return nil, nil
	})
	efisys, noprompt, err := h.bootImages("/iso/w.iso")
	if err != nil || string(efisys) != "prompt" || string(noprompt) != "no prompt" {
		t.Fatalf("%q %q %v", efisys, noprompt, err)
	}
}

func TestVMStartsWithoutKeyboardInput(t *testing.T) {
	h := newTestHyperV(t)
	ps := replacePowerShell(t, nil)
	must(t, h.start(baseName))
	if !reflect.DeepEqual(ps.scripts(), []string{"Start-VM -Name $p.name"}) || ps.calls[0].params["name"] != baseName {
		t.Fatalf("calls %v", ps.calls)
	}
	must(t, h.remove(baseName))
}

type hypervBoot struct {
	t       *testing.T
	h       *HyperV
	log     string
	disk    string
	ps      *fakePowerShell
	state   P
	status  []any
	created bool
}

// newHyperVBoot boots a Windows base whose VM is off at once, unless state
// says otherwise; status answers the reads of the disk's status file.
func newHyperVBoot(t *testing.T) *hypervBoot {
	b := &hypervBoot{t: t, h: newTestHyperV(t), state: P{"state": "Off"}}
	b.log = filepath.Join(b.h.root, "logs", baseName+".log")
	b.disk = filepath.Join(b.h.root, "test.vhdx")
	must(t, os.MkdirAll(filepath.Dir(b.log), 0o755))
	b.ps = replacePowerShell(t, func(script string, params P) (any, error) {
		switch script {
		case vmReports:
			return b.state, nil
		case readWindowsStatus:
			if len(b.status) == 0 {
				return nil, errors.New("no status")
			}
			next := b.status[0]
			b.status = b.status[1:]
			return next, nil
		}
		return nil, nil
	})
	return b
}

func (b *hypervBoot) boot(timeout int) (string, error) {
	return b.h.bootToOff(baseName, b.disk, "windows", nil, timeout, "", false)
}

func (b *hypervBoot) writeLog(text string) { must(b.t, os.WriteFile(b.log, []byte(text), 0o644)) }

func (b *hypervBoot) statusReads() int {
	n := 0
	for _, script := range b.ps.scripts() {
		if script == readWindowsStatus {
			n++
		}
	}
	return n
}

func TestReadySerialDoesNotRequireMount(t *testing.T) {
	b := newHyperVBoot(t)
	b.writeLog("HOMECI base-ready\n")
	text, err := b.boot(1)
	if err != nil || !strings.Contains(text, "HOMECI base-ready") || b.statusReads() != 0 {
		t.Fatalf("%q %v", text, err)
	}
}

func TestGuestFailureSurfacesActualError(t *testing.T) {
	b := newHyperVBoot(t)
	b.writeLog("HOMECI base-step rustup\nHOMECI base-failed 166: rustup-init exit 1\n")
	if _, err := b.boot(1); err == nil || !strings.Contains(err.Error(), "rustup-init exit 1") || b.statusReads() != 0 {
		t.Fatalf("error %v", err)
	}
}

func TestDiskStatusIsReadAndSavedWhenSerialIncomplete(t *testing.T) {
	b := newHyperVBoot(t)
	b.writeLog("HOMECI base-step agent\n")
	b.status = []any{P{"text": "HOMECI base-ready\r\n"}}
	text, err := b.boot(1)
	if err != nil || !strings.Contains(text, "HOMECI base-ready") || b.statusReads() != 1 {
		t.Fatalf("%q %v", text, err)
	}
	if saved, _ := os.ReadFile(b.log); !strings.Contains(string(saved), "HOMECI base-ready") {
		t.Fatal("the status was not saved")
	}
}

func TestInvalidStatusResponseRetried(t *testing.T) {
	b := newHyperVBoot(t)
	captureLog(t)
	b.writeLog("HOMECI base-step agent\n")
	b.status = []any{P{"value": "HOMECI base-ready", "PSPath": "example"}, P{"text": "HOMECI base-ready"}}
	if text, err := b.boot(1); err != nil || !strings.Contains(text, "HOMECI base-ready") || b.statusReads() != 2 {
		t.Fatalf("%q %v", text, err)
	}
}

func TestStalledBuildFailsAndRemovesItsVM(t *testing.T) {
	b := newHyperVBoot(t)
	b.state = P{"state": "Running", "disk": 4 * GiB, "cpu": 6}
	readings := []float64{0, 0, 1800, stallSeconds}
	b.h.clock = func() float64 { value := readings[0]; readings = readings[1:]; return value }
	_, err := b.boot(8 * 3600)
	if err == nil || !regexpMatch(`stalled: .* in 60 min \(CPU 6% at the end\)`, err.Error()) {
		t.Fatalf("error %v", err)
	}
	scripts := b.ps.scripts()
	if scripts[len(scripts)-1] != removeVM {
		t.Fatal("the VM was not removed")
	}
	for _, c := range b.ps.calls {
		if c.script == vmReports && (c.params["name"] != baseName || c.params["disk"] != b.disk) {
			t.Fatalf("progress of %v", c.params)
		}
	}
}

func TestMissingTerminalMarkerDoesNotPublish(t *testing.T) {
	b := newHyperVBoot(t)
	b.writeLog("HOMECI base-step agent\n")
	b.status = []any{P{"text": "HOMECI base-step agent"}}
	if _, err := b.boot(1); err == nil || !strings.Contains(err.Error(), "stopped without reporting base-ready") {
		t.Fatalf("error %v", err)
	}
}

func TestAJobVMIsACloneWithItsDiscAndNetworkRules(t *testing.T) {
	h := newTestHyperV(t)
	ps := replacePowerShell(t, func(script string, params P) (any, error) {
		if script == vmReports {
			return P{"state": "Running"}, nil
		}
		return nil, nil
	})
	name := newName("ubuntu-x64")
	must(t, h.StartJob(Record{"vhd": `C:\bases\b.vhdx`, "os": "linux"}, name, "name="+name+"\n"))
	scripts := ps.scripts()
	if len(scripts) != 3 || !strings.Contains(scripts[0], "-Differencing") || scripts[1] != createVM {
		t.Fatalf("scripts %v", scripts)
	}
	create := ps.calls[1].params
	if create["template"] != "MicrosoftUEFICertificateAuthority" || create["isolate"] != true ||
		!reflect.DeepEqual(create["blocked"], blockedRanges) || create["install_dvd"] != nil {
		t.Fatalf("create %v", create)
	}
	if running, err := h.JobRunning(name); !running || err != nil {
		t.Fatal("the job is not running")
	}
	must(t, h.Discard(name))
	if exists(filepath.Join(h.jobsDir, name)) {
		t.Fatal("the job folder stayed")
	}
}

func TestPowerShellParamsReachTheScriptAsJSON(t *testing.T) {
	// The script reads $p from HOMECI_PS_ARGS, which must be JSON that
	// ConvertFrom-Json reads.
	params := P{"name": "a", "isos": []string{`C:\x.iso`}, "install_dvd": nil, "memory": int64(8 * GiB)}
	data, err := json.Marshal(params)
	must(t, err)
	if string(data) != `{"install_dvd":null,"isos":["C:\\x.iso"],"memory":8589934592,"name":"a"}` {
		t.Fatalf("JSON %s", data)
	}
}

func regexpMatch(pattern, text string) bool { return regexp.MustCompile(pattern).MatchString(text) }
