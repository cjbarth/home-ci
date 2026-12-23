package homeci

import (
	"archive/zip"
	"bufio"
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

var testIOSRule = IOSDeployment{Repo: "octo/app", Workflow: "ios.yml", Branch: "main", Artifact: iosArtifactName, UDID: "00008030-0012345678901234"}

func iosRunAnswer(id, attempt int, event, branch, head, conclusion string) object {
	return object{"id": id, "run_number": id, "run_attempt": attempt, "created_at": "2026-12-20T10:00:00Z",
		"status": "completed", "event": event, "conclusion": conclusion, "head_branch": branch,
		"repository": object{"full_name": testIOSRule.Repo}, "head_repository": object{"full_name": head}}
}

func iosRunRoutes(push, manual any, private bool) map[string]func(map[string]string) answer {
	return baseRoutes(map[string]func(map[string]string) answer{
		"GET /installation/repositories?per_page=100&page=1":                                                               route(answer{200, object{"repositories": array{object{"full_name": repo, "private": private}}}, nil}),
		"GET /repos/octo/app/actions/workflows/ios.yml/runs?branch=main&status=success&event=push&per_page=1":              route(answer{200, object{"workflow_runs": push}, nil}),
		"GET /repos/octo/app/actions/workflows/ios.yml/runs?branch=main&status=success&event=workflow_dispatch&per_page=1": route(answer{200, object{"workflow_runs": manual}, nil}),
	})
}

func TestIOSRunSelectsOnlyTrustedSuccessfulRun(t *testing.T) {
	for _, test := range []struct {
		name         string
		push, manual any
		want         int64
	}{
		{"latest", array{iosRunAnswer(20, 1, "push", "main", repo, "success")}, array{iosRunAnswer(21, 2, "workflow_dispatch", "main", repo, "success")}, 21},
		{"fork", array{iosRunAnswer(20, 1, "push", "main", "fork/app", "success")}, array{}, 0},
		{"wrong branch", array{iosRunAnswer(20, 1, "push", "other", repo, "success")}, array{}, 0},
		{"pull request target", array{iosRunAnswer(20, 1, "pull_request_target", "main", repo, "success")}, array{}, 0},
		{"failed", array{iosRunAnswer(20, 1, "push", "main", repo, "failure")}, array{}, 0},
		{"no runs", array{}, array{}, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			g, _ := newTestGitHub(t, iosRunRoutes(test.push, test.manual, true), nil, nil)
			got, err := g.LatestIOSRun(testIOSRule)
			if err != nil || got.ID != test.want {
				t.Fatalf("run = %+v, err = %v", got, err)
			}
		})
	}
	g, api := newTestGitHub(t, iosRunRoutes(array{}, array{}, false), nil, nil)
	if _, err := g.LatestIOSRun(testIOSRule); err == nil {
		t.Fatal("a public repository must be explicitly served")
	}
	for _, call := range api.calls {
		if strings.Contains(call.path, "/actions/workflows/") {
			t.Fatal("read workflow outside allowed repositories")
		}
	}
}

func testZip(t *testing.T, names []string, contents []byte) []byte {
	t.Helper()
	var data bytes.Buffer
	z := zip.NewWriter(&data)
	for _, name := range names {
		f, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(contents); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func zipIPA(t *testing.T, names ...string) []byte {
	t.Helper()
	ipa := testZip(t, []string{"Payload/Example.app/Info.plist"}, []byte("test plist"))
	return testZip(t, names, ipa)
}

func TestIOSArtifactExtractOnlyOneNamedFile(t *testing.T) {
	for _, names := range [][]string{{"../app.ipa"}, {"/app.ipa"}, {"wrong.ipa"}, {"app.ipa", "evil"}} {
		if _, err := extractIOSIPA(zipIPA(t, names...), iosArtifact{}, t.TempDir()); err == nil {
			t.Fatalf("accepted %q", names)
		}
	}
	data := zipIPA(t, iosIPAName)
	root := t.TempDir()
	if _, err := extractIOSIPA(data, iosArtifact{Digest: "sha256:bad"}, root); err == nil {
		t.Fatal("accepted digest mismatch")
	}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(data))
	p, err := extractIOSIPA(data, iosArtifact{Digest: digest}, root)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, testZip(t, []string{"Payload/Example.app/Info.plist"}, []byte("test plist"))) {
		t.Fatalf("unexpected IPA: %v", err)
	}
	for _, invalid := range [][]byte{
		[]byte("not a ZIP"),
		testZip(t, []string{"AndroidManifest.xml"}, []byte("not an IPA")),
		testZip(t, []string{"Payload/A.app/Info.plist", "Payload/B.app/Info.plist"}, []byte("two apps")),
	} {
		if _, err := extractIOSIPA(testZip(t, []string{iosIPAName}, invalid), iosArtifact{}, t.TempDir()); err == nil {
			t.Fatal("accepted invalid IPA")
		}
	}
}

