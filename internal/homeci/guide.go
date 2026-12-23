package homeci

// What to do next, from the state of this host.
//
// The menu, status and the commands that change the state show these steps,
// so each step leads to the next (README.md, Get started).

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// hostBases is HostBases; tests replace it.
var hostBases = HostBases

// program is home-ci as the owner types it on this host: its name when the
// shell finds it, else its path, from the current folder if it is there.
func program() string {
	exe, err := os.Executable()
	if err != nil {
		return "home-ci"
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	name := filepath.Base(exe)
	if found, err := exec.LookPath(strings.TrimSuffix(name, ".exe")); err == nil {
		if resolved, err := filepath.EvalSymlinks(found); err == nil && resolved == exe {
			return strings.TrimSuffix(name, ".exe")
		}
	}
	// In the home folder, the same command works from any folder.
	if home, err := os.UserHomeDir(); err == nil && filepath.Dir(exe) == home {
		if runtime.GOOS == "windows" {
			return `~\` + name
		}
		return "~/" + name
	}
	if here, err := os.Getwd(); err == nil && filepath.Dir(exe) == here {
		if runtime.GOOS == "windows" {
			return `.\` + name
		}
		return "./" + name
	}
	if strings.ContainsAny(exe, " ") {
		if runtime.GOOS == "windows" {
			return `& "` + exe + `"`
		}
		return `"` + exe + `"`
	}
	return exe
}

// command is a home-ci command as the owner types it on this host.
func command(args ...string) string {
	return strings.Join(append([]string{commandProgram()}, args...), " ")
}

// commandProgram is program; tests replace it.
var commandProgram = program

func count(number int, singular, plural string) string {
	if plural == "" {
		plural = singular + "s"
	}
	if number == 1 {
		return fmt.Sprintf("%d %s", number, singular)
	}
	return fmt.Sprintf("%d %s", number, plural)
}

func serviceRunning(state string) bool { return strings.EqualFold(strings.TrimSpace(state), "running") }

func settingsGitHub(settings Record) Record {
	github, _ := settings["github"].(map[string]any)
	return github
}

// nextSteps are the steps that this host still needs, first one first; or
// how to use it.
func nextSteps(ctl *Controller, settings Record, serviceState string) []string {
	github := settingsGitHub(settings)
	owners := stringList(github["owners"])
	bases, _ := ctl.BaseRecords()
	var steps []string
	if len(owners) == 0 {
		steps = append(steps, fmt.Sprintf("Connect home-ci to GitHub: choose 3 (Configuration), then 1 (GitHub connection) (or run %s).",
			command("create-app")))
	}
	if len(bases) == 0 {
		steps = append(steps, fmt.Sprintf("Build the images: choose 1 (Manage images), then 1 (Build missing images) (or run %s). The first build "+
			"takes hours. To build one image first, choose 1, then 3.", command("install")))
	} else if len(owners) > 0 {
		switch {
		case exists(ctl.DrainFile):
			steps = append(steps, fmt.Sprintf("The controller stops after its current job. To start it again, "+
				"choose 2 (Manage controller), then 1 (or run %s).", command("start")))
		case strings.EqualFold(strings.TrimSpace(serviceState), "not installed"):
			steps = append(steps, fmt.Sprintf("Install the boot service and start the controller: choose 2 (Manage controller), then 1 (or run %s).", command("start")))
		case !serviceRunning(serviceState):
			steps = append(steps, fmt.Sprintf("Start the controller: choose 2 (Manage controller), then 1 (or run %s).",
				command("start")))
		}
	}
	if len(steps) == 0 {
		labels := sortedKeys(ctl.ServedLabels())
		var paused []string
		for _, baseID := range hostBases() {
			if record := bases[baseID]; record != nil && ctl.Schedule.due(baseID, record, ctl.Clock()) {
				paused = append(paused, baseID)
			}
		}
		if len(paused) > 0 {
			steps = append(steps, "Rebuild due: "+strings.Join(paused, ", ")+". Jobs for these images wait until their rebuilds succeed.")
		}
		if len(labels) > 0 {
			steps = append(steps, fmt.Sprintf("Ready. A workflow job runs here when it asks for one of these labels: %s. "+
				"For example: runs-on: %s", strings.Join(labels, ", "), labels[0]))
		} else if len(paused) == 0 {
			steps = append(steps, "No images are available for jobs. Check the image status.")
		}
	}
	return steps
}

func when(timestamp float64) string {
	if timestamp == 0 {
		return "unknown"
	}
	return time.Unix(int64(timestamp), 0).Format("2006-01-02 15:04")
}

func hostOverview(ctl *Controller, settings Record, serviceState, version, installed string, free float64) []string {
	github := settingsGitHub(settings)
	owners := stringList(github["owners"])
	lines := []string{"# home-ci " + version, ""}
	var details []string
	if installed != "" && installed != version {
		details = append(details, "Boot service version: "+installed)
	}
	controller := "Controller: " + serviceState
	if exists(ctl.DrainFile) {
		controller += "; stops after its current job"
	}
	gitHub := "GitHub: not set up"
	if len(owners) > 0 {
		gitHub = fmt.Sprintf("GitHub: App %s, serving %s", str(github, "app_id"), strings.Join(owners, ", "))
	}
	details = append(details, controller, gitHub)
	if public := stringList(github["public_repositories"]); len(public) > 0 {
		details = append(details, "Public repositories served: "+strings.Join(public, ", "))
	}
	var active activeJob
	if found, _ := loadJSON(ctl.ActiveFile, &active); found {
		details = append(details, fmt.Sprintf("Job: %s, %s, in %s", active.Repo, active.Label, active.VM))
	} else {
		details = append(details, "Job: none")
	}
	var building buildJournal
	if found, _ := loadJSON(ctl.BuildingFile, &building); found {
		details = append(details, "Image build: "+building.Base)
	} else {
		details = append(details, "Image build: none")
	}
	if runtime.GOOS == "darwin" {
		for _, line := range iosStatusLines(ctl.Root) {
			details = append(details, strings.TrimSpace(line))
		}
	}
	bases, _ := ctl.BaseRecords()
	details = append(details, fmt.Sprintf("Images: %d/%d built", len(bases), len(hostBases())),
		fmt.Sprintf("Free space: %.1f GiB", free))
	return append(lines, items(false, details...))
}

// rebuildScheduleText is shared by the status report and the preview before
// a schedule change. Due images come first, then upcoming dates in order.
func rebuildScheduleText(title string, schedule Schedule, bases map[string]Record, now float64) string {
	type row struct {
		id, built, rebuild string
		at                 time.Time
	}
	var rows []row
	for _, id := range hostBases() {
		record := bases[id]
		r := row{id: id, built: "Not built", rebuild: "-"}
		if record != nil {
			r.built = when(num(record, "built_at"))
			if schedule.due(id, record, now) {
				r.at = schedule.since(id, now)
				r.rebuild = "Due since " + r.at.Format("2006-01-02")
				if retry := num(record, "refresh_retry_after"); retry > now {
					r.rebuild = "Retry " + time.Unix(int64(retry), 0).In(schedule.zone()).Format("Jan 2 15:04")
				}
			} else {
				r.at = schedule.next(id, now)
				r.rebuild = r.at.Format("Mon 2006-01-02")
			}
		}
		rows = append(rows, r)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		return !rows[i].at.IsZero() && (rows[j].at.IsZero() || rows[i].at.Before(rows[j].at))
	})
	lines := []string{section(title), "",
		fmt.Sprintf("- Day: %s, 01:00 local time", weekdays[schedule.Night]),
		fmt.Sprintf("- Rotation: %d of %d; each image is rebuilt every %d weeks.", schedule.Week+1, RefreshSlots, RefreshSlots),
		"- A due rebuild goes before new jobs. The current job finishes first.",
		"- If the host is off or busy, it rebuilds when it is available.",
		"- If a rebuild fails, jobs for that image wait for a successful retry.", "",
		"| Image          | Last built       | Next rebuild         |",
		"|----------------|------------------|----------------------|"}
	for _, r := range rows {
		lines = append(lines, fmt.Sprintf("| %-14s | %-16s | %-20s |", r.id, r.built, r.rebuild))
	}
	return strings.Join(lines, "\n")
}

func statusText(ctl *Controller, settings Record, serviceState, version, installed string, free float64) string {
	lines := hostOverview(ctl, settings, serviceState, version, installed, free)
	bases, _ := ctl.BaseRecords()
	lines = append(lines, "", rebuildScheduleText("Rebuild schedule", ctl.Schedule, bases, ctl.Clock()))
	tools, _ := ctl.Tools()
	var recordedTools []string
	for _, baseID := range hostBases() {
		if recorded := len(tools[baseID]); recorded > 0 && bases[baseID] != nil {
			recordedTools = append(recordedTools, baseID+": the next refresh bakes in "+count(recorded,
				"recorded tool or package", "recorded tools and packages"))
		}
	}
	if len(recordedTools) > 0 {
		lines = append(lines, "", section("Recorded tools and packages"), "", items(false, recordedTools...),
			"", wrap("To see the list, select 4 (Status and logs), then 3 (Image tools and packages)."))
	}
	var extra []string
	for label, images := range ctl.Labels {
		if !strings.HasPrefix(label, LabelPrefix) {
			extra = append(extra, label+" -> "+strings.Join(images, ", "))
		}
	}
	if len(extra) > 0 {
		sort.Strings(extra)
		lines = append(lines, "", section("Custom runner labels"), "", items(false, extra...))
	}
	lines = append(lines, "", section("Storage"), "", "Location: "+ctl.Root, "")
	var storage []string
	for _, baseID := range hostBases() {
		storage = append(storage, fmt.Sprintf("%s: %d GiB free space required to build", baseID, Bases[baseID].BuildGiB))
	}
	storage = append(storage, fmt.Sprintf("Job clones require %d GiB free.", JobFreeGiB))
	lines = append(lines, items(false, storage...), "")
	lines = append(lines, nextText(nextSteps(ctl, settings, serviceState)))
	return strings.Join(lines, "\n")
}
