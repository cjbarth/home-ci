package homeci

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

const repo = "octo/app"

// testLabels are labels as a repository with a test gate and app builds
// would set them.
func testLabels(t *testing.T) map[string][]string {
	labels, err := Labels(map[string][]string{"ci": {"ubuntu-x64", "ubuntu-arm64"}, "linux-x64": {"ubuntu-x64"},
		"android": {"ubuntu-x64"}, "windows-x64": {"windows-x64"}})
	if err != nil {
		t.Fatal(err)
	}
	return labels
}

func job(label string) Job { return Job{repo, label, "2026-12-20T10:00:00Z", false} }

type fakeVM struct {
	job  string
	left int
}

type fakeBackend struct {
	polls     int
	failStart bool
	buildErr  error
	vms       map[string]*fakeVM
	bases     map[string]bool
	discarded []string
	built     []string
	baked     [][]string
	scripts   [][]Script
}

func newFakeBackend(polls int) *fakeBackend {
	return &fakeBackend{polls: polls, vms: map[string]*fakeVM{}, bases: map[string]bool{}}
}

func (b *fakeBackend) BuildBase(baseID, name string, bake Bake) (Record, error) {
	if b.buildErr != nil {
		return nil, b.buildErr
	}
	b.built = append(b.built, baseID)
	b.baked = append(b.baked, slices.Clone(bake.Tools))
	b.scripts = append(b.scripts, bake.Scripts)
	b.bases[name] = true
	return Record{"name": name, "os": "linux"}, nil
}

func (b *fakeBackend) BaseOK(record Record) (bool, error) { return b.bases[str(record, "name")], nil }
func (b *fakeBackend) DeleteBase(record Record) error {
	delete(b.bases, str(record, "name"))
	return nil
}
func (b *fakeBackend) DiscardBase(name string) error { delete(b.bases, name); return nil }

func (b *fakeBackend) StartJob(record Record, name, job string) error {
	if b.failStart {
		return errors.New("VM failed")
	}
	b.vms[name] = &fakeVM{job, b.polls}
	return nil
}

func (b *fakeBackend) JobRunning(name string) (bool, error) {
	vm := b.vms[name]
	if vm == nil || vm.left <= 0 {
		return false, nil
	}
	vm.left--
	return true, nil
}

func (b *fakeBackend) VMExists(name string) (bool, error) { return b.vms[name] != nil, nil }

func (b *fakeBackend) Discard(name string) error {
	delete(b.vms, name)
	b.discarded = append(b.discarded, name)
	return nil
}

func (b *fakeBackend) baseNames() []string { return sortedKeys(b.bases) }

type fakeGitHub struct {
	busy      bool
	retired   []int64
	queued    []Job
	log       string
	logErr    error
	logRepos  []string
	queueErr  error
	jitLabels []string
	onQueue   func()
}

func (g *fakeGitHub) LatestRunner(repo, osName, arch string) (Runner, error) {
	return Runner{"2.330.0", "https://example.invalid/r.tar.gz", strings.Repeat("0", 64)}, nil
}

func (g *fakeGitHub) JITConfig(repo, name, label string) (int64, string, error) {
	g.jitLabels = append(g.jitLabels, label)
	return 42, "JIT", nil
}

func (g *fakeGitHub) RetireIdle(repo string, runnerID int64) (bool, error) {
	g.retired = append(g.retired, runnerID)
	return !g.busy, nil
}

func (g *fakeGitHub) QueuedJobs(known map[string]bool) []Job {
	if g.onQueue != nil {
		g.onQueue()
	}
	var jobs []Job
	for _, job := range g.queued {
		if known[job.Label] {
			jobs = append(jobs, job)
		}
	}
	sort.SliceStable(jobs, func(i, j int) bool { return jobs[i].CreatedAt < jobs[j].CreatedAt })
	return jobs
}

func (g *fakeGitHub) QueuedIn(name string, known map[string]bool) ([]Job, error) {
	if g.queueErr != nil {
		return nil, g.queueErr
	}
	var jobs []Job
	for _, job := range g.QueuedJobs(known) {
		if job.Repo == name {
			jobs = append(jobs, job)
		}
	}
	return jobs, nil
}

func (g *fakeGitHub) JobLog(name, runner string, since float64) (string, bool, error) {
	g.logRepos = append(g.logRepos, name)
	return g.log, g.log != "", g.logErr
}

type testClock struct{ now float64 }

func (c *testClock) clock() float64        { return c.now }
func (c *testClock) sleep(seconds float64) { c.now += seconds }

type controllerTest struct {
	t     *testing.T
	root  string
	clock *testClock
	free  float64
}

func newControllerTest(t *testing.T) *controllerTest {
	test := &controllerTest{t: t, root: t.TempDir(), clock: &testClock{1000}, free: 500}
	saved := freeSpace
	freeSpace = func(string) (float64, error) { return test.free, nil }
	t.Cleanup(func() { freeSpace = saved })
	return test
}

func (c *controllerTest) controller(root string, backends map[string]Backend, gh Hub) *Controller {
	ctl, err := NewController(root, gh, backends, testLabels(c.t), []string{"ci"}, nil)
	if err != nil {
		c.t.Fatal(err)
	}
	ctl.Sleep, ctl.Clock = c.clock.sleep, c.clock.clock
	ctl.Schedule.Zone = time.UTC
	return ctl
}

