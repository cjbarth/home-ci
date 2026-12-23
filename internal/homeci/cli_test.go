package homeci

// The commands: their settings, the onboarding steps, errors and help.

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// captureOutput runs f with its standard output and error going to buffers.
func captureOutput(t *testing.T, f func()) (string, string) {
	files := [2]*os.File{}
	for i := range files {
		file, err := os.CreateTemp(t.TempDir(), "out")
		must(t, err)
		files[i] = file
	}
	savedOut, savedErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = files[0], files[1]
	func() {
		defer func() { os.Stdout, os.Stderr = savedOut, savedErr }()
		f()
	}()
	var text [2]string
	for i, file := range files {
		data, _ := os.ReadFile(file.Name())
		file.Close()
		text[i] = string(data)
	}
	return text[0], text[1]
}

func TestSettingsWithoutOwnersLeaveGitHubUnconfigured(t *testing.T) {
	logged := captureLog(t)
	old := Record{"github": map[string]any{"app_id": "1", "key": "/no/such/key.pem", "repository": "octo/app"}}
	if githubFor(old) != nil || githubFor(Record{}) != nil || !strings.Contains(logged.String(), "--owner") {
		t.Fatalf("log %q", logged)
	}
}

func TestAMissingKeyFileLeavesGitHubUnconfigured(t *testing.T) {
	logged := captureLog(t)
	settings := Record{"github": map[string]any{"app_id": "1", "key": "/no/such/key.pem", "owners": []any{"octo"}}}
	if githubFor(settings) != nil || !strings.Contains(logged.String(), "configure-github") {
		t.Fatalf("log %q", logged)
	}
}

func TestSettingsWithOwnersMakeAClient(t *testing.T) {
	key := filepath.Join(t.TempDir(), "key.pem")
	must(t, os.WriteFile(key, privateKeyPEM(t), 0o600))
	settings := Record{"github": map[string]any{"app_id": "1", "key": key, "owners": []any{"Octo"},
		"public_repositories": []any{"octo/site"}}}
	client := githubFor(settings)
	if client == nil || client.AppID != "1" || strings.Join(client.Owners, ",") != "octo" || !client.public["octo/site"] {
		t.Fatalf("client %+v", client)
	}
}

type tokens struct{ answers []error }

func (f *tokens) Token(string) (string, error) {
	if len(f.answers) == 0 {
		return "token", nil
	}
	err := f.answers[0]
	if len(f.answers) > 1 {
		f.answers = f.answers[1:]
	}
	return "", err
}

func TestWaitingEndsWhenTheAppIsInstalled(t *testing.T) {
	var sleeps []time.Duration
	at := time.Unix(0, 0)
	waiter := installationWaiter{func(d time.Duration) { sleeps = append(sleeps, d) }, func() time.Time { return at }, 15}
	notInstalled := &NotInstalledError{Message: "no"}
	installed := waiter.wait(&tokens{[]error{notInstalled, notInstalled, nil}}, "octo", &bytes.Buffer{})
	if !installed || len(sleeps) != 2 || sleeps[0] != 5*time.Second {
		t.Fatalf("%v %v", installed, sleeps)
	}
}

func TestWaitingGivesUpAndSaysHowToCheck(t *testing.T) {
	times := []time.Time{time.Unix(0, 0), time.Unix(10, 0), time.Unix(10_000, 0)}
	clock := func() time.Time {
		now := times[0]
		if len(times) > 1 {
			times = times[1:]
		}
		return now
	}
	var out bytes.Buffer
	waiter := installationWaiter{func(time.Duration) {}, clock, 15}
	if waiter.wait(&tokens{[]error{&NotInstalledError{Message: "no"}}}, "octo", &out) || !strings.Contains(out.String(), "status") {
		t.Fatalf("output %q", out.String())
	}
	out.Reset()
	if waiter.wait(&tokens{[]error{errors.New("HTTP 500")}}, "octo", &out) || !strings.Contains(out.String(), "HTTP 500") {
		t.Fatalf("output %q", out.String())
	}
}

type reach map[string][3]any

func (r reach) Reach(owner string) ([]string, []string, error) {
	answer := r[owner]
	err, _ := answer[2].(error)
	served, _ := answer[0].([]string)
	public, _ := answer[1].([]string)
	return served, public, err
}