func TestIOSArtifactFromRun(t *testing.T) {
	data := zipIPA(t, iosIPAName)
	routes := iosRunRoutes(array{}, array{}, true)
	artifactPath := "GET /repos/octo/app/actions/runs/20/artifacts?name=home-ci-ios&per_page=100&page=1"
	routes[artifactPath] = route(answer{200, object{"artifacts": array{
		object{"id": 42, "name": iosArtifactName, "expired": false, "size_in_bytes": len(data)},
		object{"id": 43, "name": iosArtifactName, "expired": true, "size_in_bytes": len(data)},
	}}, nil})
	routes["GET /repos/octo/app/actions/artifacts/42/zip"] = route(answer{200, data, nil})
	g, _ := newTestGitHub(t, routes, nil, nil)
	a, err := g.IOSArtifact(testIOSRule, iosRun{ID: 20})
	if err != nil || a.ID != 42 {
		t.Fatalf("artifact %+v %v", a, err)
	}
	got, err := g.DownloadIOSArtifact(testIOSRule, a)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("artifact download: %v", err)
	}
	routes[artifactPath] = route(answer{200, object{"artifacts": array{
		object{"id": 42, "name": iosArtifactName, "size_in_bytes": len(data)},
		object{"id": 43, "name": iosArtifactName, "size_in_bytes": len(data)},
	}}, nil})
	if _, err := g.IOSArtifact(testIOSRule, iosRun{ID: 20}); err == nil {
		t.Fatal("ambiguous artifact accepted")
	}
}

type fakeIOSHub struct {
	run       iosRun
	data      []byte
	downloads int
}

func (h *fakeIOSHub) LatestIOSRun(IOSDeployment) (iosRun, error) { return h.run, nil }
func (h *fakeIOSHub) IOSArtifact(IOSDeployment, iosRun) (iosArtifact, error) {
	return iosArtifact{ID: 1, Name: iosArtifactName, Size: int64(len(h.data))}, nil
}
func (h *fakeIOSHub) DownloadIOSArtifact(IOSDeployment, iosArtifact) ([]byte, error) {
	h.downloads++
	return h.data, nil
}

type fakeIOSInstaller struct {
	absent   bool
	installs int
	path     string
}

func (i *fakeIOSInstaller) Ready(string) error {
	if i.absent {
		return fmt.Errorf("offline")
	}
	return nil
}
func (i *fakeIOSInstaller) Install(udid, path string) error {
	i.installs++
	i.path = path
	if udid != testIOSRule.UDID {
		return fmt.Errorf("wrong UDID")
	}
	_, err := os.Stat(path)
	return err
}

