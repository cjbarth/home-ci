package homeci

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func keyMenu(t *testing.T, ctl *Controller, keys string) (*menu, *bytes.Buffer) {
	t.Helper()
	out := &bytes.Buffer{}
	reader := strings.NewReader(keys)
	return &menu{ctl: ctl, in: bufio.NewReader(strings.NewReader("")), out: out, key: func() (string, error) {
		r, _, err := reader.ReadRune()
		if err != nil {
			t.Fatal("menu did not return after the supplied keys")
		}
		return string(r), nil
	}}, out
}

func TestMenuHierarchyAndSingleKeyBack(t *testing.T) {
	ctl := guideTest(t, nil, nil)
	saved := serviceState
	serviceState = func() string { return "Not installed" }
	t.Cleanup(func() { serviceState = saved })
	// h at the root stays there; both h and 0 go back in submenus.
	m, out := keyMenu(t, ctl, "h14hh203h4h5hq")
	if err := m.loop(); !errors.Is(err, errEndOfInput) {
		t.Fatalf("menu error: %v", err)
	}
	for _, want := range []string{
		"1. Manage images", "2. Manage controller", "3. Configuration",
		"4. Status and logs", "5. Update home-ci", "0. Exit (q)",
		"1. Install and start controller", "2. App deployments", "2. View logs", "Update channel:", "4. Rebuild schedule", "1. Change rebuild day",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "11. Set up") || strings.Contains(out.String(), "View storage requirements") {
		t.Fatalf("old menu entries: %s", out.String())
	}
}

func TestScheduleMenuPreviewsAndSavesDayAndRotation(t *testing.T) {
	ctl := guideTest(t, nil, nil)
	path := filepath.Join(ctl.Root, "config.json")
	must(t, saveJSON(path, Record{"refresh": Record{"week": 0, "night": 0}, "github": Record{"app_id": "123"}}))
	ctl.Clock = func() float64 { return isoDay(2026, 52, 3) }
	ctl.Schedule.Zone = time.UTC
	m, out := keyMenu(t, ctl, "15y 23y 0")
	must(t, m.rebuildSchedule())
	settings, err := loadRecord(path)
	must(t, err)
	s, err := settingsSchedule(settings)
	must(t, err)
	if s.Week != 2 || s.Night != 4 || ctl.Schedule.Week != 2 || ctl.Schedule.Night != 4 || str(settingsGitHub(settings), "app_id") != "123" {
		t.Fatalf("schedule %+v; settings %+v", s, settings)
	}
	if strings.Count(out.String(), "## Proposed rebuild schedule") != 2 || strings.Count(out.String(), "Schedule saved.") != 2 ||
		!strings.Contains(out.String(), "Day: Friday") || !strings.Contains(out.String(), "Rotation: 3 of 5") {
		t.Fatal(out.String())
	}
}

func TestScheduleMenuCancelLeavesSettingsUnchanged(t *testing.T) {
	ctl := guideTest(t, nil, nil)
	path := filepath.Join(ctl.Root, "config.json")
	must(t, saveJSON(path, Record{"refresh": Record{"week": 0, "night": 0}}))
	before, err := os.ReadFile(path)
	must(t, err)
	m, out := keyMenu(t, ctl, "12n20h")
	must(t, m.rebuildSchedule())
	after, err := os.ReadFile(path)
	must(t, err)
	if !bytes.Equal(before, after) || strings.Contains(out.String(), "Schedule saved.") {
		t.Fatal("a cancelled schedule change was saved")
	}
}

func TestDetailedStatusHasSpaceAfterSelectionAndBeforePause(t *testing.T) {
	ctl := guideTest(t, nil, nil)
	saved := serviceState
	serviceState = func() string { return "Running" }
	t.Cleanup(func() { serviceState = saved })
	m, out := keyMenu(t, ctl, "1 h")
	must(t, m.diagnostics())
	if !strings.Contains(out.String(), "Press a key: 1\n\n# home-ci ") ||
		!strings.Contains(out.String(), "\n\nPress any key to continue:") {
		t.Fatal(out.String())
	}
}