func TestTheReachReportNamesLeftOutPublicRepositories(t *testing.T) {
	var out bytes.Buffer
	reportReach(reach{"octo": {[]string{"octo/app"}, []string{"octo/site"}, nil},
		"team": {nil, nil, &NotInstalledError{Message: "Install it: URL", InstallURL: "URL"}}, "empty": {nil, nil, nil}},
		[]string{"octo", "team", "empty"}, &out)
	flat := strings.Join(strings.Fields(out.String()), " ")
	for _, want := range []string{"## Repositories", "- octo: 1 repository: octo/app",
		"Left out because they are public: octo/site", "- team: the App is not installed yet. The owner of team installs it at URL",
		"- empty: 0 repositories. Select repositories"} {
		if !strings.Contains(flat, want) {
			t.Fatalf("no %q in\n%s", want, out.String())
		}
	}
}

func TestAnotherOwnerNeedsAPublicApp(t *testing.T) {
	_, err := runCreateApp(&options{owners: repeated{"friend"}}, t.TempDir(), Record{}, "config.json", nil)
	var usageErr *usageError
	if !errors.As(err, &usageErr) || !strings.Contains(err.Error(), "--public") {
		t.Fatalf("error %v", err)
	}
}

func TestConfigureGitHubNeedsAnAppWhenTheHostHasNone(t *testing.T) {
	_, err := runConfigureGitHub(&options{owners: repeated{"octo"}}, t.TempDir(), Record{}, "config.json", nil)
	var usageErr *usageError
	if !errors.As(err, &usageErr) || !strings.Contains(err.Error(), "--app-id") {
		t.Fatalf("error %v", err)
	}
}

func TestGitHubConfigurationHoldsAndReleasesControllerLock(t *testing.T) {
	c := newControllerTest(t)
	ctl := c.make(newFakeBackend(0), &fakeGitHub{})
	savedState := serviceState
	serviceState = func() string { return "Ready" }
	t.Cleanup(func() { serviceState = savedState })
	other := &Lock{path: ctl.lock.path}
	defer other.release()
	changed := false
	must(t, applyGitHubConfiguration(ctl, func() error {
		changed = true
		if held, err := other.acquire(false); held || err != nil {
			t.Fatalf("lock not held during configuration: %v, %v", held, err)
		}
		return nil
	}))
	if held, err := other.acquire(false); !changed || !held || err != nil {
		t.Fatalf("changed %v, lock available %v, error %v", changed, held, err)
	}
}

func TestGitHubConfigurationKeepsOldAppWhileJobNeedsRecovery(t *testing.T) {
	c := newControllerTest(t)
	ctl := c.make(newFakeBackend(0), &fakeGitHub{busy: true})
	savedState := serviceState
	serviceState = func() string { return "Ready" }
	t.Cleanup(func() { serviceState = savedState })
	must(t, ctl.RunJob(repo, "linux-x64"))
	err := applyGitHubConfiguration(ctl, func() error {
		t.Fatal("changed GitHub settings while a runner still needs recovery")
		return nil
	})
	if err == nil || !exists(ctl.ActiveFile) {
		t.Fatalf("error %v, journal %v", err, exists(ctl.ActiveFile))
	}
	other := &Lock{path: ctl.lock.path}
	defer other.release()
	if held, err := other.acquire(false); !held || err != nil {
		t.Fatalf("lock not released: %v, %v", held, err)
	}
}

// notAHost runs the commands with a state folder of the test's, on a
// computer that has no images to build.
func notAHost(t *testing.T) string {
	root := t.TempDir()
	savedRoot, savedBackends := stateRoot, hostBackends
	stateRoot = func() string { return root }
	hostBackends = func(string, Record) map[string]Backend { return nil }
	t.Cleanup(func() { stateRoot, hostBackends = savedRoot, savedBackends })
	return root
}

func TestAnErrorIsAMessageWithAHint(t *testing.T) {
	root := notAHost(t)
	var code int
	_, errText := captureOutput(t, func() { code = Main([]string{"status"}) })
	flat := strings.Join(strings.Fields(errText), " ")
	if code != 1 || !strings.HasPrefix(flat, "home-ci: home-ci runs on a Windows 11") ||
		!strings.Contains(flat, "Add --debug") || !strings.Contains(flat, filepath.Join(root, "logs")) {
		t.Fatalf("exit %d, %q", code, errText)
	}
	_, errText = captureOutput(t, func() { code = Main([]string{"--debug", "status"}) })
	if code != 1 || strings.Contains(errText, "Add --debug") {
		t.Fatalf("exit %d, %q", code, errText)
	}
}

