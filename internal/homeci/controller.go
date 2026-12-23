package homeci

// Runs one GitHub job at a time, each in a fresh clone of a base VM.
//
// A backend (hyperv, tart, qemu) owns the VMs. The controller owns everything
// that is the same on every host: which job to take, the one-job runner
// registration, how long a clone may live, recovery after an interruption,
// base builds, and the record of the tools and packages that jobs used, which
// the next base build installs.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var (
	// toolLine is what a job's setup prints for each tool that it uses
	// (docs/images.md, Baked tools and packages), after the time that GitHub puts
	// before every line of a log.
	toolLine = regexp.MustCompile(`(?m)^\S+ HOMECI tool (\S+@\S+)\s*$`)
	// toolOptions are tool options in mise's notation: rust[targets="..."]@1.100.1
	toolOptions = regexp.MustCompile(`\[.*\]`)
	// packageLine is a package of mise's [bootstrap.packages], with its pin if
	// it has one: apt:libgtk-3-dev, brew:openssl@3, apt:curl=8.5.0-2ubuntu10.
	// The base build writes it into a mise config file, so no other character
	// passes.
	packageLine = regexp.MustCompile(
		`(?m)^\S+ HOMECI package ([a-z][a-z0-9-]*:[A-Za-z0-9._+@/:~-]+(?:=[A-Za-z0-9._+:~-]+)?)\s*$`)
	scriptStem = regexp.MustCompile(`[^a-z0-9]+`)
)

// freeSpace is freeGiB; tests replace it.
var freeSpace = freeGiB

// Backend owns the VMs of one kind of host.
type Backend interface {
	BuildBase(baseID, name string, bake Bake) (Record, error)
	BaseOK(record Record) (bool, error)
	DeleteBase(record Record) error
	DiscardBase(name string) error
	StartJob(record Record, name, job string) error
	JobRunning(name string) (bool, error)
	VMExists(name string) (bool, error)
	Discard(name string) error
}

// Hub is what the controller asks GitHub; GitHub implements it.
type Hub interface {
	QueuedJobs(known map[string]bool) []Job
	QueuedIn(repo string, known map[string]bool) ([]Job, error)
	JobLog(repo, runner string, since float64) (string, bool, error)
	JITConfig(repo, name, label string) (int64, string, error)
	RetireIdle(repo string, runnerID int64) (bool, error)
	LatestRunner(repo, osName, arch string) (Runner, error)
}

// jobText is what the guest's job agent reads: one key=value per line.
func jobText(name, jit string, runner Runner) string {
	return fmt.Sprintf("name=%s\njit=%s\nrunner_url=%s\nrunner_sha256=%s\n", name, jit, runner.URL, runner.SHA256)
}

// activeJob is the journal of the running job, active.json.
type activeJob struct {
	Repo      string  `json:"repo"`
	Label     string  `json:"label"`
	Base      string  `json:"base"`
	VM        string  `json:"vm"`
	RunnerID  int64   `json:"runner_id,omitempty"`
	StartedAt float64 `json:"started_at,omitempty"`
}

// buildJournal is the journal of a base build, building.json.
type buildJournal struct {
	Base     string `json:"base"`
	Name     string `json:"name"`
	Previous Record `json:"previous"`
}

type toolEntry struct {
	Install  string  `json:"install"`
	LastSeen float64 `json:"last_seen"`
}

// Controller runs the jobs and builds the images of one host.
type Controller struct {
	Root     string
	GitHub   Hub
	Backends map[string]Backend
	Labels   map[string][]string
	// First are the labels whose queued jobs go before the others.
	First []string
	// Setup is, for each image, the scripts that end its build (SetupScripts).
	Setup map[string][]string
	// Schedule is when this host rebuilds its images.
	Schedule Schedule
	IOS      *iosDeployer
	Sleep    func(seconds float64)
	Clock    func() float64

	BasesFile, ActiveFile, BuildingFile, ToolsFile, DrainFile string

	lock *Lock
	held map[[2]string]bool
}

