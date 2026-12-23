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
	m, out := keyMenu(t, ctl, "h1h203h4h5hq")
	if err := m.loop(); !errors.Is(err, errEndOfInput) {
		t.Fatalf("menu error: %v", err)
	}
	for _, want := range []string{
		"1. Manage images", "2. Manage controller", "3. Configuration",
		"4. Status and logs", "5. Update home-ci", "0. Exit (q)",
		"1. Install and start controller", "2. App deployments", "2. View logs", "Update channel:",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "11. Set up") || strings.Contains(out.String(), "View storage requirements") {
		t.Fatalf("old menu entries: %s", out.String())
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