func TestIOSDeploymentRetriesAndRemembersAcrossRestart(t *testing.T) {
	root := t.TempDir()
	if err := saveJSON(filepath.Join(root, iosRulesFile), []IOSDeployment{testIOSRule}); err != nil {
		t.Fatal(err)
	}
	hub := &fakeIOSHub{run: iosRun{ID: 20, Number: 20, Attempt: 1, CreatedAt: "2026-12-20T10:00:00Z"}, data: zipIPA(t, iosIPAName)}
	installer := &fakeIOSInstaller{absent: true}
	now := time.Now()
	clock := func() time.Time { return now }
	poll := func() {
		t.Helper()
		if err := (&iosDeployer{Root: root, GitHub: hub, Installer: installer, Clock: clock}).Poll(); err != nil {
			t.Fatal(err)
		}
	}
	poll()
	if hub.downloads != 0 || installer.installs != 0 {
		t.Fatal("downloaded while offline")
	}
	installer.absent = false
	poll()
	if installer.installs != 0 {
		t.Fatal("did not wait before retrying")
	}
	now = now.Add(iosRetry)
	poll()
	if installer.installs != 1 || hub.downloads != 1 {
		t.Fatal("did not install after reconnect")
	}
	if exists(installer.path) {
		t.Fatal("did not remove temporary IPA")
	}
	poll()
	if installer.installs != 1 {
		t.Fatal("installed same run twice")
	}
	hub.run = iosRun{ID: 19, Number: 19, Attempt: 2, CreatedAt: "2026-12-19T10:00:00Z"}
	poll()
	if installer.installs != 1 {
		t.Fatal("installed an older run")
	}
	hub.run = iosRun{ID: 21, Number: 21, Attempt: 1, CreatedAt: "2026-12-21T10:00:00Z"}
	poll()
	if installer.installs != 2 {
		t.Fatal("did not deploy a new build")
	}
	hub.run.Attempt++
	poll()
	if installer.installs != 3 {
		t.Fatal("did not deploy a rerun")
	}
	if err := saveJSON(filepath.Join(root, iosRulesFile), []IOSDeployment{}); err != nil {
		t.Fatal(err)
	}
	hub.run.Attempt++
	poll()
	if installer.installs != 3 {
		t.Fatal("installed after removing deployment")
	}
}

func TestIOSPairInstructions(t *testing.T) {
	for _, fragment := range []string{"Trust", "Finder > Locations", "when on Wi-Fi", "Developer Mode"} {
		if !strings.Contains(iosPairGuide, fragment) {
			t.Errorf("missing %q", fragment)
		}
	}
	for _, fragment := range []string{"app.ipa", "actions/upload-artifact@v4", "home-ci-ios", "Payload"} {
		if !strings.Contains(iosWorkflowExample(iosArtifactName), fragment) {
			t.Errorf("missing %q", fragment)
		}
	}
}

func TestIOSSetupStopsBeforePasswordWhenAnisetteFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Mac host setup")
	}
	root := t.TempDir()
	binary := iosBinary(root)
	if err := os.MkdirAll(filepath.Dir(binary), 0o700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"case \"$1 $2\" in\n" +
		"\"--version \") echo 'xtool " + xtoolVersion + "';;\n" +
		"\"ds anisette\") echo 'private headers'; echo 'server failed' >&2; exit 1;;\n" +
		"*) touch \"$0.login\"; exit 1;;\n" +
		"esac\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	m, out := keyMenu(t, &Controller{Root: root}, "y")
	err := m.setupIOS(nil)
	if err == nil || !strings.Contains(err.Error(), "server failed") || strings.Contains(err.Error(), "private headers") {
		t.Fatalf("unexpected error: %v", err)
	}
	if exists(binary+".login") || strings.Contains(out.String(), "private headers") {
		t.Fatal("password login ran or anisette headers were printed")
	}
}

func fakeIOSXTool(t *testing.T, script string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Mac host setup")
	}
	root := t.TempDir()
	binary := iosBinary(root)
	if err := os.MkdirAll(filepath.Dir(binary), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binary, []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestIOSLoginShowsOnlyNextAction(t *testing.T) {
	root := fakeIOSXTool(t, `case "$1 $2" in
"--version ") echo 'xtool `+xtoolVersion+`';;
"ds anisette") echo 'private headers';;
"auth login") exit 0;;
*) exit 1;;
esac
`)
	for _, tc := range []struct {
		rules []IOSDeployment
		want  string
	}{
		{nil, "Select 2. Add a deployment."},
		{[]IOSDeployment{testIOSRule}, "Deployments resume when the controller is idle."},
	} {
		m, out := keyMenu(t, &Controller{Root: root}, "y")
		if err := m.setupIOS(tc.rules); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), tc.want) || strings.Contains(out.String(), "Developer Mode") || strings.Contains(out.String(), "private headers") {
			t.Fatalf("unexpected login output: %s", out.String())
		}
	}
}

func TestIOSDiscoveryRetriesAndShowsUSB(t *testing.T) {
	root := fakeIOSXTool(t, `case "$1 $2 $3" in
"devices --network --no-wait")
	if [ -f "$0.scanned" ]; then echo 'iPad [network]: `+testIOSRule.UDID+`'; else touch "$0.scanned"; fi;;
"devices --usb --no-wait") echo 'iPad [usb]: `+testIOSRule.UDID+`';;
*) exit 1;;
esac
`)
	m, out := keyMenu(t, &Controller{Root: root}, "y")
	got, err := m.findIOSDevices(iosBinary(root), 0)
	if err != nil || len(got) != 1 || got[0].udid != testIOSRule.UDID {
		t.Fatalf("devices = %v, err = %v", got, err)
	}
	for _, frag := range []string{"No device on Wi-Fi", "iPad [usb]", "still shows in Finder", "Search again?"} {
		if !strings.Contains(out.String(), frag) {
			t.Fatalf("missing %q: %s", frag, out.String())
		}
	}
}