// NewController makes a controller; labels nil means the images' own labels.
func NewController(root string, github Hub, backends map[string]Backend, labels map[string][]string,
	first []string, setup map[string][]string) (*Controller, error) {
	if labels == nil {
		var err error
		if labels, err = Labels(nil); err != nil {
			return nil, err
		}
	}
	var unknown []string
	for baseID := range setup {
		if _, ok := Bases[baseID]; !ok {
			unknown = append(unknown, baseID)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return nil, fmt.Errorf("setup scripts for unknown images: %s", strings.Join(unknown, ", "))
	}
	c := &Controller{Root: root, GitHub: github, Backends: backends, Labels: labels, First: first, Setup: setup,
		Sleep:     func(seconds float64) { time.Sleep(time.Duration(seconds * float64(time.Second))) },
		Clock:     func() float64 { return float64(time.Now().UnixNano()) / 1e9 },
		BasesFile: filepath.Join(root, "bases.json"), ActiveFile: filepath.Join(root, "active.json"),
		BuildingFile: filepath.Join(root, "building.json"), ToolsFile: filepath.Join(root, "tools.json"),
		DrainFile: filepath.Join(root, "drain.request"),
		lock:      &Lock{path: filepath.Join(root, "controller.lock")}, held: map[[2]string]bool{}}
	return c, nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func removeFile(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// --- bases -----------------------------------------------------------------------

// BaseRecords is bases.json: the published base of each image.
func (c *Controller) BaseRecords() (map[string]Record, error) {
	bases := map[string]Record{}
	if _, err := loadJSON(c.BasesFile, &bases); err != nil {
		return nil, err
	}
	if bases == nil {
		bases = map[string]Record{}
	}
	return bases, nil
}

// Backend is the backend that builds an image.
func (c *Controller) Backend(baseID string) (Backend, error) {
	base, ok := Bases[baseID]
	if !ok {
		return nil, fmt.Errorf("unknown image %s", baseID)
	}
	backend, ok := c.Backends[base.Backend]
	if !ok {
		return nil, fmt.Errorf("%s needs the %s backend, which this host does not run", baseID, base.Backend)
	}
	return backend, nil
}

// Build builds an image, unless it is built and refresh is false.
func (c *Controller) Build(baseID string, refresh bool) (err error) {
	if err := c.RecoverBuild(); err != nil {
		return err
	}
	bases, err := c.BaseRecords()
	if err != nil {
		return err
	}
	backend, err := c.Backend(baseID)
	if err != nil {
		return err
	}
	old := bases[baseID]
	if old != nil {
		ok, err := backend.BaseOK(old)
		if err != nil {
			return err
		}
		if !ok {
			logInfo("Published %s base %s is missing; it is rebuilt", baseID, str(old, "name"))
			delete(bases, baseID)
			if err := saveJSON(c.BasesFile, bases); err != nil {
				return err
			}
			old = nil
		}
	}
	if old != nil && !refresh {
		logInfo("%s base already built: %s", baseID, str(old, "name"))
		return nil
	}
	scripts, err := c.SetupScripts(baseID)
	if err != nil {
		return err
	}
	need := Bases[baseID].BuildGiB
	available, err := freeSpace(c.Root)
	if err != nil {
		return err
	}
	if available < float64(need) {
		retained := ""
		if old != nil {
			retained = "; its old image is retained"
		}
		return fmt.Errorf("building %s needs %d GiB free in %s, and %.0f GiB is free%s", baseID, need, c.Root,
			available, retained)
	}
	name := newName("base-" + baseID)
	logInfo("Building %s as %s (%.1f GiB free; logs in %s)", baseID, name, available, filepath.Join(c.Root, "logs"))
	recipe, err := recipeDigest(baseID, scripts)
	if err != nil {
		return err
	}
	if err := saveJSON(c.BuildingFile, buildJournal{baseID, name, old}); err != nil {
		return err
	}
	defer func() {
		if recoverErr := c.RecoverBuild(); err == nil {
			err = recoverErr
		}
	}()
	tools, err := c.RecordedTools(baseID)
	if err != nil {
		return err
	}
	record, err := backend.BuildBase(baseID, name, Bake{tools, scripts})
	if err != nil {
		return err
	}
	record["built_at"] = c.Clock()
	record["recipe_sha256"] = recipe
	bases[baseID] = record
	if err := saveJSON(c.BasesFile, bases); err != nil {
		return err
	}
	logInfo("Published %s base %s", baseID, str(record, "name"))
	// The new base holds these; its own jobs start the next record.
	all, err := c.Tools()
	if err != nil {
		return err
	}
	delete(all, baseID)
	return saveJSON(c.ToolsFile, all)
}

// RecoverBuild finishes or undoes a build that an interruption left: it keeps
// the base that bases.json publishes and deletes the other.
func (c *Controller) RecoverBuild() error {
	var journal buildJournal
	found, err := loadJSON(c.BuildingFile, &journal)
	if err != nil || !found {
		return err
	}
	backend, err := c.Backend(journal.Base)
	if err != nil {
		return err
	}
	bases, err := c.BaseRecords()
	if err != nil {
		return err
	}
	if current := bases[journal.Base]; current != nil && str(current, "name") == journal.Name {
		if journal.Previous != nil {
			if err := backend.DeleteBase(journal.Previous); err != nil {
				return err
			}
		}
	} else if err := backend.DiscardBase(journal.Name); err != nil {
		return err
	}
	return removeFile(c.BuildingFile)
}

// ScheduledBases are the images with a due rebuild whose retry delay has
// ended, the longest due first.
func (c *Controller) ScheduledBases() ([]string, error) {
	now := c.Clock()
	bases, err := c.BaseRecords()
	if err != nil {
		return nil, err
	}
	var due []string
	for baseID, record := range bases {
		base, known := Bases[baseID]
		if !known || c.Backends[base.Backend] == nil {
			continue
		}
		if c.Schedule.due(baseID, record, now) && num(record, "refresh_retry_after") <= now {
			due = append(due, baseID)
		}
	}
	sort.Slice(due, func(i, j int) bool {
		a, b := c.Schedule.since(due[i], now), c.Schedule.since(due[j], now)
		if !a.Equal(b) {
			return a.Before(b)
		}
		return due[i] < due[j]
	})
	return due, nil
}

// A schedule change does not need to stop a running job or image build.
// The controller reads the settings before it takes more work.
func (c *Controller) reloadSchedule() error {
	settings, err := loadRecord(filepath.Join(c.Root, "config.json"))
	if err != nil || settings["refresh"] == nil {
		return err
	}
	schedule, err := settingsSchedule(settings)
	if err != nil {
		return err
	}
	schedule.Zone = c.Schedule.Zone
	c.Schedule = schedule
	return nil
}

func (c *Controller) saveSchedule(schedule Schedule) error {
	path := filepath.Join(c.Root, "config.json")
	settings, err := loadRecord(path)
	if err != nil {
		return err
	}
	if settings == nil {
		settings = Record{}
	}
	settings["refresh"] = map[string]any{"week": schedule.Week, "night": schedule.Night}
	if _, err := settingsSchedule(settings); err != nil {
		return err
	}
	if err := saveJSON(path, settings); err != nil {
		return err
	}
	c.Schedule = schedule
	return nil
}

// RefreshScheduled retains the old disk on failure, but pauses its jobs
// until a successful rebuild. The next try is after 6 hours.
func (c *Controller) RefreshScheduled(baseID string) error {
	logInfo("Scheduled rebuild of %s", baseID)
	err := c.Build(baseID, true)
	if err == nil {
		return nil
	}
	logError("Scheduled rebuild of %s failed: %v", baseID, err)
	bases, readErr := c.BaseRecords()
	if readErr != nil {
		return readErr
	}
	if bases[baseID] == nil {
		return nil
	}
	bases[baseID]["refresh_retry_after"] = c.Clock() + RefreshRetrySeconds
	if err := saveJSON(c.BasesFile, bases); err != nil {
		return err
	}
	logWarn("Retaining published %s base; its jobs are paused until rebuild succeeds; retry after 6 hours", baseID)
	return nil
}

// SetupScripts are the settings' setup scripts of an image, with the names
// that the guest runs them by, in order: setup-01-<name>.sh, or .ps1 on
// Windows. A relative path is relative to the state folder.
func (c *Controller) SetupScripts(baseID string) ([]Script, error) {
	suffix := ".sh"
	if Bases[baseID].OS == "windows" {
		suffix = ".ps1"
	}
	var scripts []Script
	for number, entry := range c.Setup[baseID] {
		path := expandUser(entry)
		if !filepath.IsAbs(path) {
			path = filepath.Join(c.Root, path)
		}
		extension := filepath.Ext(path)
		if strings.ToLower(extension) != suffix {
			return nil, fmt.Errorf("a setup script of %s must be a %s file, not %s", baseID, suffix, entry)
		}
		stem := strings.Trim(scriptStem.ReplaceAllString(strings.ToLower(strings.TrimSuffix(filepath.Base(path), extension)), "-"), "-")
		if stem == "" {
			stem = "script"
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		scripts = append(scripts, Script{fmt.Sprintf("setup-%02d-%s%s", number+1, stem, suffix), data})
	}
	return scripts, nil
}

func expandUser(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, path[1:])
		}
	}
	return path
}

// --- tools -----------------------------------------------------------------------

// Tools is, for each image, the tools and packages that its jobs used since
// it was published. The key of a tool is the tool and its version, because
// mise installs a version once: Rust targets and components are combined;
// other tool options are those that the last job gave.
// The key of a package has no version, because a machine holds one version of
// it: the pin is the one that the last job gave.
func (c *Controller) Tools() (map[string]map[string]toolEntry, error) {
	tools := map[string]map[string]toolEntry{}
	if _, err := loadJSON(c.ToolsFile, &tools); err != nil {
		return nil, err
	}
	if tools == nil {
		tools = map[string]map[string]toolEntry{}
	}
	return tools, nil
}

// RecordedTools are what the next build of an image installs.
func (c *Controller) RecordedTools(baseID string) ([]string, error) {
	tools, err := c.Tools()
	if err != nil {
		return nil, err
	}
	seen := tools[baseID]
	var result []string
	for _, key := range sortedKeys(seen) {
		result = append(result, seen[key].Install)
	}
	return result, nil
}

// Rustup can install several targets and components into one toolchain.
// Collect the union for each version, instead of losing those from earlier jobs.
var rustRecord = regexp.MustCompile(`^rust(?:\[([^]]+)\])?@([A-Za-z0-9._-]+)$`)
var rustOption = regexp.MustCompile(`^(profile|components|targets)="([A-Za-z0-9_.,-]+)"(?:,|$)`)

func rustOptions(entry string) (string, map[string]string, bool) {
	match := rustRecord.FindStringSubmatch(entry)
	if match == nil {
		return "", nil, false
	}
	opts := map[string]string{}
	for rest := match[1]; rest != ""; {
		pair := rustOption.FindStringSubmatch(rest)
		if pair == nil {
			return "", nil, false
		}
		opts[pair[1]] = pair[2]
		rest = rest[len(pair[0]):]
	}
	return match[2], opts, true
}

func mergeRust(previous, current string) string {
	version, opts, ok := rustOptions(current)
	if !ok {
		return current
	}
	_, old, _ := rustOptions(previous)
	for _, key := range []string{"components", "targets"} {
		items := map[string]bool{}
		for _, v := range strings.Split(old[key]+","+opts[key], ",") {
			if v != "" {
				items[v] = true
			}
		}
		if len(items) > 0 {
			opts[key] = strings.Join(sortedKeys(items), ",")
		}
	}
	// A more complete profile also satisfies a smaller one.
	profiles := map[string]int{"minimal": 1, "default": 2, "complete": 3}
	if profiles[old["profile"]] > profiles[opts["profile"]] {
		opts["profile"] = old["profile"]
	}
	var pairs []string
	for _, key := range sortedKeys(opts) {
		pairs = append(pairs, fmt.Sprintf(`%s="%s"`, key, opts[key]))
	}
	if len(pairs) == 0 {
		return "rust@" + version
	}
	return "rust[" + strings.Join(pairs, ",") + "]@" + version
}

func (c *Controller) recordTools(journal activeJob) {
	if journal.StartedAt == 0 {
		return
	}
	text, _, err := c.GitHub.JobLog(journal.Repo, journal.VM, journal.StartedAt)
	if err != nil { // A later job records the same tools.
		logInfo("The log of %s is unavailable: %v", journal.VM, err)
		return
	}
	tools, err := c.Tools()
	if err != nil {
		logWarn("The tools of %s are not recorded: %v", journal.VM, err)
		return
	}
	seen := tools[journal.Base]
	if seen == nil {
		seen = map[string]toolEntry{}
		tools[journal.Base] = seen
	}
	for _, match := range toolLine.FindAllStringSubmatch(text, -1) {
		install := match[1]
		key := toolOptions.ReplaceAllString(install, "")
		if strings.HasPrefix(key, "rust@") {
			// Only supported Rust tool options can enter a base.
			if _, _, ok := rustOptions(install); !ok {
				continue
			}
			install = mergeRust(seen[key].Install, install)
		}
		seen[key] = toolEntry{install, c.Clock()}
	}
	for _, match := range packageLine.FindAllStringSubmatch(text, -1) {
		name := strings.SplitN(match[1], "=", 2)[0]
		seen["package "+name] = toolEntry{"package " + match[1], c.Clock()}
	}
	if err := saveJSON(c.ToolsFile, tools); err != nil {
		logWarn("The tools of %s are not recorded: %v", journal.VM, err)
	}
}

// --- jobs ------------------------------------------------------------------------

// BaseForLabel is the image that runs a label's jobs here; "" for none.
// A due image is not available even while its failed rebuild waits to retry.
func (c *Controller) BaseForLabel(label string) string {
	bases, err := c.BaseRecords()
	if err != nil {
		return ""
	}
	return c.availableBase(label, bases, c.Clock())
}

func (c *Controller) availableBase(label string, bases map[string]Record, now float64) string {
	for _, baseID := range c.Labels[label] {
		if record := bases[baseID]; record != nil && c.Backends[Bases[baseID].Backend] != nil &&
			!c.Schedule.due(baseID, record, now) {
			return baseID
		}
	}
	return ""
}

// ServedLabels are the labels whose jobs this host can run now.
func (c *Controller) ServedLabels() map[string]bool {
	served := map[string]bool{}
	bases, err := c.BaseRecords()
	if err != nil {
		return served
	}
	now := c.Clock()
	for label := range c.Labels {
		if c.availableBase(label, bases, now) != "" {
			served[label] = true
		}
	}
	return served
}

// RunJob starts a one-job runner for a queued job of repo and label, in a
// clone of the label's image, and waits until the clone stops.
func (c *Controller) RunJob(repo, label string) (err error) {
	baseID := c.BaseForLabel(label)
	if baseID == "" {
		return fmt.Errorf("this host has no image for %s", label)
	}
	bases, err := c.BaseRecords()
	if err != nil {
		return err
	}
	record := bases[baseID]
	backend, err := c.Backend(baseID)
	if err != nil {
		return err
	}
	free, err := freeSpace(c.Root)
	if err != nil {
		return err
	}
	if free < JobFreeGiB {
		return fmt.Errorf("less than %d GiB free; no job VM is started", JobFreeGiB)
	}
	name := newName(baseID)
	journal := activeJob{Repo: repo, Label: label, Base: baseID, VM: name}
	// Journal before anything exists, so recovery covers a crash at any
	// point; recovery treats a missing VM as removed.
	if err := saveJSON(c.ActiveFile, journal); err != nil {
		return err
	}
	defer func() {
		if finishErr := c.finish(journal); err == nil {
			err = finishErr
		}
	}()
	base := Bases[baseID]
	runner, err := c.GitHub.LatestRunner(repo, base.OS, base.Arch)
	if err != nil {
		return err
	}
	runnerID, jit, err := c.GitHub.JITConfig(repo, name, label)
	if err != nil {
		return err
	}
	journal.RunnerID, journal.StartedAt = runnerID, c.Clock()
	if err := saveJSON(c.ActiveFile, journal); err != nil {
		return err
	}
	path, err := vmLogPath(c.Root, name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		f.Close()
	}
	logInfo("Starting %s for %s %s (runner %s); log: %s", name, repo, label, runner.Version, path)
	if err := backend.StartJob(record, name, jobText(name, jit, runner)); err != nil {
		return err
	}
	nextQueueCheck := c.Clock() + 120
	previous := ""
	for {
		running, err := backend.JobRunning(name)
		if err != nil {
			return err
		}
		if !running {
			break
		}
		if status := lastGuestStatus(path, "job", previous); status != previous {
			logInfo("%s: %s; log: %s", name, status, path)
			previous = status
		}
		c.Sleep(15)
		if c.Clock()-journal.StartedAt > IdleSeconds && c.retire(repo, runnerID) {
			logInfo("%s took no job; its runner is deregistered", name)
			break
		}
		if c.Clock() >= nextQueueCheck {
			nextQueueCheck = c.Clock() + 60
			// Each host that serves the label may start a runner for the same
			// queued job: retire an unassigned spare once the job is no longer
			// queued. GitHub could give an unassigned runner to a fork's job of
			// the same label.
			waiting, err := c.GitHub.QueuedIn(repo, map[string]bool{label: true})
			if err != nil {
				logInfo("Queue status unavailable: %v", err)
				continue
			}
			fork := false
			for _, job := range waiting {
				fork = fork || job.Fork
			}
			if (len(waiting) == 0 || fork) && c.retire(repo, runnerID) {
				logInfo("%s has no job of its own to take; its runner is deregistered", name)
				break
			}
		}
	}
	return nil
}

func (c *Controller) retire(repo string, runnerID int64) bool {
	retired, err := c.GitHub.RetireIdle(repo, runnerID)
	if err != nil { // A failed status read never stops a job.
		logInfo("Runner status unavailable: %v", err)
		return false
	}
	return retired
}

func (c *Controller) finish(journal activeJob) error {
	if journal.RunnerID != 0 && !c.retire(journal.Repo, journal.RunnerID) {
		// The guest transport can fail while a job still runs. Recovery
		// removes the clone once GitHub reports the runner idle or gone.
		logInfo("%s still has a busy runner; it is kept for recovery", journal.VM)
		return nil
	}
	backend, err := c.Backend(journal.Base)
	if err != nil {
		return err
	}
	if err := backend.Discard(journal.VM); err != nil {
		return err
	}
	c.reportJobStatus(journal.VM)
	if err := removeFile(c.ActiveFile); err != nil {
		return err
	}
	c.recordTools(journal)
	return nil
}

func (c *Controller) reportJobStatus(name string) {
	path, err := vmLogPath(c.Root, name)
	if err != nil {
		return
	}
	status := lastGuestStatus(path, "job", "")
	if status == "" {
		status = "no guest status"
	}
	logInfo("%s: %s; log: %s", name, status, path)
}

// Recover removes a journaled clone. False while its runner is still busy.
func (c *Controller) Recover() (bool, error) {
	var journal activeJob
	found, err := loadJSON(c.ActiveFile, &journal)
	if err != nil || !found {
		return true, err
	}
	backend, err := c.Backend(journal.Base)
	if err != nil {
		return false, err
	}
	vmExists, err := backend.VMExists(journal.VM)
	if err != nil {
		return false, err
	}
	if vmExists && journal.RunnerID != 0 && !c.retire(journal.Repo, journal.RunnerID) {
		return false, nil
	}
	logInfo("Recovering interrupted job VM %s", journal.VM)
	if err := backend.Discard(journal.VM); err != nil {
		return false, err
	}
	c.reportJobStatus(journal.VM)
	if journal.RunnerID != 0 {
		c.retire(journal.Repo, journal.RunnerID)
	}
	if err := removeFile(c.ActiveFile); err != nil {
		return false, err
	}
	c.recordTools(journal)
	return true, nil
}

// Serve runs jobs until a drain is requested.
func (c *Controller) Serve() error {
	held, err := c.lock.acquire(false)
	if err != nil {
		return err
	}
	if !held {
		return errors.New("another controller or image operation holds the lock")
	}
	defer c.lock.release()
	for {
		if exists(c.DrainFile) {
			logInfo("Drain requested; the controller stops")
			return nil
		}
		wait, err := c.serveStep()
		if err != nil {
			logError("Controller retry: %v", err)
			wait = 60
		}
		if wait > 0 {
			c.Sleep(wait)
		}
	}
}

// serveStep is one turn of Serve; it returns how long to wait before the next.
func (c *Controller) serveStep() (wait float64, err error) {
	defer func() {
		if problem := recover(); problem != nil {
			err = fmt.Errorf("%v", problem)
		}
	}()
	recovered, err := c.Recover()
	if err != nil {
		return 0, err
	}
	if !recovered {
		return 30, nil
	}
	if err := c.RecoverBuild(); err != nil {
		return 0, err
	}
	worked, err := c.ServeOnce()
	if err != nil {
		return 0, err
	}
	if !worked {
		return PollSeconds, nil
	}
	return 0, nil
}

// Pick is the oldest queued job, with the jobs of the first labels before the
// others. A pull request from a fork never gets a runner. Nor does any job of
// its repository and label while it waits, because GitHub gives a runner to
// any job that it matches.
func (c *Controller) Pick(jobs []Job) *Job {
	held := map[[2]string]bool{}
	for _, job := range jobs {
		if job.Fork {
			held[[2]string{job.Repo, job.Label}] = true
		}
	}
	var fresh [][2]string
	for key := range held {
		if !c.held[key] {
			fresh = append(fresh, key)
		}
	}
	sort.Slice(fresh, func(i, j int) bool {
		if fresh[i][0] != fresh[j][0] {
			return fresh[i][0] < fresh[j][0]
		}
		return fresh[i][1] < fresh[j][1]
	})
	for _, key := range fresh {
		logWarn("A pull request from a fork waits for %s in %s; no job of that label runs there until it is "+
			"cancelled", key[1], key[0])
	}
	c.held = held
	rank := func(label string) int {
		for i, first := range c.First {
			if first == label {
				return i
			}
		}
		return len(c.First)
	}
	var best *Job
	for i := range jobs {
		job := &jobs[i]
		if held[[2]string{job.Repo, job.Label}] {
			continue
		}
		if best == nil || rank(job.Label) < rank(best.Label) {
			best = job
		}
	}
	return best
}

// rebuildDue takes priority over new jobs. A failed build's retry delay
// does not prevent jobs for other images from running.
func (c *Controller) rebuildDue() (bool, error) {
	if err := c.reloadSchedule(); err != nil {
		return false, err
	}
	due, err := c.ScheduledBases()
	if err != nil {
		return false, err
	}
	if len(due) > 0 {
		return true, c.RefreshScheduled(due[0])
	}
	return false, nil
}

// ServeOnce is one poll: rebuild a due image first, else serve a queued job.
func (c *Controller) ServeOnce() (bool, error) {
	if worked, err := c.rebuildDue(); worked || err != nil {
		return worked, err
	}
	if labels := c.ServedLabels(); len(labels) > 0 {
		if job := c.Pick(c.GitHub.QueuedJobs(labels)); job != nil {
			// The due time or schedule can change while the API responds.
			if worked, err := c.rebuildDue(); worked || err != nil {
				return worked, err
			}
			if c.BaseForLabel(job.Label) != "" {
				return true, c.RunJob(job.Repo, job.Label)
			}
		}
	}
	if c.IOS != nil {
		if err := c.IOS.Poll(); err != nil {
			logWarn("iOS deployments: %v", err)
		}
	}
	return false, nil
}

// RemoveAll deletes every VM and base of this host, for uninstall, with the
// lock held.
func (c *Controller) RemoveAll() error {
	recovered, err := c.Recover()
	if err != nil {
		return err
	}
	if !recovered {
		return errors.New("a job VM still has a busy runner; run uninstall again when its job ends")
	}
	if err := c.RecoverBuild(); err != nil {
		return err
	}
	bases, err := c.BaseRecords()
	if err != nil {
		return err
	}
	for _, baseID := range sortedKeys(bases) {
		base, known := Bases[baseID]
		if !known || c.Backends[base.Backend] == nil {
			continue
		}
		if err := c.Backends[base.Backend].DeleteBase(bases[baseID]); err != nil {
			return err
		}
		logInfo("Deleted the %s base %s", baseID, str(bases[baseID], "name"))
	}
	if err := removeFile(c.BasesFile); err != nil {
		return err
	}
	return removeFile(c.ToolsFile)
}

// DrainAndLock lets a running controller finish its job and stop, then holds
// the lock.
func (c *Controller) DrainAndLock() error {
	held, err := c.lock.acquire(false)
	if err != nil || held {
		return err
	}
	if err := os.WriteFile(c.DrainFile, nil, 0o644); err != nil {
		return err
	}
	logInfo("Waiting for the controller to finish its current job and stop")
	_, err = c.lock.acquire(true)
	return err
}

// Release removes a drain request and gives up the lock.
func (c *Controller) Release() {
	removeFile(c.DrainFile)
	c.lock.release()
}
