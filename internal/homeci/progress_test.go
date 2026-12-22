package homeci

// When a base build counts as stalled, and the readings it takes.

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

const mib = 1 << 20

type progressTest struct {
	t        *testing.T
	log      string
	now      float64
	progress *BuildProgress
}

func newProgressTest(t *testing.T) *progressTest {
	captureLog(t)
	p := &progressTest{t: t, log: filepath.Join(t.TempDir(), "guest.log")}
	p.progress = newBuildProgress("test", p.log, 8*3600, func() float64 { return p.now })
	return p
}

func (p *progressTest) check(minutes float64, disk int64, cpu float64) error {
	p.now = minutes * 60
	return p.progress.check("", disk, cpu)
}

func (p *progressTest) ok(minutes float64, disk int64) {
	p.t.Helper()
	if err := p.check(minutes, disk, -1); err != nil {
		p.t.Fatalf("at %v min: %v", minutes, err)
	}
}

func (p *progressTest) stalls(minutes float64, disk int64) {
	p.t.Helper()
	if err := p.check(minutes, disk, -1); err == nil || !strings.Contains(err.Error(), "test stalled") {
		p.t.Fatalf("at %v min: %v", minutes, err)
	}
}

func (p *progressTest) status(line string) {
	must(p.t, os.WriteFile(p.log, []byte(line+"\n"), 0o644))
}

func TestStallsWithoutNewStatusOrDiskData(t *testing.T) {
	p := newProgressTest(t)
	p.ok(0, 4096*mib)
	p.ok(59, 4096*mib)
	p.stalls(60, 4096*mib)
}

func TestStallsWhenTheBackendReadsNoDisk(t *testing.T) {
	p := newProgressTest(t)
	p.ok(59, -1)
	p.stalls(60, -1)
}

func TestNewDiskDataIsProgress(t *testing.T) {
	p := newProgressTest(t)
	p.ok(0, 4096*mib)
	p.ok(30, 4128*mib)
	p.ok(89, 4128*mib)
	p.stalls(90, 4128*mib)
}

func TestLessThanTheThresholdIsNotProgress(t *testing.T) {
	p := newProgressTest(t)
	p.ok(0, 4096*mib)
	p.ok(30, 4127*mib)
	p.stalls(60, 4127*mib)
}

func TestFreedSpaceFilledAgainIsProgress(t *testing.T) {
	p := newProgressTest(t)
	p.ok(0, 9000*mib)
	p.ok(10, 4000*mib)
	p.ok(50, 4032*mib)
	p.ok(109, 4032*mib)
	p.stalls(110, 4032*mib)
}

func TestNewStatusLineIsProgress(t *testing.T) {
	p := newProgressTest(t)
	p.ok(0, -1)
	p.status("HOMECI base-step updates")
	p.ok(59, -1)
	p.ok(118, -1)
	p.stalls(119, -1)
}

func TestBusyCPUIsNotProgress(t *testing.T) {
	p := newProgressTest(t)
	must(t, p.check(0, 4096*mib, 100))
	if err := p.check(60, 4096*mib, 100); err == nil || !strings.Contains(err.Error(), "CPU 100% at the end") {
		t.Fatalf("error %v", err)
	}
}

func TestOverallLimitAppliesWhileProgressing(t *testing.T) {
	p := newProgressTest(t)
	for minute := 0; minute < 480; minute += 30 {
		p.status("HOMECI base-step round " + itoa(minute))
		p.ok(float64(minute), -1)
	}
	p.status("HOMECI base-step last")
	if err := p.check(480, -1, -1); err == nil || !strings.Contains(err.Error(), "did not finish within 8 h") {
		t.Fatalf("error %v", err)
	}
}

func TestLimitsReadInWholeUnits(t *testing.T) {
	var got []string
	for _, seconds := range []int{7200, 600, 1} {
		got = append(got, duration(seconds))
	}
	if !reflect.DeepEqual(got, []string{"2 h", "10 min", "1 s"}) {
		t.Fatalf("durations %v", got)
	}
}

func TestJobAndBaseReadTheSameLogFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "guest.log")
	must(t, os.WriteFile(path, []byte("HOMECI base-ready\nHOMECI job-step download-runner\nHOMECI job-exit 1\n"), 0o644))
	if got := lastGuestStatus(path, "base", ""); got != "HOMECI base-ready" {
		t.Fatalf("base %q", got)
	}
	if got := lastGuestStatus(path, "job", ""); got != "HOMECI job-exit 1" {
		t.Fatalf("job %q", got)
	}
}

func TestAllocatedBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "disk")
	if allocatedBytes(path) != -1 {
		t.Fatal("a missing file has a size")
	}
	must(t, os.WriteFile(path, make([]byte, 8192), 0o644))
	if allocatedBytes(path) < 8192 {
		t.Fatalf("allocated %d", allocatedBytes(path))
	}
}

func TestReadsPsCPUTimeFormats(t *testing.T) {
	for text, want := range map[string]float64{"0:01.50": 1.5, "75:12.25": 4512.25, "01:02:03": 3723, "2-00:00:01": 172801} {
		if got, ok := parseCPUTime(text); !ok || got != want {
			t.Fatalf("%s: %v", text, got)
		}
	}
	if _, ok := parseCPUTime(""); ok {
		t.Fatal("read an empty time")
	}
}

