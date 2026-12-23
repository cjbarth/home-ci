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
		example := "home-ci-ubuntu-x64"
		if len(labels) > 0 {
			example = labels[0]
		}
		steps = append(steps, fmt.Sprintf("Ready. A workflow job runs here when it asks for one of these labels: %s. "+
			"For example: runs-on: %s", strings.Join(labels, ", "), example))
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
	head := "home-ci " + version
	if installed != "" && installed != version {
		head += fmt.Sprintf(" (the boot service runs %s)", installed)
	}
	controller := "Controller: " + serviceState
	if exists(ctl.DrainFile) {
		controller += "; stops after its current job"
	}
	gitHub := "GitHub: not set up"
	if len(owners) > 0 {
		gitHub = fmt.Sprintf("GitHub: App %s, serving %s", str(github, "app_id"), strings.Join(owners, ", "))
	}
	lines := []string{head, controller, gitHub}
	if public := stringList(github["public_repositories"]); len(public) > 0 {
		lines = append(lines, "Public repositories served: "+strings.Join(public, ", "))
	}
	var active activeJob
	if found, _ := loadJSON(ctl.ActiveFile, &active); found {
		lines = append(lines, fmt.Sprintf("Job: %s, %s, in %s", active.Repo, active.Label, active.VM))
	} else {
		lines = append(lines, "Job: none")
	}
	var building buildJournal
	if found, _ := loadJSON(ctl.BuildingFile, &building); found {
		lines = append(lines, "Image build: "+building.Base)
	} else {
		lines = append(lines, "Image build: none")
	}
	if runtime.GOOS == "darwin" {
		lines = append(lines, iosStatusLines(ctl.Root)...)
	}
	bases, _ := ctl.BaseRecords()
	lines = append(lines, fmt.Sprintf("Images: %d/%d built | Free space: %.1f GiB", len(bases), len(hostBases()), free))
	return lines
}

func statusText(ctl *Controller, settings Record, serviceState, version, installed string, free float64) string {
	lines := hostOverview(ctl, settings, serviceState, version, installed, free)
	bases, _ := ctl.BaseRecords()
	lines = append(lines, fmt.Sprintf("Images (each rebuilt every %d weeks, on a %s night from 01:00 to 06:00):",
		RefreshSlots, weekdays[ctl.Schedule.Night]))
	tools, _ := ctl.Tools()
	for _, baseID := range hostBases() {
		record := bases[baseID]
		state := "not built"
		if record != nil {
			state = "built " + when(num(record, "built_at"))
			if rebuild := ctl.Schedule.rebuildDate(baseID, record, ctl.Clock()); rebuild == "due" {
				state += "; rebuild due"
			} else {
				state += "; next rebuild " + rebuild
			}
			if recorded := len(tools[baseID]); recorded > 0 {
				state += "; the next refresh bakes in " + count(recorded, "recorded tool or package",
					"recorded tools and packages")
			}
		}
		lines = append(lines, fmt.Sprintf("  %-14s %s", baseID, state))
	}
	var extra []string
	for label, images := range ctl.Labels {
		if !strings.HasPrefix(label, LabelPrefix) {
			extra = append(extra, label+" -> "+strings.Join(images, ", "))
		}
	}
	if len(extra) > 0 {
		sort.Strings(extra)
		lines = append(lines, "Labels of the settings: "+strings.Join(extra, "; "))
	}
	lines = append(lines, "Storage at "+ctl.Root+":")
	for _, baseID := range hostBases() {
		lines = append(lines, fmt.Sprintf("  %s: %d GiB free space required to build", baseID, Bases[baseID].BuildGiB))
	}
	lines = append(lines, fmt.Sprintf("Job clones require %d GiB free.", JobFreeGiB), "")
	lines = append(lines, nextText(nextSteps(ctl, settings, serviceState)))
	return strings.Join(lines, "\n")
}