func TestUsageErrorsExitWithTwo(t *testing.T) {
	notAHost(t)
	for _, args := range [][]string{{"nonsense"}, {"configure-github"}, {"install", "--bogus"}} {
		var code int
		_, errText := captureOutput(t, func() { code = Main(args) })
		if code != 2 || !strings.HasPrefix(errText, "home-ci: ") {
			t.Fatalf("%v: exit %d, %q", args, code, errText)
		}
	}
}

func TestCreateAppRunsOnAComputerThatIsNotAHost(t *testing.T) {
	root := notAHost(t)
	saved := createAppStep
	t.Cleanup(func() { createAppStep = saved })
	createAppStep = func(organization, name string, public bool, send HTTPFunc, open func(string), timeout time.Duration) (*MadeApp, error) {
		made := &MadeApp{ID: 42, Slug: "home-ci", HTMLURL: "https://github.com/apps/home-ci", PEM: string(privateKeyPEM(t))}
		made.Owner.Login = "octo"
		return made, nil
	}
	savedWait := waitForInstallation
	waitForInstallation = func(*GitHub, string) bool { return false }
	t.Cleanup(func() { waitForInstallation = savedWait })
	savedBrowser := browserOpener
	browserOpener = func(string) {}
	t.Cleanup(func() { browserOpener = savedBrowser })
	var code int
	out, _ := captureOutput(t, func() { code = Main([]string{"create-app", "--public", "--owner", "friend"}) })
	settings, err := loadRecord(filepath.Join(root, "config.json"))
	must(t, err)
	github := settingsGitHub(settings)
	flat := strings.Join(strings.Fields(out), " ")
	if code != 0 || str(github, "app_id") != "42" || strings.Join(stringList(github["owners"]), ",") != "octo,friend" ||
		!strings.Contains(flat, "This computer does not run jobs. On each computer that does: 1. Open the App's "+
			"settings in a browser there: https://github.com/settings/apps/home-ci") ||
		!strings.Contains(flat, "choose 3, then 1, and answer y. 4. Enter the App ID 42") ||
		!strings.Contains(flat, "for this computer only, in "+filepath.Join(root, "github-app.pem")) ||
		!strings.Contains(flat, "configure-github --app-id 42 --private-key FILE --owner octo --owner friend") ||
		!strings.Contains(flat, "## Send this link to the owner of friend https://github.com/apps/home-ci/installations/new") ||
		!strings.Contains(flat, "Tell them first: - Their jobs") ||
		!strings.Contains(flat, "Never copy a key to another computer") {
		t.Fatalf("exit %d, %v\n%s", code, settings, out)
	}
	if info, err := os.Stat(filepath.Join(root, "github-app.pem")); err != nil || info.Mode().Perm()&0o077 != 0 && runtime.GOOS != "windows" {
		t.Fatalf("key %v %v", info, err)
	}
}

func TestEveryCommandHasHelpButServe(t *testing.T) {
	var out bytes.Buffer
	mainHelp(&out)
	for _, spec := range commands {
		listed := strings.Contains(out.String(), "\n  "+spec.name+" ")
		if listed == (spec.name == "serve") {
			t.Fatalf("%s listed: %v\n%s", spec.name, listed, out.String())
		}
		if spec.name != "serve" {
			var help bytes.Buffer
			if o, err := parse([]string{spec.name, "--help"}, &help); o != nil || err != nil ||
				!strings.Contains(help.String(), "home-ci "+spec.name) {
				t.Fatalf("%s: %v %v\n%s", spec.name, o, err, help.String())
			}
		}
	}
}

func TestErrorsStartWithACapitalUnlessANameDoes(t *testing.T) {
	for text, want := range map[string]string{"no space left": "No space left", "home-ci runs": "home-ci runs",
		"qemu-img failed": "qemu-img failed", "GitHub said no": "GitHub said no", "": ""} {
		if got := sentence(text); got != want {
			t.Fatalf("%q: %q", text, got)
		}
	}
}