func TestShareIsOfTheWholeHost(t *testing.T) {
	readings, times := []float64{100, 160}, []float64{1000, 1030}
	share := &cpuShare{pid: 42, cpus: 8,
		read:  func(int) (float64, bool) { value := readings[0]; readings = readings[1:]; return value, true },
		clock: func() float64 { value := times[0]; times = times[1:]; return value }}
	if share.percent() != -1 {
		t.Fatal("a share with no earlier reading")
	}
	if got := share.percent(); got != 25 {
		t.Fatalf("share %v", got)
	}
}

func TestVMNamesAreGeneratedNames(t *testing.T) {
	for _, kind := range []string{"windows-x64", "base-ubuntu-x64"} {
		if err := checkName(newName(kind)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"Ubuntu Desktop", "../hc-x"} {
		if checkName(name) == nil {
			t.Fatalf("accepted %s", name)
		}
	}
	if !regexp.MustCompile(`^[A-Za-z0-9_\-]{24}Aa1!$`).MatchString(windowsPassword()) {
		t.Fatalf("password %s", windowsPassword())
	}
}

func TestTheLockIsExclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "controller.lock")
	first, second := &Lock{path: path}, &Lock{path: path}
	if held, err := first.acquire(false); !held || err != nil {
		t.Fatalf("first: %v", err)
	}
	if held, _ := second.acquire(false); held {
		t.Fatal("two holders")
	}
	first.release()
	if held, err := second.acquire(false); !held || err != nil {
		t.Fatalf("after release: %v", err)
	}
	second.release()
}

func TestProgressIsATableOnTheTerminal(t *testing.T) {
	logged := captureLog(t)
	logProgress("hc-x", "x.log", "Running", "", 50, 0, 966367641, 9)
	logProgress("hc-x", "x.log", "Running", "HOMECI base-step updates: installing 4", 4107, 360, -1, -1)
	logInfo("Published windows-x64 base hc-x")
	logProgress("hc-x", "x.log", "Paused", "HOMECI base-step tools: baked flutter@3.47.6 and its Android, "+
		"iOS and web artifacts for the jobs of every repository", 4200, 0, 18*GiB, 100)
	lines := strings.Split(strings.TrimSuffix(logged.String(), "\n"), "\n")
	header := "Time      Elapsed      Disk   CPU  Status"
	rows := []string{
		`^\d\d:\d\d:\d\d     0:50   0\.9 GiB    9%  waiting for guest setup status$`,
		`^\d\d:\d\d:\d\d  1:08:27         -     -  updates: installing 4; no progress for 6 min$`,
		`^\d\d:\d\d:\d\d  1:10:00  18\.0 GiB  100%  Paused; tools: baked flutter@3\.47\.6 and its$`,
		`^ {35}Android, iOS and web artifacts for the jobs$`,
		`^ {35}of every repository$`,
	}
	if len(lines) != 8 || lines[0] != header || lines[3] != "Published windows-x64 base hc-x" || lines[4] != header ||
		!regexpMatch(rows[0], lines[1]) || !regexpMatch(rows[1], lines[2]) {
		t.Fatalf("%q", lines)
	}
	for i, pattern := range rows[2:] {
		if !regexpMatch(pattern, lines[5+i]) || len(lines[5+i]) > lineWidth {
			t.Fatalf("line %d: %q", 5+i, lines[5+i])
		}
	}
}

func TestTheLogFileHasOneEventALineWithTabsBetweenItsParts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "provisioning.log")
	must(t, setupLogging(path))
	logMu.Lock()
	logOutput = io.Discard
	logMu.Unlock()
	t.Cleanup(func() {
		setupLogging("")
		logMu.Lock()
		logOutput = io.Discard
		logMu.Unlock()
	})
	logProgress("hc-x", `C:\HomeCI\logs\hc-x.log`, "Running", "HOMECI base-step updates:\tinstalling 4", 4107.6, 0,
		2*GiB, 9.4)
	logWarn("Free space is low in %s:\n%d GiB", `C:\ProgramData\HomeCI`, 12)
	data, err := os.ReadFile(path)
	must(t, err)
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	want := [][]string{{"INFO", "progress", "vm=hc-x", "state=Running", "elapsed_s=4107", "quiet_s=0",
		"status=HOMECI base-step updates: installing 4", "disk_bytes=2147483648", "cpu_percent=9",
		`log=C:\HomeCI\logs\hc-x.log`}, {"WARN", `Free space is low in C:\ProgramData\HomeCI: 12 GiB`}}
	if len(lines) != 2 {
		t.Fatalf("%q", lines)
	}
	for i, line := range lines {
		parts := strings.Split(line, "\t")
		if _, err := time.Parse("2006-01-02T15:04:05.000Z07:00", parts[0]); err != nil ||
			!reflect.DeepEqual(parts[1:], want[i]) {
			t.Fatalf("line %d: %q", i, parts)
		}
	}
}