func TestImageToolDetailsListsOnlySelectedImagesNextBake(t *testing.T) {
	ctl := guideTest(t, nil, nil)
	must(t, saveJSON(ctl.ToolsFile, map[string]map[string]toolEntry{
		"ubuntu-x64": {
			"rust@1.100.1":             {Install: `rust[targets="x86_64-unknown-linux-gnu"]@1.100.1`},
			"package apt:libgtk-3-dev": {Install: "package apt:libgtk-3-dev"},
		},
		"windows-x64": {"node@26.0.0": {Install: "node@26.0.0"}},
	}))
	m, out := keyMenu(t, ctl, "31 hh")
	must(t, m.diagnostics())
	for _, want := range []string{"3. Image tools and packages", "ubuntu-x64 (2 recorded items)",
		"windows-x64 (1 recorded item)", "## ubuntu-x64 — next rebuild", "### Tools (1)",
		`rust[targets="x86_64-unknown-linux-gnu"]@1.100.1`, "### System packages (1)", "- apt:libgtk-3-dev"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q: %s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "node@26.0.0") {
		t.Fatal("showed tools of another image")
	}
}

func TestImageToolDetailsEmptyInventory(t *testing.T) {
	m, out := keyMenu(t, guideTest(t, nil, nil), "1 h")
	must(t, m.imageTools())
	if strings.Count(out.String(), "None recorded.") != 2 {
		t.Fatal(out.String())
	}
}

func TestUpdateMenuSwitchesChannelsAndReopens(t *testing.T) {
	releaseServer(t, map[string]string{"latest": "v1.0.0", "tags/edge": edgeTag})
	saved, savedVersion := launch, Version
	t.Cleanup(func() { launch, Version = saved, savedVersion })
	for _, tc := range []struct{ current, choice, channel, target string }{
		{"1.0.0", "2", edgeTag, testEdgeVersion},
		{testEdgeVersion, "2", stableChannel, "1.0.0"},
		{olderEdgeVersion, "1", edgeTag, testEdgeVersion},
	} {
		Version = tc.current
		var commands []string
		launch = func(args ...string) int { commands = append(commands, strings.Join(args, " ")); return 0 }
		m, out := keyMenu(t, guideTest(t, nil, nil), tc.choice+"y")
		if err := m.updates(); !errors.Is(err, errMenuUpdated) {
			t.Fatalf("%+v: %v", tc, err)
		}
		if len(commands) != 1 || commands[0] != "upgrade --to "+tc.channel || !strings.Contains(out.String(), tc.target) {
			t.Fatalf("%+v: commands %v; output %s", tc, commands, out.String())
		}
	}
}

func TestUpdateMenuCurrentEdgeAndMissingStableAreNotInstalled(t *testing.T) {
	releaseServer(t, map[string]string{"tags/edge": edgeTag})
	saved, savedVersion := launch, Version
	t.Cleanup(func() { launch, Version = saved, savedVersion })
	launch = func(...string) int { t.Fatal("launched unexpectedly"); return 1 }
	Version = testEdgeVersion
	ctl := guideTest(t, nil, nil)
	must(t, os.MkdirAll(filepath.Join(ctl.Root, "app"), 0o755))
	must(t, os.WriteFile(filepath.Join(ctl.Root, "app", "version.txt"), []byte(testEdgeVersion), 0o644))
	m, out := keyMenu(t, ctl, "1 2 0")
	must(t, m.updates())
	if !strings.Contains(out.String(), "home-ci is up to date") || !strings.Contains(out.String(), "no stable release yet") ||
		strings.Contains(out.String(), "Install this version?") {
		t.Fatal(out.String())
	}
}