func TestIOSDiscoveryWaitsForNetwork(t *testing.T) {
	root := fakeIOSXTool(t, `if [ -f "$0.scanned" ]; then echo 'iPad [network]: `+testIOSRule.UDID+`'; else touch "$0.scanned"; fi
`)
	got, err := waitIOSDevices(iosBinary(root), 2*time.Second)
	if err != nil || len(got) != 1 || got[0].udid != testIOSRule.UDID {
		t.Fatalf("devices = %v, err = %v", got, err)
	}
}

func TestIOSDiscoveryReportsUnexpectedOutput(t *testing.T) {
	root := fakeIOSXTool(t, "echo 'unexpected device format'\n")
	_, err := listIOSDevices(iosBinary(root), "--network")
	if err == nil || !strings.Contains(err.Error(), "unexpected device format") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestIOSAddDeploymentShowsOnlyNextAction(t *testing.T) {
	root := fakeIOSXTool(t, `case "$1 $2" in
"--version ") echo 'xtool `+xtoolVersion+`';;
"auth status") echo 'Logged in.';;
"devices --network") echo 'iPad [network]: `+testIOSRule.UDID+`';;
*) exit 1;;
esac
`)
	m, out := keyMenu(t, &Controller{Root: root}, "1111y")
	m.in = bufio.NewReader(strings.NewReader("\n"))
	routes := iosRunRoutes(array{iosRunAnswer(20, 1, "push", "main", repo, "success")}, array{}, true)
	routes["GET /repos/octo/app/actions/runs/20/artifacts?per_page=100&page=1"] = route(answer{200, object{"artifacts": array{
		object{"id": 4, "name": iosArtifactName, "size_in_bytes": 1024},
		object{"id": 5, "name": "old", "size_in_bytes": 1000, "expired": true},
		object{"id": 6, "name": "android-package", "size_in_bytes": 1024},
	}}, nil})
	routes["GET /repos/octo/app/actions/artifacts/4/zip"] = route(answer{200, zipIPA(t, iosIPAName), nil})
	routes["GET /repos/octo/app/actions/artifacts/6/zip"] = route(answer{200, testZip(t, []string{"app.apk"}, []byte("apk")), nil})
	routes["GET /repos/octo/app/actions/workflows?per_page=100&page=1"] = route(answer{200, object{"workflows": array{
		object{"name": "Device build", "path": ".github/workflows/ios.yml"},
		object{"path": ".github/workflows/other.yml"},
		object{"path": "invalid.yml"},
	}}, nil})
	routes["GET /installation/repositories?per_page=100&page=1"] = route(answer{200, object{"repositories": array{
		object{"full_name": "octo/zzz", "private": true},
		object{"full_name": "octo/app", "private": true},
		object{"full_name": "octo/public", "private": false},
		object{"full_name": "octo/archived", "private": true, "archived": true},
	}}, nil})
	g, _ := newTestGitHub(t, routes, nil, nil)
	if err := m.addIOSDeployment(g, nil); err != nil {
		t.Fatal(err)
	}
	rules, err := readIOSRules(root)
	if err != nil || len(rules) != 1 || rules[0] != testIOSRule {
		t.Fatalf("rules = %v, err = %v", rules, err)
	}
	if !strings.Contains(out.String(), "Deployment enabled") || !strings.Contains(out.String(), "1. octo/app") || !strings.Contains(out.String(), "1. Device build (ios.yml)") ||
		strings.Contains(out.String(), "actions/upload-artifact") || strings.Contains(out.String(), "octo/public") || strings.Contains(out.String(), "octo/archived") || strings.Contains(out.String(), "invalid.yml") || !strings.Contains(out.String(), "1. home-ci-ios") || strings.Contains(out.String(), "2. old") || strings.Contains(out.String(), "1. android-package") || !strings.Contains(out.String(), `Checking "android-package"... not available:`) {
		t.Fatalf("unexpected output: %s", out.String())
	}
}

func TestIOSChooseNewWorkflow(t *testing.T) {
	routes := iosRunRoutes(array{}, array{}, true)
	routes["GET /repos/octo/app/actions/workflows?per_page=100&page=1"] = route(answer{200, object{"workflows": array{}}, nil})
	g, _ := newTestGitHub(t, routes, nil, nil)
	m, _ := keyMenu(t, &Controller{Root: t.TempDir()}, "1")
	m.in = bufio.NewReader(strings.NewReader("new.yml\n"))
	got, err := m.chooseIOSWorkflow(g, testIOSRule.Repo)
	if err != nil || got != "new.yml" {
		t.Fatalf("workflow = %q, err = %v", got, err)
	}
}

func TestIOSArtifactBeforeFirstBuild(t *testing.T) {
	routes := iosRunRoutes(array{}, array{}, true)
	g, _ := newTestGitHub(t, routes, nil, nil)
	m, out := keyMenu(t, &Controller{Root: t.TempDir()}, "")
	m.in = bufio.NewReader(strings.NewReader("\n"))
	got, err := m.chooseIOSArtifact(g, testIOSRule)
	if err != nil || got != iosArtifactName || !strings.Contains(out.String(), "No successful run") {
		t.Fatalf("artifact = %q, err = %v, output = %s", got, err, out.String())
	}
}

func TestIOSSelectCustomArtifact(t *testing.T) {
	routes := iosRunRoutes(array{iosRunAnswer(20, 1, "push", "main", repo, "success")}, array{}, true)
	routes["GET /repos/octo/app/actions/runs/20/artifacts?per_page=100&page=1"] = route(answer{200, object{"artifacts": array{
		object{"id": 4, "name": iosArtifactName, "size_in_bytes": 1024},
		object{"id": 5, "name": "custom-package", "size_in_bytes": 1024},
	}}, nil})
	routes["GET /repos/octo/app/actions/artifacts/4/zip"] = route(answer{200, zipIPA(t, iosIPAName), nil})
	routes["GET /repos/octo/app/actions/artifacts/5/zip"] = route(answer{200, zipIPA(t, iosIPAName), nil})
	g, _ := newTestGitHub(t, routes, nil, nil)
	m, out := keyMenu(t, &Controller{Root: t.TempDir()}, "1")
	got, err := m.chooseIOSArtifact(g, testIOSRule)
	if err != nil || got != "custom-package" {
		t.Fatalf("artifact = %q, err = %v, output = %s", got, err, out.String())
	}
}

func TestIOSArtifactNameCannotBypassCheck(t *testing.T) {
	routes := iosRunRoutes(array{iosRunAnswer(20, 1, "push", "main", repo, "success")}, array{}, true)
	routes["GET /repos/octo/app/actions/runs/20/artifacts?per_page=100&page=1"] = route(answer{200, object{"artifacts": array{
		object{"id": 4, "name": iosArtifactName, "size_in_bytes": 1024},
		object{"id": 5, "name": "arbitrary", "size_in_bytes": 1024},
	}}, nil})
	// The conventional name is not proof that the contents are an IPA.
	routes["GET /repos/octo/app/actions/artifacts/4/zip"] = route(answer{200, testZip(t, []string{iosIPAName}, []byte("not an IPA")), nil})
	routes["GET /repos/octo/app/actions/artifacts/5/zip"] = route(answer{200, zipIPA(t, iosIPAName), nil})
	g, _ := newTestGitHub(t, routes, nil, nil)
	root := t.TempDir()
	m, out := keyMenu(t, &Controller{Root: root}, "2")
	m.in = bufio.NewReader(strings.NewReader("\nfuture-ios\n"))
	got, err := m.chooseIOSArtifact(g, testIOSRule)
	if err != nil || got != "future-ios" || !strings.Contains(out.String(), "This artifact did not pass the check") ||
		!strings.Contains(out.String(), "1. arbitrary") || strings.Contains(out.String(), "2. "+iosArtifactName) {
		t.Fatalf("artifact = %q, err = %v, output = %s", got, err, out.String())
	}
	files, err := os.ReadDir(root)
	if err != nil || len(files) != 0 {
		t.Fatalf("check files left behind: %v %v", files, err)
	}
}