func TestPreparingTheHostComesBeforeBuildingAndOnlyThen(t *testing.T) {
	root := t.TempDir()
	savedRoot, savedBackends, savedPrepare := stateRoot, hostBackends, prepareHost
	t.Cleanup(func() { stateRoot, hostBackends, prepareHost = savedRoot, savedBackends, savedPrepare })
	stateRoot = func() string { return root }
	hostBackends = func(string, Record) map[string]Backend { return map[string]Backend{"linux": newFakeBackend(1)} }
	var prepared []bool
	prepareHost = func(upgrade bool) (bool, error) {
		prepared = append(prepared, upgrade)
		return false, nil
	}
	for _, action := range []string{"install", "refresh", "check-updates"} {
		if code, err := runCommand(&options{action: action}); code != restartExit || err != nil {
			t.Fatalf("%s: %d %v", action, code, err)
		}
	}
	if len(prepared) != 3 || !prepared[0] || !prepared[1] || prepared[2] {
		t.Fatalf("prepared %v", prepared)
	}
	captureOutput(t, func() {
		for _, action := range []string{"stop", "status"} {
			if _, err := runCommand(&options{action: action}); err != nil {
				t.Fatalf("%s: %v", action, err)
			}
		}
	})
	if len(prepared) != 3 || !exists(filepath.Join(root, "drain.request")) {
		t.Fatalf("prepared %v", prepared)
	}
}

// --- the guide ---------------------------------------------------------------------

func guideTest(t *testing.T, records map[string]Record, extra map[string][]string) *Controller {
	saved := hostBases
	hostBases = func() []string { return []string{"ubuntu-x64", "windows-x64"} }
	t.Cleanup(func() { hostBases = saved })
	root := t.TempDir()
	labels, err := Labels(extra)
	must(t, err)
	ctl, err := NewController(root, nil, map[string]Backend{"hyperv": newFakeBackend(1)}, labels, nil, nil)
	must(t, err)
	if records != nil {
		must(t, saveJSON(ctl.BasesFile, records))
	}
	return ctl
}

func TestTheStepsLeadFromNothingToReady(t *testing.T) {
	github := Record{"github": map[string]any{"app_id": "1", "owners": []any{"octo"}}}
	nothing := nextSteps(guideTest(t, nil, nil), Record{}, "Not installed")
	if len(nothing) != 2 || !strings.Contains(nothing[0], "create-app") || !strings.Contains(nothing[1], "choose 1 (Manage images)") {
		t.Fatalf("steps %q", nothing)
	}
	images := guideTest(t, map[string]Record{"ubuntu-x64": {"name": "hc-base-ubuntu-x64-1", "os": "linux", "built_at": float64(time.Now().Unix())}}, nil)
	for state, want := range map[string]string{"Ready": "start", "Not installed": "start"} {
		if steps := nextSteps(images, github, state); !strings.Contains(steps[0], want) {
			t.Fatalf("%s: %q", state, steps)
		}
	}
	if steps := nextSteps(images, Record{}, "Not installed"); !strings.Contains(steps[0], "create-app") {
		t.Fatalf("steps %q", steps)
	}
	ready := nextSteps(images, github, "Running")
	if len(ready) != 1 || !strings.Contains(ready[0], "runs-on: home-ci-ubuntu-x64") {
		t.Fatalf("steps %q", ready)
	}
	must(t, os.WriteFile(images.DrainFile, nil, 0o644))
	if steps := nextSteps(images, github, "Running"); !strings.Contains(steps[0], "stops after its current job") {
		t.Fatalf("steps %q", steps)
	}
}

func TestStatusReadsAsText(t *testing.T) {
	ctl := guideTest(t, map[string]Record{"ubuntu-x64": {"name": "hc-base-ubuntu-x64-1", "os": "linux", "built_at": 0}},
		map[string][]string{"ci": {"ubuntu-x64"}})
	must(t, saveJSON(ctl.ToolsFile, map[string]any{"ubuntu-x64": map[string]any{"jq@1.7.1": map[string]any{}}}))
	text := statusText(ctl, Record{"github": map[string]any{"app_id": "1", "owners": []any{"octo"}}}, "Running",
		"0.1.0", "0.1.0", 12.34)
	for _, want := range []string{"# home-ci 0.1.0\n\n- Controller:", "GitHub: App 1, serving octo", "| ubuntu-x64     | unknown",
		"the next refresh bakes in 1 recorded tool or package", "| windows-x64    | Not built",
		"\n\n## Custom runner labels\n\n- ci -> ubuntu-x64", "Free space: 12.3 GiB", "\n\n## Rebuild schedule\n\n", "\n\n## Storage\n\n", "\n\n## Next\n\n- Rebuild due:"} {
		if !strings.Contains(text, want) {
			t.Fatalf("no %q in\n%s", want, text)
		}
	}
	if text := statusText(ctl, Record{}, "Running", "0.2.0", "0.1.0", 1); !strings.Contains(text,
		"# home-ci 0.2.0\n\n- Boot service version: 0.1.0") {
		t.Fatalf("status\n%s", text)
	}
}