func TestControllerMenuUsesCurrentState(t *testing.T) {
	savedState, savedLaunch := serviceState, launch
	t.Cleanup(func() { serviceState = savedState; launch = savedLaunch })
	for _, tc := range []struct {
		state, action, want string
		drain               bool
	}{
		{"Running", "Stop controller after current job", "stop", false},
		{"Ready", "Start controller", "start", false},
		{"Running", "Start controller", "start", true},
		{"Not installed", "Install and start controller", "start", false},
	} {
		t.Run(tc.state+tc.action, func(t *testing.T) {
			ctl := guideTest(t, nil, nil)
			if tc.drain {
				must(t, os.WriteFile(ctl.DrainFile, nil, 0o644))
			}
			serviceState = func() string { return tc.state }
			var commands []string
			launch = func(args ...string) int { commands = append(commands, strings.Join(args, " ")); return 0 }
			m, out := keyMenu(t, ctl, "1y ")
			must(t, m.controllerMenu())
			if len(commands) != 1 || commands[0] != tc.want || !strings.Contains(out.String(), tc.action) {
				t.Fatalf("commands %v, output %s", commands, out.String())
			}
		})
	}
}

func TestSingleChoiceUsesPagesAndVimKeys(t *testing.T) {
	choices := make([]string, 20)
	for i := range choices {
		choices[i] = fmt.Sprintf("log-%02d", i+1)
	}
	for _, tc := range []struct{ keys, want string }{
		{"1", "log-01"},
		{"j1", "log-10"},
		{"jj2", "log-20"},
		{"jjk9", "log-18"},
		{"+=2", "log-20"},
		{"=+\u002d9", "log-18"},
		{"+-1", "log-01"},
		{"jkh", ""},
		{"j0", ""},
	} {
		m, out := keyMenu(t, nil, tc.keys)
		chosen, err := m.choose(choices, false)
		must(t, err)
		if tc.want == "" && len(chosen) != 0 || tc.want != "" && (len(chosen) != 1 || chosen[0] != tc.want) {
			t.Fatalf("%q: chose %v, want %q", tc.keys, chosen, tc.want)
		}
		if strings.Contains(out.String(), "10. ") || !strings.Contains(out.String(), "Page 1 of 3") {
			t.Fatal(out.String())
		}
	}
	m, _ := keyMenu(t, nil, "jq")
	if _, err := m.choose(choices, false); !errors.Is(err, errEndOfInput) {
		t.Fatalf("quit: %v", err)
	}
}

func TestMenuKeysAndTextInputAreSeparate(t *testing.T) {
	m, _ := keyMenu(t, nil, "2yh")
	m.in = bufio.NewReader(strings.NewReader("path with spaces\n"))
	chosen, err := m.choose([]string{"one", "two"}, false)
	if err != nil || len(chosen) != 1 || chosen[0] != "two" {
		t.Fatalf("selection %v %v", chosen, err)
	}
	yes, err := m.yes("Continue?")
	if err != nil || !yes {
		t.Fatalf("confirm %v %v", yes, err)
	}
	text, err := m.input("Path: ")
	if err != nil || text != "path with spaces" {
		t.Fatalf("text %q %v", text, err)
	}
	key, err := m.selectKey()
	if err != nil || key != "h" {
		t.Fatalf("back %q %v", key, err)
	}
}

func TestStartRepairsMissingServiceWithoutBuilding(t *testing.T) {
	ctl := guideTest(t, nil, nil)
	calls := 0
	install := func(root string) error {
		calls++
		if root != ctl.Root {
			return fmt.Errorf("unexpected root %q", root)
		}
		return nil
	}
	if err := ensureControllerInstalled(ctl, "Not installed", install); err == nil || calls != 0 {
		t.Fatal("installed before setup")
	}
	must(t, saveJSON(ctl.BasesFile, map[string]Record{"ubuntu-x64": {"name": "existing"}}))
	if err := ensureControllerInstalled(ctl, "Not installed", install); err == nil || calls != 0 {
		t.Fatal("installed before GitHub setup")
	}
	ctl.GitHub = &GitHub{}
	must(t, ensureControllerInstalled(ctl, "Ready", install))
	if calls != 0 {
		t.Fatal("reinstalled an existing service")
	}
	must(t, ensureControllerInstalled(ctl, "Not installed", install))
	if calls != 1 {
		t.Fatal("did not install missing service")
	}
}