func (c *controllerTest) make(backend *fakeBackend, gh *fakeGitHub) *Controller {
	must(c.t, saveJSON(filepath.Join(c.root, "bases.json"),
		map[string]Record{"ubuntu-x64": {"name": "hc-base-ubuntu-x64-1", "os": "linux"}}))
	backend.bases["hc-base-ubuntu-x64-1"] = true
	return c.controller(c.root, map[string]Backend{"hyperv": backend}, gh)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func bases(t *testing.T, ctl *Controller) map[string]Record {
	t.Helper()
	records, err := ctl.BaseRecords()
	must(t, err)
	return records
}

func recorded(t *testing.T, ctl *Controller, baseID string) []string {
	t.Helper()
	tools, err := ctl.RecordedTools(baseID)
	must(t, err)
	return tools
}

func activeJournal(t *testing.T, ctl *Controller) activeJob {
	t.Helper()
	var journal activeJob
	if found, err := loadJSON(ctl.ActiveFile, &journal); !found || err != nil {
		t.Fatalf("no journal: %v", err)
	}
	return journal
}

// captureLog collects what the code logs while a test runs.
func captureLog(t *testing.T) *bytes.Buffer {
	var buffer bytes.Buffer
	logMu.Lock()
	saved := logOutput
	logOutput, tableLast = &buffer, false
	logMu.Unlock()
	t.Cleanup(func() {
		logMu.Lock()
		logOutput = saved
		logMu.Unlock()
	})
	return &buffer
}

func TestJobRunsAndItsVMIsDiscarded(t *testing.T) {
	c := newControllerTest(t)
	backend, gh := newFakeBackend(2), &fakeGitHub{}
	ctl := c.make(backend, gh)
	must(t, ctl.RunJob(repo, "linux-x64"))
	if len(backend.discarded) != 1 || exists(ctl.ActiveFile) || !reflect.DeepEqual(gh.retired, []int64{42}) {
		t.Fatalf("discarded %v, journal %v, retired %v", backend.discarded, exists(ctl.ActiveFile), gh.retired)
	}
}

func TestBusyJobCanRunLongerThanThreeHours(t *testing.T) {
	c := newControllerTest(t)
	const duration = 4 * 3600
	backend, gh := newFakeBackend(duration/15), &fakeGitHub{busy: true}
	ctl := c.make(backend, gh)
	ctl.Sleep = func(seconds float64) {
		c.clock.sleep(seconds)
		if c.clock.now-1000 >= duration {
			gh.busy = false
		}
	}
	must(t, ctl.RunJob(repo, "linux-x64"))
	if elapsed := c.clock.now - 1000; elapsed != duration || len(backend.discarded) != 1 || exists(ctl.ActiveFile) {
		t.Fatalf("elapsed %v, discarded %v, journal %v", elapsed, backend.discarded, exists(ctl.ActiveFile))
	}
}

func TestJobTextCarriesRunnerAndJIT(t *testing.T) {
	c := newControllerTest(t)
	backend := newFakeBackend(2)
	ctl := c.make(backend, &fakeGitHub{busy: true})
	must(t, ctl.RunJob(repo, "android"))
	for _, vm := range backend.vms {
		if !strings.Contains(vm.job, "jit=JIT\n") || !strings.Contains(vm.job, "runner_sha256="+strings.Repeat("0", 64)) {
			t.Fatalf("job text: %q", vm.job)
		}
		return
	}
	t.Fatal("no job VM")
}

func TestIdleRunnerIsRetired(t *testing.T) {
	c := newControllerTest(t)
	backend, gh := newFakeBackend(1_000_000), &fakeGitHub{queued: []Job{job("linux-x64")}}
	ctl := c.make(backend, gh)
	must(t, ctl.RunJob(repo, "linux-x64"))
	elapsed := c.clock.now - 1000
	if elapsed <= IdleSeconds || elapsed >= IdleSeconds+60 || len(backend.discarded) != 1 {
		t.Fatalf("elapsed %v, discarded %v", elapsed, backend.discarded)
	}
}

func TestBusyRunnerKeepsJournalForRecovery(t *testing.T) {
	c := newControllerTest(t)
	backend, gh := newFakeBackend(0), &fakeGitHub{busy: true}
	ctl := c.make(backend, gh)
	must(t, ctl.RunJob(repo, "linux-x64"))
	if len(backend.discarded) != 0 || activeJournal(t, ctl).Repo != repo {
		t.Fatal("the journal was not kept")
	}
	backend.vms[activeJournal(t, ctl).VM] = &fakeVM{}
	if recovered, err := ctl.Recover(); recovered || err != nil {
		t.Fatalf("recovered a busy runner: %v", err)
	}
	gh.busy = false
	if recovered, err := ctl.Recover(); !recovered || err != nil || exists(ctl.ActiveFile) {
		t.Fatalf("not recovered: %v", err)
	}
}

func TestFailedStartCleansUp(t *testing.T) {
	c := newControllerTest(t)
	backend := newFakeBackend(2)
	backend.failStart = true
	ctl := c.make(backend, &fakeGitHub{})
	if err := ctl.RunJob(repo, "linux-x64"); err == nil {
		t.Fatal("no error")
	}
	if len(backend.discarded) != 1 || exists(ctl.ActiveFile) {
		t.Fatal("not cleaned up")
	}
}

func TestRecoveryOfAVMThatNeverExisted(t *testing.T) {
	c := newControllerTest(t)
	ctl := c.make(newFakeBackend(2), &fakeGitHub{})
	must(t, saveJSON(ctl.ActiveFile, activeJob{Repo: repo, Label: "linux-x64", Base: "ubuntu-x64", VM: newName("ubuntu-x64")}))
	if recovered, err := ctl.Recover(); !recovered || err != nil || exists(ctl.ActiveFile) {
		t.Fatalf("not recovered: %v", err)
	}
}

func TestLowDiskStartsNoJobAndWritesNoJournal(t *testing.T) {
	c := newControllerTest(t)
	backend := newFakeBackend(2)
	ctl := c.make(backend, &fakeGitHub{})
	c.free = 1
	if err := ctl.RunJob(repo, "linux-x64"); err == nil {
		t.Fatal("no error")
	}
	if exists(ctl.ActiveFile) || len(backend.vms) != 0 {
		t.Fatal("a job started")
	}
}

func TestBuildKeepsExistingBaseAndRefreshReplacesIt(t *testing.T) {
	c := newControllerTest(t)
	backend := newFakeBackend(2)
	ctl := c.make(backend, &fakeGitHub{})
	must(t, ctl.Build("ubuntu-x64", false))
	if len(backend.built) != 0 {
		t.Fatal("built an image that was there")
	}
	must(t, ctl.Build("ubuntu-x64", true))
	if !reflect.DeepEqual(backend.built, []string{"ubuntu-x64"}) || backend.bases["hc-base-ubuntu-x64-1"] ||
		len(backend.bases) != 1 {
		t.Fatalf("built %v, bases %v", backend.built, backend.baseNames())
	}
}

func TestRefreshWithLittleSpaceKeepsOldBase(t *testing.T) {
	c := newControllerTest(t)
	backend := newFakeBackend(2)
	ctl := c.make(backend, &fakeGitHub{})
	original := bases(t, ctl)
	c.free = 10
	err := ctl.Build("ubuntu-x64", true)
	if err == nil || !strings.Contains(err.Error(), "old image is retained") {
		t.Fatalf("error: %v", err)
	}
	if len(backend.built) != 0 || !reflect.DeepEqual(backend.baseNames(), []string{"hc-base-ubuntu-x64-1"}) ||
		!reflect.DeepEqual(bases(t, ctl), original) {
		t.Fatal("the old image changed")
	}
}

func TestFailedRefreshKeepsOldBase(t *testing.T) {
	c := newControllerTest(t)
	backend := newFakeBackend(2)
	ctl := c.make(backend, &fakeGitHub{})
	original := bases(t, ctl)
	backend.buildErr = errors.New("install failed")
	if err := ctl.Build("ubuntu-x64", true); err == nil || !strings.Contains(err.Error(), "install failed") {
		t.Fatalf("error: %v", err)
	}
	if !reflect.DeepEqual(backend.baseNames(), []string{"hc-base-ubuntu-x64-1"}) || !reflect.DeepEqual(bases(t, ctl), original) {
		t.Fatal("the old image changed")
	}
}

func TestMissingBaseIsRebuilt(t *testing.T) {
	c := newControllerTest(t)
	backend := newFakeBackend(2)
	ctl := c.make(backend, &fakeGitHub{})
	clear(backend.bases)
	must(t, ctl.Build("ubuntu-x64", false))
	if !reflect.DeepEqual(backend.built, []string{"ubuntu-x64"}) {
		t.Fatalf("built %v", backend.built)
	}
}

func TestServedLabelsFollowBuiltBases(t *testing.T) {
	c := newControllerTest(t)
	ctl := c.make(newFakeBackend(2), &fakeGitHub{})
	want := []string{"android", "ci", "home-ci-ubuntu-x64", "linux-x64"}
	if got := sortedKeys(ctl.ServedLabels()); !reflect.DeepEqual(got, want) {
		t.Fatalf("served %v", got)
	}
}

func TestDrainStopsServe(t *testing.T) {
	c := newControllerTest(t)
	ctl := c.make(newFakeBackend(2), &fakeGitHub{})
	must(t, os.WriteFile(ctl.DrainFile, nil, 0o644))
	must(t, ctl.Serve())
}

func (c *controllerTest) publishAt(ctl *Controller, backend *fakeBackend, baseID string, stamp float64) {
	name := "hc-base-" + baseID + "-1"
	records := bases(c.t, ctl)
	records[baseID] = Record{"name": name, "os": "linux", "built_at": stamp}
	backend.bases[name] = true
	must(c.t, saveJSON(ctl.BasesFile, records))
}

// isoDay is the Unix time of a day of an ISO week.
func isoDay(year, week, day int) float64 {
	jan4 := time.Date(year, 1, 4, 0, 0, 0, 0, time.UTC)
	monday := jan4.AddDate(0, 0, -((int(jan4.Weekday()) + 6) % 7))
	return float64(monday.AddDate(0, 0, (week-1)*7+day-1).Unix())
}

func (c *controllerTest) dueUbuntu(hour int) (*Controller, *fakeBackend, *fakeGitHub) {
	backend, gh := newFakeBackend(2), &fakeGitHub{}
	ctl := c.make(backend, gh)
	c.clock.now = isoDay(2026, 50, 2) + float64(hour*3600)
	c.publishAt(ctl, backend, "ubuntu-x64", c.clock.now-14*86400)
	return ctl, backend, gh
}

func serveOnce(t *testing.T, ctl *Controller) bool {
	t.Helper()
	worked, err := ctl.ServeOnce()
	must(t, err)
	return worked
}

func scheduled(t *testing.T, ctl *Controller) []string {
	t.Helper()
	due, err := ctl.ScheduledBases()
	must(t, err)
	return due
}

func TestDueRebuildCatchesUpAfterItsNight(t *testing.T) {
	c := newControllerTest(t)
	ctl, backend, _ := c.dueUbuntu(14)
	if !reflect.DeepEqual(scheduled(t, ctl), []string{"ubuntu-x64"}) || !serveOnce(t, ctl) || len(backend.built) != 1 {
		t.Fatal("the missed night prevented the rebuild")
	}
}

func TestRebuildWaitsUntilOneAMThenStarts(t *testing.T) {
	c := newControllerTest(t)
	ctl, backend, _ := c.dueUbuntu(0)
	start := isoDay(2026, 50, 1) + 3600
	c.clock.now = start - 1
	if serveOnce(t, ctl) || len(backend.built) != 0 || ctl.BaseForLabel("linux-x64") == "" {
		t.Fatal("rebuild started or jobs paused before the due time")
	}
	c.clock.now = start
	if !serveOnce(t, ctl) || len(backend.built) != 1 || ctl.BaseForLabel("linux-x64") == "" {
		t.Fatal("rebuild did not start and restore availability at the due time")
	}
}

func TestMaintenanceReadsChangedScheduleWithoutRestart(t *testing.T) {
	c := newControllerTest(t)
	ctl, backend, _ := c.dueUbuntu(2)
	path := filepath.Join(ctl.Root, "config.json")
	must(t, saveJSON(path, Record{"refresh": Record{"week": 1, "night": 4}}))
	if serveOnce(t, ctl) || len(backend.built) != 0 || ctl.Schedule.Week != 1 || ctl.Schedule.Night != 4 {
		t.Fatal("the controller used the previous schedule")
	}
	must(t, saveJSON(path, Record{"refresh": Record{"week": 0, "night": 0}}))
	if !serveOnce(t, ctl) || len(backend.built) != 1 {
		t.Fatal("the controller did not use the new schedule")
	}
}

func TestDueRebuildRunsOnce(t *testing.T) {
	c := newControllerTest(t)
	ctl, backend, _ := c.dueUbuntu(2)
	if !serveOnce(t, ctl) || !reflect.DeepEqual(backend.built, []string{"ubuntu-x64"}) {
		t.Fatal("not rebuilt")
	}
	if serveOnce(t, ctl) || len(backend.built) != 1 {
		t.Fatal("rebuilt twice")
	}
}

func TestDueRebuildGoesBeforeQueuedJobsEvenDuringTheDay(t *testing.T) {
	c := newControllerTest(t)
	ctl, backend, gh := c.dueUbuntu(14)
	gh.queued = []Job{job("windows-x64"), job("linux-x64")}
	gh.busy = true
	c.publishAt(ctl, backend, "windows-x64", c.clock.now)
	if !serveOnce(t, ctl) || len(gh.jitLabels) != 0 || !reflect.DeepEqual(backend.built, []string{"ubuntu-x64"}) {
		t.Fatalf("ran %v, built %v", gh.jitLabels, backend.built)
	}
	gh.queued = []Job{job("linux-x64")}
	if !serveOnce(t, ctl) || !reflect.DeepEqual(gh.jitLabels, []string{"linux-x64"}) {
		t.Fatalf("jobs did not resume: %v", gh.jitLabels)
	}
}

func TestCurrentJobFinishesBeforeDueRebuild(t *testing.T) {
	c := newControllerTest(t)
	ctl, backend, gh := c.dueUbuntu(0)
	start := isoDay(2026, 50, 1) + 3600
	c.clock.now = start - 5
	gh.queued = []Job{job("linux-x64")}
	if _, err := ctl.serveStep(); err != nil {
		t.Fatal(err)
	}
	if c.clock.now < start || len(gh.jitLabels) != 1 || len(backend.built) != 0 || exists(ctl.ActiveFile) {
		t.Fatal("the current job did not finish before maintenance")
	}
	if _, err := ctl.serveStep(); err != nil {
		t.Fatal(err)
	}
	if len(gh.jitLabels) != 1 || len(backend.built) != 1 {
		t.Fatal("another job started before the rebuild")
	}
}

func TestRebuildGoesFirstWhenDueTimePassesDuringQueuePoll(t *testing.T) {
	c := newControllerTest(t)
	ctl, backend, gh := c.dueUbuntu(0)
	c.clock.now = isoDay(2026, 50, 1) + 3599
	gh.queued = []Job{job("linux-x64")}
	gh.onQueue = func() { c.clock.now++ }
	if !serveOnce(t, ctl) || len(gh.jitLabels) != 0 || len(backend.built) != 1 {
		t.Fatal("started a job after the rebuild became due")
	}
}

func TestChangedRecipeDoesNotChangeAutomaticRebuildDate(t *testing.T) {
	c := newControllerTest(t)
	ctl, backend, gh := c.dueUbuntu(14)
	c.publishAt(ctl, backend, "ubuntu-x64", c.clock.now)
	records := bases(t, ctl)
	records["ubuntu-x64"]["recipe_sha256"] = "old"
	must(t, saveJSON(ctl.BasesFile, records))
	gh.queued = []Job{job("linux-x64")}
	if !serveOnce(t, ctl) || len(backend.built) != 0 || len(gh.jitLabels) != 1 {
		t.Fatal("a changed recipe blocked a job before the scheduled date")
	}
}

func TestNoRebuildForABaseBuiltSinceItsWeek(t *testing.T) {
	c := newControllerTest(t)
	ctl, backend, _ := c.dueUbuntu(2)
	c.publishAt(ctl, backend, "ubuntu-x64", c.clock.now-86400+3600)
	if serveOnce(t, ctl) || len(backend.built) != 0 {
		t.Fatal("rebuilt")
	}
}

func TestUnassignedCISpareRetiresBeforeIdleLimit(t *testing.T) {
	c := newControllerTest(t)
	ctl := c.make(newFakeBackend(1_000_000), &fakeGitHub{})
	must(t, ctl.RunJob(repo, "ci"))
	if c.clock.now-1000 >= IdleSeconds || exists(ctl.ActiveFile) {
		t.Fatal("the spare runner stayed")
	}
}

func TestEitherUbuntuBaseCanServeCI(t *testing.T) {
	c := newControllerTest(t)
	pc, mac := newFakeBackend(2), newFakeBackend(2)
	gh := &fakeGitHub{busy: true}
	first := c.make(pc, gh)
	second := c.controller(filepath.Join(c.root, "mac"), map[string]Backend{"tart": mac}, gh)
	c.publishAt(second, mac, "ubuntu-arm64", c.clock.now)
	gh.queued = []Job{job("linux-x64"), {repo, "ci", "2026-12-20T11:00:00Z", false}}
	if first.BaseForLabel("ci") != "ubuntu-x64" || second.BaseForLabel("ci") != "ubuntu-arm64" {
		t.Fatal("wrong images for ci")
	}
	if !serveOnce(t, first) || !serveOnce(t, second) || !reflect.DeepEqual(gh.jitLabels, []string{"ci", "ci"}) {
		t.Fatalf("ran %v", gh.jitLabels)
	}
}

func TestFailedRebuildBacksOffAndKeepsBase(t *testing.T) {
	c := newControllerTest(t)
	captureLog(t)
	ctl, backend, gh := c.dueUbuntu(2)
	old := bases(t, ctl)["ubuntu-x64"]
	backend.buildErr = errors.New("install failed")
	c.publishAt(ctl, backend, "windows-x64", c.clock.now)
	gh.queued = []Job{job("linux-x64"), job("windows-x64")}
	if !serveOnce(t, ctl) {
		t.Fatal("no rebuild")
	}
	now := bases(t, ctl)["ubuntu-x64"]
	if str(now, "name") != str(old, "name") || num(now, "built_at") != num(old, "built_at") {
		t.Fatal("the old image changed")
	}
	if len(scheduled(t, ctl)) != 0 || ctl.BaseForLabel("linux-x64") != "" {
		t.Fatal("failed rebuild did not back off or pause its jobs")
	}
	if !serveOnce(t, ctl) || !reflect.DeepEqual(gh.jitLabels, []string{"windows-x64"}) {
		t.Fatalf("other images cannot serve jobs: %v", gh.jitLabels)
	}
	gh.queued = []Job{job("linux-x64")}
	if serveOnce(t, ctl) {
		t.Fatal("the old image accepted a job during retry delay")
	}
	c.clock.now += RefreshRetrySeconds
	backend.buildErr = nil
	if !reflect.DeepEqual(scheduled(t, ctl), []string{"ubuntu-x64"}) || !serveOnce(t, ctl) {
		t.Fatal("no retry after six hours")
	}
	if !serveOnce(t, ctl) || !reflect.DeepEqual(gh.jitLabels, []string{"windows-x64", "linux-x64"}) {
		t.Fatal("jobs did not resume after retry")
	}
}

func TestInterruptedCandidateIsRemovedNotPublishedBase(t *testing.T) {
	c := newControllerTest(t)
	backend := newFakeBackend(2)
	ctl := c.make(backend, &fakeGitHub{})
	old := bases(t, ctl)["ubuntu-x64"]
	backend.bases["hc-base-ubuntu-x64-candidate"] = true
	must(t, saveJSON(ctl.BuildingFile, buildJournal{"ubuntu-x64", "hc-base-ubuntu-x64-candidate", old}))
	must(t, ctl.RecoverBuild())
	if !reflect.DeepEqual(backend.baseNames(), []string{str(old, "name")}) || exists(ctl.BuildingFile) {
		t.Fatalf("bases %v", backend.baseNames())
	}
}

func TestInterruptedAfterPublishRemovesOnlyOldBase(t *testing.T) {
	c := newControllerTest(t)
	backend := newFakeBackend(2)
	ctl := c.make(backend, &fakeGitHub{})
	old := bases(t, ctl)["ubuntu-x64"]
	candidate := "hc-base-ubuntu-x64-candidate"
	backend.bases[candidate] = true
	must(t, saveJSON(ctl.BuildingFile, buildJournal{"ubuntu-x64", candidate, old}))
	must(t, saveJSON(ctl.BasesFile, map[string]Record{"ubuntu-x64": {"name": candidate}}))
	must(t, ctl.RecoverBuild())
	if !reflect.DeepEqual(backend.baseNames(), []string{candidate}) || exists(ctl.BuildingFile) {
		t.Fatalf("bases %v", backend.baseNames())
	}
}

func jobLog(tools ...string) string {
	lines := append(append([]string{"##[group]Run the setup"}, prefixed("HOMECI tool ", tools)...), "done")
	var b strings.Builder
	for n, line := range lines {
		fmt.Fprintf(&b, "2026-12-20T15:00:0%d.1234567Z %s\n", n%10, line)
	}
	return b.String()
}

func prefixed(prefix string, values []string) []string {
	result := make([]string, len(values))
	for i, value := range values {
		result[i] = prefix + value
	}
	return result
}

func TestJobToolsAreRecordedForItsBase(t *testing.T) {
	c := newControllerTest(t)
	gh := &fakeGitHub{log: jobLog("flutter@3.47.6", "github:casey/just@1.58.0") + "a test quotes HOMECI tool x@1\n"}
	ctl := c.make(newFakeBackend(2), gh)
	must(t, ctl.RunJob(repo, "linux-x64"))
	if !reflect.DeepEqual(gh.logRepos, []string{repo}) {
		t.Fatalf("log of %v", gh.logRepos)
	}
	tools, err := ctl.Tools()
	must(t, err)
	if !reflect.DeepEqual(sortedKeys(tools), []string{"ubuntu-x64"}) ||
		tools["ubuntu-x64"]["flutter@3.47.6"] != (toolEntry{"flutter@3.47.6", c.clock.now}) {
		t.Fatalf("tools %v", tools)
	}
	if got := recorded(t, ctl, "ubuntu-x64"); !reflect.DeepEqual(got, []string{"flutter@3.47.6", "github:casey/just@1.58.0"}) {
		t.Fatalf("recorded %v", got)
	}
	if got := recorded(t, ctl, "windows-x64"); len(got) != 0 {
		t.Fatalf("recorded %v", got)
	}
}

func TestJobPackagesAreRecordedWithTheLastPin(t *testing.T) {
	c := newControllerTest(t)
	lines := []string{"##[group]Run the setup", "HOMECI package apt:libgtk-3-dev", "HOMECI package brew:openssl@3",
		"HOMECI package apt:curl=8.5.0-2ubuntu10", "HOMECI package apt:curl=1:8.5.0-2ubuntu11~24.04",
		`HOMECI package apt:evil" = "x`, "HOMECI package apt:a b", "HOMECI package Apt:upper"}
	var b strings.Builder
	for n, line := range lines {
		fmt.Fprintf(&b, "2026-12-20T15:00:0%d.1234567Z %s\n", n, line)
	}
	ctl := c.make(newFakeBackend(2), &fakeGitHub{log: b.String()})
	must(t, ctl.RunJob(repo, "linux-x64"))
	want := []string{"package apt:curl=1:8.5.0-2ubuntu11~24.04", "package apt:libgtk-3-dev", "package brew:openssl@3"}
	if got := recorded(t, ctl, "ubuntu-x64"); !reflect.DeepEqual(got, want) {
		t.Fatalf("recorded %v", got)
	}
}

func TestRecordKeepsEveryVersionAndCombinesRustOptions(t *testing.T) {
	c := newControllerTest(t)
	gh := &fakeGitHub{}
	ctl := c.make(newFakeBackend(2), gh)
	for _, tool := range []string{`rust[targets="a"]@1.100.0`, `rust[profile="default",targets="a",components="clippy"]@1.100.1`,
		`rust[profile="minimal",targets="b",components="rustfmt"]@1.100.1`, "rust@1.100.1",
		"node@22.1.0", "node@24.1.0", `rust[postinstall="bad"]@1.100.1`} {
		gh.log = jobLog(tool)
		must(t, ctl.RunJob(repo, "linux-x64"))
	}
	want := []string{"node@22.1.0", "node@24.1.0", `rust[targets="a"]@1.100.0`, `rust[components="clippy,rustfmt",profile="default",targets="a,b"]@1.100.1`}
	if got := recorded(t, ctl, "ubuntu-x64"); !reflect.DeepEqual(got, want) {
		t.Fatalf("recorded %v", got)
	}
}

func TestUnavailableOrAbsentLogKeepsTheRecord(t *testing.T) {
	c := newControllerTest(t)
	captureLog(t)
	gh := &fakeGitHub{log: jobLog("flutter@3.47.6")}
	ctl := c.make(newFakeBackend(2), gh)
	must(t, ctl.RunJob(repo, "linux-x64"))
	for _, failure := range []error{nil, errors.New("HTTP 404")} {
		gh.log, gh.logErr = "", failure
		must(t, ctl.RunJob(repo, "linux-x64"))
		if exists(ctl.ActiveFile) || !reflect.DeepEqual(recorded(t, ctl, "ubuntu-x64"), []string{"flutter@3.47.6"}) {
			t.Fatal("the record changed")
		}
	}
}

func TestRecoveredJobIsRecorded(t *testing.T) {
	c := newControllerTest(t)
	gh := &fakeGitHub{busy: true, log: jobLog("flutter@3.47.6")}
	ctl := c.make(newFakeBackend(0), gh)
	must(t, ctl.RunJob(repo, "linux-x64"))
	if tools, _ := ctl.Tools(); len(tools) != 0 {
		t.Fatal("recorded before the job ended")
	}
	gh.busy = false
	if recovered, err := ctl.Recover(); !recovered || err != nil {
		t.Fatal("not recovered")
	}
	if got := recorded(t, ctl, "ubuntu-x64"); !reflect.DeepEqual(got, []string{"flutter@3.47.6"}) {
		t.Fatalf("recorded %v", got)
	}
}

func TestRefreshBakesTheRecordAndStartsItAfresh(t *testing.T) {
	c := newControllerTest(t)
	backend, gh := newFakeBackend(2), &fakeGitHub{log: jobLog("flutter@3.47.6")}
	ctl := c.make(backend, gh)
	must(t, ctl.RunJob(repo, "linux-x64"))
	tools, err := ctl.Tools()
	must(t, err)
	other := map[string]toolEntry{"lychee@0.24.2": {"lychee@0.24.2", 1}}
	tools["windows-x64"] = other
	must(t, saveJSON(ctl.ToolsFile, tools))
	backend.buildErr = errors.New("install failed")
	if err := ctl.Build("ubuntu-x64", true); err == nil {
		t.Fatal("no error")
	}
	if got := recorded(t, ctl, "ubuntu-x64"); !reflect.DeepEqual(got, []string{"flutter@3.47.6"}) {
		t.Fatalf("recorded %v", got)
	}
	backend.buildErr = nil
	must(t, ctl.Build("ubuntu-x64", true))
	if !reflect.DeepEqual(backend.baked, [][]string{{"flutter@3.47.6"}}) {
		t.Fatalf("baked %v", backend.baked)
	}
	if tools, _ := ctl.Tools(); !reflect.DeepEqual(tools, map[string]map[string]toolEntry{"windows-x64": other}) {
		t.Fatalf("tools %v", tools)
	}
}

func TestSetupScriptsReachTheBuildInOrderAndChangeTheRecipe(t *testing.T) {
	c := newControllerTest(t)
	backend := newFakeBackend(2)
	must(t, os.WriteFile(filepath.Join(c.root, "docker.sh"), []byte("apt-get install -y docker.io\n"), 0o644))
	absolute := filepath.Join(c.root, "sub", "My Tools!.sh")
	must(t, os.MkdirAll(filepath.Dir(absolute), 0o755))
	must(t, os.WriteFile(absolute, []byte("echo tools\n"), 0o644))
	ctl := c.make(backend, &fakeGitHub{})
	ctl.Setup = map[string][]string{"ubuntu-x64": {"docker.sh", absolute}}
	scripts, err := ctl.SetupScripts("ubuntu-x64")
	must(t, err)
	if len(scripts) != 2 || scripts[0].Name != "setup-01-docker.sh" || scripts[1].Name != "setup-02-my-tools.sh" {
		t.Fatalf("scripts %v", scripts)
	}
	must(t, ctl.Build("ubuntu-x64", true))
	if !reflect.DeepEqual(backend.scripts, [][]Script{scripts}) {
		t.Fatal("the build did not get the scripts")
	}
	recipe := str(bases(t, ctl)["ubuntu-x64"], "recipe_sha256")
	digest, err := recipeDigest("ubuntu-x64", scripts)
	must(t, err)
	if recipe != digest {
		t.Fatal("the recipe is not the digest of the scripts")
	}
	must(t, os.WriteFile(filepath.Join(c.root, "docker.sh"), []byte("apt-get install -y podman\n"), 0o644))
	changed, err := ctl.SetupScripts("ubuntu-x64")
	must(t, err)
	if digest, _ := recipeDigest("ubuntu-x64", changed); digest == recipe {
		t.Fatal("a changed script kept the recipe")
	}
	if digest, _ := recipeDigest("ubuntu-x64", nil); digest == recipe {
		t.Fatal("no scripts kept the recipe")
	}
}

func TestSetupScriptsMustSuitTheirImage(t *testing.T) {
	c := newControllerTest(t)
	ctl := c.make(newFakeBackend(2), &fakeGitHub{})
	ctl.Setup = map[string][]string{"windows-x64": {"docker.sh"}}
	if _, err := ctl.SetupScripts("windows-x64"); err == nil {
		t.Fatal("a .sh script for Windows")
	}
	if _, err := NewController(c.root, nil, nil, testLabels(t), nil, map[string][]string{"ubuntu-x86": {"a.sh"}}); err == nil {
		t.Fatal("setup for an unknown image")
	}
}

func TestRemoveAllDeletesEveryBaseAndTheRecord(t *testing.T) {
	c := newControllerTest(t)
	backend := newFakeBackend(2)
	ctl := c.make(backend, &fakeGitHub{})
	must(t, saveJSON(ctl.ToolsFile, map[string]any{"ubuntu-x64": map[string]any{}}))
	must(t, ctl.RemoveAll())
	if len(backend.bases) != 0 || len(bases(t, ctl)) != 0 || exists(ctl.ToolsFile) {
		t.Fatal("not removed")
	}
}

func TestRemoveAllWaitsForABusyJob(t *testing.T) {
	c := newControllerTest(t)
	backend := newFakeBackend(0)
	ctl := c.make(backend, &fakeGitHub{busy: true})
	must(t, ctl.RunJob(repo, "linux-x64"))
	backend.vms[activeJournal(t, ctl).VM] = &fakeVM{}
	if err := ctl.RemoveAll(); err == nil {
		t.Fatal("removed with a busy job")
	}
	if !reflect.DeepEqual(backend.baseNames(), []string{"hc-base-ubuntu-x64-1"}) {
		t.Fatal("the image went")
	}
}

func TestEachImageHasALabelAndSettingsAddMore(t *testing.T) {
	labels, err := Labels(map[string][]string{"gate": {"ubuntu-x64", "ubuntu-arm64"}})
	must(t, err)
	if !reflect.DeepEqual(labels["home-ci-windows-arm64"], []string{"windows-arm64"}) ||
		!reflect.DeepEqual(labels["gate"], []string{"ubuntu-x64", "ubuntu-arm64"}) || len(labels) != len(Bases)+1 {
		t.Fatalf("labels %v", labels)
	}
	for _, images := range [][]string{{}, {"ubuntu-x86"}} {
		if _, err := Labels(map[string][]string{"gate": images}); err == nil {
			t.Fatalf("accepted %v", images)
		}
	}
}

func TestARunnerWhoseJobLeftTheQueueRetires(t *testing.T) {
	c := newControllerTest(t)
	backend := newFakeBackend(1_000_000)
	// Another repository's job of the label does not keep it.
	gh := &fakeGitHub{queued: []Job{{"team/web", "linux-x64", "2026-12-20T10:00:00Z", false}}}
	ctl := c.make(backend, gh)
	must(t, ctl.RunJob(repo, "linux-x64"))
	if c.clock.now-1000 >= 300 || len(backend.discarded) != 1 {
		t.Fatal("the runner stayed")
	}
}

func TestARunnerStaysWhileTheQueueCannotBeRead(t *testing.T) {
	c := newControllerTest(t)
	captureLog(t)
	ctl := c.make(newFakeBackend(1_000_000), &fakeGitHub{queueErr: errors.New("HTTP 502")})
	must(t, ctl.RunJob(repo, "linux-x64"))
	if c.clock.now-1000 <= IdleSeconds {
		t.Fatal("the runner left early")
	}
}

func TestARunnerRetiresWhileAForkJobWaitsForItsLabel(t *testing.T) {
	c := newControllerTest(t)
	fork := job("linux-x64")
	fork.Fork = true
	ctl := c.make(newFakeBackend(1_000_000), &fakeGitHub{queued: []Job{job("linux-x64"), fork}})
	must(t, ctl.RunJob(repo, "linux-x64"))
	if c.clock.now-1000 >= 300 {
		t.Fatal("the runner stayed")
	}
}

func TestTheOldestJobOfAnyRepositoryGoesFirst(t *testing.T) {
	c := newControllerTest(t)
	ctl := c.make(newFakeBackend(2), &fakeGitHub{})
	older := Job{"team/web", "linux-x64", "2026-12-20T09:00:00Z", false}
	if got := ctl.Pick([]Job{older, job("linux-x64")}); *got != older {
		t.Fatalf("picked %v", got)
	}
	if got := ctl.Pick([]Job{older, job("ci")}); *got != job("ci") {
		t.Fatalf("picked %v", got)
	}
}

func TestAForkJobHoldsItsRepositoryAndLabel(t *testing.T) {
	c := newControllerTest(t)
	ctl := c.make(newFakeBackend(2), &fakeGitHub{})
	fork := Job{repo, "linux-x64", "2026-12-20T09:00:00Z", true}
	other := Job{"team/web", "linux-x64", "2026-12-20T11:00:00Z", false}
	jobs := []Job{fork, job("linux-x64"), other, {repo, "android", "2026-12-20T12:00:00Z", false}}
	logged := captureLog(t)
	if got := ctl.Pick(jobs); *got != other || !strings.Contains(logged.String(), "Warning: A pull request from a fork") {
		t.Fatalf("picked %v, logged %q", got, logged)
	}
	logged.Reset()
	if got := ctl.Pick(jobs); *got != other || logged.Len() != 0 {
		t.Fatalf("picked %v, logged %q", got, logged)
	}
	if got := ctl.Pick([]Job{fork}); got != nil {
		t.Fatalf("picked %v", got)
	}
}