func TestSentencesWrapAtEightyCharacters(t *testing.T) {
	path := `C:\ProgramData\HomeCI\` + strings.Repeat("x", 90)
	text := wrap("Next: Make the GitHub App and install it on your repositories: home-ci create-app (menu 5). " +
		"See " + path + ".\n  Left out because they are public: octo/site, octo/docs, octo/blog. Anyone can open one.")
	lines := strings.Split(text, "\n")
	for _, line := range lines {
		if len(line) > lineWidth && !strings.Contains(line, path) {
			t.Fatalf("line of %d: %q", len(line), line)
		}
	}
	if lines[0] != "Next: Make the GitHub App and install it on your repositories: home-ci" ||
		lines[2] != path+"." || lines[4] != "  open one." || strings.Contains(text, " \n") {
		t.Fatalf("wrapped\n%s", text)
	}
	if wrap("short") != "short" || wrap("") != "" || wrap("a\n\nb") != "a\n\nb" {
		t.Fatal("short text changed")
	}
}

func TestTheImageTableWrapsUnderItsStatusColumn(t *testing.T) {
	var out bytes.Buffer
	showImages(&out, []ImageStatus{{BaseID: "windows-x64", AgeDays: 1, Rebuild: "due",
		Notes: []string{"Scheduled rebuild due", "Configuration changed", "Upstream not checked"}}})
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || len(lines[1]) > lineWidth || lines[2] != strings.Repeat(" ", 33)+"Upstream not checked" {
		t.Fatalf("table\n%s", out.String())
	}
}

func TestTheMenuAsksWhoseRepositoriesTheAppServes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	var launched []string
	saved := launch
	launch = func(args ...string) int { launched = args; return 0 }
	t.Cleanup(func() { launch = saved })
	for input, want := range map[string][]string{
		"n\n\n":              {"create-app"},
		"n\ny\nRickyb1194\n": {"create-app", "--public", "--owner", "Rickyb1194"},
		"y\n42\n\"C:\\Users\\me\\Downloads\\github-app.pem\" \nme Rickyb1194\n": {"configure-github", "--app-id", "42",
			"--private-key", `C:\Users\me\Downloads\github-app.pem`, "--owner", "me", "--owner", "Rickyb1194"},
	} {
		launched = nil
		var out bytes.Buffer
		m := &menu{in: bufio.NewReader(strings.NewReader(input)), out: &out}
		must(t, m.configureGitHub())
		if strings.Join(launched, "|") != strings.Join(want, "|") {
			t.Fatalf("%q: launched %q\n%s", input, launched, out.String())
		}
	}
}

func TestAnAppNameGivesItsID(t *testing.T) {
	saved := lookUpApp
	t.Cleanup(func() { lookUpApp = saved })
	lookUpApp = func(name string) ([]byte, error) {
		if name == "home-ci-cjbarth" {
			return []byte(`{"id": 6347265, "slug": "home-ci-cjbarth"}`), nil
		}
		return nil, errors.New("HTTP 404")
	}
	for text, want := range map[string]string{"6347265": "6347265", " home-ci-cjbarth ": "6347265", "": ""} {
		if got, err := appIDFor(text); err != nil || got != want {
			t.Fatalf("%q: %q, %v", text, got, err)
		}
	}
	if _, err := appIDFor("a-private-app"); err == nil || !strings.Contains(err.Error(), "is not an App ID") {
		t.Fatalf("a private App's name: %v", err)
	}
}

func TestTheMenuOffersTheNewestKeyInDownloads(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	downloads := filepath.Join(home, "Downloads")
	must(t, os.MkdirAll(downloads, 0o755))
	old, newest := filepath.Join(downloads, "a.2026-01-01.private-key.pem"), filepath.Join(downloads, "a.2026-12-22.private-key.pem")
	must(t, os.WriteFile(old, nil, 0o600))
	must(t, os.WriteFile(newest, nil, 0o600))
	must(t, os.Chtimes(old, time.Unix(1, 0), time.Unix(1, 0)))
	var launched []string
	saved := launch
	launch = func(args ...string) int { launched = args; return 1 }
	t.Cleanup(func() { launch = saved })
	var out bytes.Buffer
	m := &menu{in: bufio.NewReader(strings.NewReader("y\n42\n\nme\n")), out: &out}
	must(t, m.configureGitHub())
	if strings.Join(launched, "|") != "configure-github|--app-id|42|--private-key|"+newest+"|--owner|me" {
		t.Fatalf("launched %q\n%s", launched, out.String())
	}
}

func TestExistingImagesNeedOnlyControllerInstallation(t *testing.T) {
	ctl := guideTest(t, map[string]Record{"ubuntu-x64": {"name": "existing"}}, nil)
	backend := newFakeBackend(1)
	ctl.Backends[Bases["ubuntu-x64"].Backend] = backend
	backend.bases["existing"] = true
	ready, err := existingInstallImages(ctl, []string{"ubuntu-x64"})
	must(t, err)
	if ready {
		t.Fatal("no GitHub App")
	}
	ctl.GitHub = &fakeGitHub{}
	for _, tc := range []struct {
		images []string
		ready  bool
	}{
		{[]string{"ubuntu-x64"}, true},
		{[]string{"ubuntu-x64", "windows-x64"}, false},
		{[]string{"unknown"}, false},
		{nil, false},
	} {
		ready, err := existingInstallImages(ctl, tc.images)
		must(t, err)
		if ready != tc.ready {
			t.Fatalf("%v: ready %v; want %v", tc.images, ready, tc.ready)
		}
	}
	delete(backend.bases, "existing")
	ready, err = existingInstallImages(ctl, []string{"ubuntu-x64"})
	must(t, err)
	if ready {
		t.Fatal("a missing image with a stale record was not detected")
	}
}

func TestControllerUpdateAuthorizesBeforeDraining(t *testing.T) {
	ctl := guideTest(t, nil, nil)
	held, err := ctl.lock.acquire(false)
	must(t, err)
	if !held {
		t.Fatal("could not lock the controller")
	}
	defer ctl.lock.release()
	denied := errors.New("authorization denied")
	err = reinstallController(ctl, func() (func(), error) {
		if exists(ctl.DrainFile) {
			t.Fatal("controller drain started before authorization")
		}
		return nil, denied
	}, func(string) error {
		t.Fatal("installed after authorization failure")
		return nil
	}, func() error {
		t.Fatal("restarted after authorization failure")
		return nil
	})
	if !errors.Is(err, denied) || exists(ctl.DrainFile) {
		t.Fatalf("error %v; drain exists %v", err, exists(ctl.DrainFile))
	}
}

func TestControllerUpdateRestartsAfterInstallFailure(t *testing.T) {
	ctl := guideTest(t, nil, nil)
	installErr, startErr := errors.New("installation failed"), errors.New("start failed")
	for _, tc := range []struct {
		install, start error
	}{
		{},
		{installErr, nil},
		{installErr, startErr},
		{nil, startErr},
	} {
		var calls []string
		err := reinstallController(ctl, func() (func(), error) {
			calls = append(calls, "authorize")
			return func() { calls = append(calls, "release authorization") }, nil
		}, func(root string) error {
			calls = append(calls, "install")
			if root != ctl.Root || exists(ctl.DrainFile) {
				t.Fatal("wrong root or drain still set")
			}
			return tc.install
		}, func() error {
			calls = append(calls, "start")
			return tc.start
		})
		if strings.Join(calls, ",") != "authorize,install,start,release authorization" {
			t.Fatalf("calls %v", calls)
		}
		if (err == nil) != (tc.install == nil && tc.start == nil) ||
			(tc.install != nil && !errors.Is(err, tc.install)) ||
			(tc.start != nil && !errors.Is(err, tc.start)) {
			t.Fatalf("errors %v, %v: got %v", tc.install, tc.start, err)
		}
	}
}
