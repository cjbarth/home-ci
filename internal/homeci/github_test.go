package homeci

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
)

var (
	keyOnce sync.Once
	testKey []byte
)

func privateKeyPEM(t *testing.T) []byte {
	keyOnce.Do(func() {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		testKey = pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	})
	return testKey
}

// answer is a fake GitHub's answer: a status, a JSON value or raw bytes, and
// headers.
type answer struct {
	status  int
	value   any
	headers map[string]string
}

type call struct {
	method, path string
	body         map[string]any
	headers      map[string]string
}

type fakeAPI struct {
	mu     sync.Mutex
	routes map[string]func(headers map[string]string) answer
	calls  []call
}

func route(a answer) func(map[string]string) answer {
	return func(map[string]string) answer { return a }
}

func (f *fakeAPI) send(method, url string, headers map[string]string, body []byte) (int, map[string]string, []byte, error) {
	path := strings.TrimPrefix(url, githubAPI)
	var parsed map[string]any
	if body != nil {
		json.Unmarshal(body, &parsed)
	}
	f.mu.Lock()
	f.calls = append(f.calls, call{method, path, parsed, headers})
	respond := f.routes[method+" "+path]
	f.mu.Unlock()
	if respond == nil {
		return 404, map[string]string{}, []byte(`{"message":"Not Found"}`), nil
	}
	a := respond(headers)
	var content []byte
	switch value := a.value.(type) {
	case []byte:
		content = value
	case nil:
	default:
		content, _ = json.Marshal(value)
	}
	if a.headers == nil {
		a.headers = map[string]string{}
	}
	return a.status, a.headers, content, nil
}

func (f *fakeAPI) called(method, path string) bool {
	for _, c := range f.calls {
		if c.method == method && c.path == path {
			return true
		}
	}
	return false
}

type object = map[string]any
type array = []any

func tokenAnswer(token string) func(map[string]string) answer {
	return route(answer{201, object{"token": token, "expires_at": "2099-01-01T00:00:00Z"}, nil})
}

func baseRoutes(extra map[string]func(map[string]string) answer) map[string]func(map[string]string) answer {
	routes := map[string]func(map[string]string) answer{
		"GET /app/installations?per_page=100&page=1": route(answer{200, array{
			object{"id": 7, "account": object{"login": "Octo"}}, object{"id": 8, "account": object{"login": "team"}}}, nil}),
		"POST /app/installations/7/access_tokens": tokenAnswer("t7"),
		"POST /app/installations/8/access_tokens": tokenAnswer("t8"),
	}
	for key, value := range extra {
		routes[key] = value
	}
	return routes
}

func runsPath(repo, status string) string {
	return "/repos/" + repo + "/actions/runs?status=" + status + "&per_page=100&page=1"
}

func jobsPath(repo string, run int, which string) string {
	return "/repos/" + repo + "/actions/runs/" + itoa(run) + "/jobs?filter=" + which + "&per_page=100&page=1"
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func workflowRunObject(id int, repo, head string) object {
	if head == "" {
		head = repo
	}
	return object{"id": id, "created_at": "2026-12-20T10:00:00Z", "repository": object{"full_name": repo},
		"head_repository": object{"full_name": head}}
}

func newTestGitHub(t *testing.T, routes map[string]func(map[string]string) answer, owners, public []string) (*GitHub, *fakeAPI) {
	api := &fakeAPI{routes: routes}
	if owners == nil {
		owners = []string{"octo"}
	}
	g, err := NewGitHub("123", privateKeyPEM(t), owners, public, api.send)
	if err != nil {
		t.Fatal(err)
	}
	return g, api
}

func TestATokenCoversAnInstallationAndIsCached(t *testing.T) {
	g, api := newTestGitHub(t, baseRoutes(nil), []string{"octo", "Team"}, nil)
	for _, pair := range [][2]string{{"OCTO", "t7"}, {"octo", "t7"}, {"team", "t8"}} {
		if token, err := g.Token(pair[0]); err != nil || token != pair[1] {
			t.Fatalf("token of %s: %s, %v", pair[0], token, err)
		}
	}
	var posts []call
	for _, c := range api.calls {
		if c.method == "POST" {
			posts = append(posts, c)
		}
	}
	if len(posts) != 2 || posts[0].path != "/app/installations/7/access_tokens" ||
		posts[1].path != "/app/installations/8/access_tokens" {
		t.Fatalf("posts %v", posts)
	}
	want := object{"permissions": object{"administration": "write", "actions": "read"}}
	if !reflect.DeepEqual(posts[0].body, want) {
		t.Fatalf("body %v", posts[0].body)
	}
	if _, err := g.Token("stranger"); err == nil {
		t.Fatal("a token for an account with no installation")
	}
}

func TestRepositoriesArePrivateOrNamedAndNotArchived(t *testing.T) {
	logged := captureLog(t)
	g, _ := newTestGitHub(t, baseRoutes(map[string]func(map[string]string) answer{
		"GET /installation/repositories?per_page=100&page=1": route(answer{200, object{"repositories": array{
			object{"full_name": "octo/app", "private": true},
			object{"full_name": "octo/site", "private": false},
			object{"full_name": "octo/Tool", "private": false},
			object{"full_name": "octo/old", "private": true, "archived": true}}}, nil}),
	}), []string{"octo", "gone"}, []string{"octo/tool"})
	if got := g.Repositories(); !reflect.DeepEqual(got, []string{"octo/app", "octo/Tool"}) {
		t.Fatalf("repositories %v", got)
	}
	if !strings.Contains(logged.String(), "Warning: The jobs of gone are not read") {
		t.Fatalf("logged %q", logged)
	}
}

func TestQueuedJobsOfEveryRepositoryOldestFirst(t *testing.T) {
	listing := func(headers map[string]string) answer {
		repo := "octo/app"
		if headers["Authorization"] == "Bearer t8" {
			repo = "team/web"
		}
		return answer{200, object{"repositories": array{object{"full_name": repo, "private": true}}}, nil}
	}
	g, _ := newTestGitHub(t, baseRoutes(map[string]func(map[string]string) answer{
		"GET /installation/repositories?per_page=100&page=1": listing,
		"GET " + runsPath("octo/app", "queued"):              route(answer{200, object{"workflow_runs": array{workflowRunObject(1, "octo/app", "")}}, nil}),
		"GET " + runsPath("octo/app", "in_progress"):         route(answer{200, object{"workflow_runs": array{workflowRunObject(2, "octo/app", "")}}, nil}),
		"GET " + runsPath("octo/app", "pending"):             route(answer{200, object{"workflow_runs": array{}}, nil}),
		"GET " + runsPath("team/web", "queued"):              route(answer{200, object{"workflow_runs": array{workflowRunObject(3, "team/web", "someone/web")}}, nil}),
		"GET " + runsPath("team/web", "in_progress"):         route(answer{200, object{"workflow_runs": array{}}, nil}),
		"GET " + runsPath("team/web", "pending"):             route(answer{200, object{"workflow_runs": array{}}, nil}),
		"GET " + jobsPath("octo/app", 1, "latest"): route(answer{200, object{"jobs": array{
			object{"status": "queued", "labels": array{"ubuntu-latest"}, "created_at": "2026-12-20T10:00:01Z"},
			object{"status": "queued", "labels": array{"home-ci-macos-arm64"}, "created_at": "2026-12-20T10:00:03Z"}}}, nil}),
		// A run in progress holds a running job and queued ones.
		"GET " + jobsPath("octo/app", 2, "latest"): route(answer{200, object{"jobs": array{
			object{"status": "in_progress", "labels": array{"home-ci-ubuntu-x64"}, "created_at": "2026-12-20T09:00:00Z"},
			object{"status": "queued", "labels": array{"ci"}, "created_at": "2026-12-20T10:00:04Z"}}}, nil}),
		"GET " + jobsPath("team/web", 3, "latest"): route(answer{200, object{"jobs": array{
			object{"status": "queued", "labels": array{"ci"}, "created_at": "2026-12-20T10:00:02Z"}}}, nil}),
	}), []string{"octo", "team"}, nil)
	jobs := g.QueuedJobs(map[string]bool{"home-ci-macos-arm64": true, "home-ci-ubuntu-x64": true, "ci": true})
	want := []Job{{"team/web", "ci", "2026-12-20T10:00:02Z", true},
		{"octo/app", "home-ci-macos-arm64", "2026-12-20T10:00:03Z", false},
		{"octo/app", "ci", "2026-12-20T10:00:04Z", false}}
	if !reflect.DeepEqual(jobs, want) {
		t.Fatalf("jobs %v", jobs)
	}
}

func TestPendingRunWithQueuedJobsCanGetARunner(t *testing.T) {
	g, _ := newTestGitHub(t, baseRoutes(map[string]func(map[string]string) answer{
		"GET " + runsPath("octo/app", "queued"):      route(answer{200, object{"workflow_runs": array{}}, nil}),
		"GET " + runsPath("octo/app", "in_progress"): route(answer{200, object{"workflow_runs": array{}}, nil}),
		"GET " + runsPath("octo/app", "pending"):     route(answer{200, object{"workflow_runs": array{workflowRunObject(1, "octo/app", ""), workflowRunObject(2, "octo/app", "someone/app")}}, nil}),
		"GET " + jobsPath("octo/app", 1, "latest"): route(answer{200, object{"jobs": array{
			object{"status": "queued", "labels": array{"home-ci-ubuntu-x64"}, "created_at": "2026-12-20T10:00:01Z"},
			object{"status": "queued", "labels": array{"home-ci-macos-arm64"}, "created_at": "2026-12-20T10:00:02Z"},
			object{"status": "waiting", "labels": array{"home-ci-ubuntu-x64"}},
			object{"status": "pending", "labels": array{"home-ci-ubuntu-x64"}},
			object{"status": "completed", "labels": array{"home-ci-ubuntu-x64"}}}}, nil}),
		"GET " + jobsPath("octo/app", 2, "latest"): route(answer{200, object{"jobs": array{
			object{"status": "queued", "labels": array{"home-ci-ubuntu-x64"}, "created_at": "2026-12-20T10:00:03Z"}}}, nil}),
	}), nil, nil)
	jobs, err := g.QueuedIn("octo/app", map[string]bool{"home-ci-ubuntu-x64": true, "home-ci-macos-arm64": true})
	must(t, err)
	want := []Job{{"octo/app", "home-ci-ubuntu-x64", "2026-12-20T10:00:01Z", false},
		{"octo/app", "home-ci-macos-arm64", "2026-12-20T10:00:02Z", false},
		{"octo/app", "home-ci-ubuntu-x64", "2026-12-20T10:00:03Z", true}}
	if !reflect.DeepEqual(jobs, want) {
		t.Fatalf("jobs %v", jobs)
	}
}

func TestAFailingRepositoryDoesNotHideTheOthers(t *testing.T) {
	logged := captureLog(t)
	g, _ := newTestGitHub(t, baseRoutes(map[string]func(map[string]string) answer{
		"GET /installation/repositories?per_page=100&page=1": route(answer{200, object{"repositories": array{
			object{"full_name": "octo/gone", "private": true}, object{"full_name": "octo/app", "private": true}}}, nil}),
		"GET " + runsPath("octo/app", "queued"):      route(answer{200, object{"workflow_runs": array{workflowRunObject(1, "octo/app", "")}}, nil}),
		"GET " + runsPath("octo/app", "in_progress"): route(answer{200, object{"workflow_runs": array{}}, nil}),
		"GET " + runsPath("octo/app", "pending"):     route(answer{200, object{"workflow_runs": array{}}, nil}),
		"GET " + jobsPath("octo/app", 1, "latest"): route(answer{200, object{"jobs": array{
			object{"status": "queued", "labels": array{"ci"}, "created_at": "2026-12-20T10:00:00Z"}}}, nil}),
	}), nil, nil)
	jobs := g.QueuedJobs(map[string]bool{"ci": true})
	if len(jobs) != 1 || jobs[0].Repo != "octo/app" || !strings.Contains(logged.String(), "Warning: ") {
		t.Fatalf("jobs %v, logged %q", jobs, logged)
	}
}

func TestAnUnchangedAnswerComesFromTheCache(t *testing.T) {
	path := runsPath("octo/app", "queued")
	g, api := newTestGitHub(t, baseRoutes(map[string]func(map[string]string) answer{
		"GET " + path: func(headers map[string]string) answer {
			if headers["If-None-Match"] == `W/"1"` {
				return answer{304, []byte{}, nil}
			}
			return answer{200, object{"workflow_runs": array{}}, map[string]string{"etag": `W/"1"`}}
		},
		"GET " + runsPath("octo/app", "in_progress"): route(answer{200, object{"workflow_runs": array{}}, nil}),
		"GET " + runsPath("octo/app", "pending"):     route(answer{200, object{"workflow_runs": array{}}, nil}),
	}), nil, nil)
	for range 2 {
		if jobs, err := g.QueuedIn("octo/app", map[string]bool{"ci": true}); err != nil || len(jobs) != 0 {
			t.Fatalf("jobs %v, %v", jobs, err)
		}
	}
	var sent []string
	for _, c := range api.calls {
		if c.path == path {
			sent = append(sent, c.headers["If-None-Match"])
		}
	}
	if !reflect.DeepEqual(sent, []string{"", `W/"1"`}) {
		t.Fatalf("sent %q", sent)
	}
}

func TestJobLogIsThatOfTheRunnersJob(t *testing.T) {
	actions := "/repos/octo/app/actions"
	g, api := newTestGitHub(t, baseRoutes(map[string]func(map[string]string) answer{
		"GET " + actions + "/runs?per_page=100&page=1": route(answer{200, object{"workflow_runs": array{
			object{"id": 3, "updated_at": "2026-12-20T15:30:00Z"}, object{"id": 2, "updated_at": "2026-12-20T14:00:00Z"},
			object{"id": 1, "updated_at": "2026-12-20T15:20:00Z"}}}, nil}),
		"GET " + jobsPath("octo/app", 3, "all"): route(answer{200, object{"jobs": array{
			object{"id": 31, "runner_name": nil}, object{"id": 32, "runner_name": "hc-b"}}}, nil}),
		"GET " + jobsPath("octo/app", 1, "all"): route(answer{200, object{"jobs": array{object{"id": 11, "runner_name": "hc-a"}}}, nil}),
		"GET " + actions + "/jobs/11/logs":      route(answer{200, []byte("\ufefflog \u2713\n"), nil}),
	}), nil, nil)
	since := githubTime("2026-12-20T15:00:00Z")
	if text, found, err := g.JobLog("octo/app", "hc-a", since); err != nil || !found || text != "\ufefflog \u2713\n" {
		t.Fatalf("log %q, %v, %v", text, found, err)
	}
	// Run 2 last changed before the job, so its jobs are not read.
	if api.called("GET", jobsPath("octo/app", 2, "all")) {
		t.Fatal("read the jobs of an older run")
	}
	if _, found, err := g.JobLog("octo/app", "hc-c", since); found || err != nil {
		t.Fatalf("found a log of no job: %v", err)
	}
	var apiErr *APIError
	if _, _, err := g.JobLog("octo/app", "hc-b", since); !errors.As(err, &apiErr) {
		t.Fatalf("error %v", err)
	}
}

func TestRetireIdle(t *testing.T) {
	path := "/repos/octo/app/actions/runners/5"
	cases := []struct {
		extra map[string]func(map[string]string) answer
		want  bool
	}{
		{nil, true},
		{map[string]func(map[string]string) answer{"GET " + path: route(answer{200, object{"busy": true}, nil})}, false},
		{map[string]func(map[string]string) answer{"GET " + path: route(answer{200, object{"busy": false}, nil}),
			"DELETE " + path: route(answer{204, nil, nil})}, true},
		{map[string]func(map[string]string) answer{"GET " + path: route(answer{200, object{"busy": false}, nil}),
			"DELETE " + path: route(answer{422, object{"message": "busy"}, nil})}, false},
	}
	captureLog(t)
	for i, test := range cases {
		g, _ := newTestGitHub(t, baseRoutes(test.extra), nil, nil)
		if retired, err := g.RetireIdle("octo/app", 5); err != nil || retired != test.want {
			t.Fatalf("case %d: %v, %v", i, retired, err)
		}
	}
}

func TestJITConfigRejectsMultiline(t *testing.T) {
	path := "POST /repos/octo/app/actions/runners/generate-jitconfig"
	g, _ := newTestGitHub(t, baseRoutes(map[string]func(map[string]string) answer{
		path: route(answer{201, object{"runner": object{"id": 9}, "encoded_jit_config": "a\nb"}, nil})}), nil, nil)
	if _, _, err := g.JITConfig("octo/app", "hc-x", "linux-x64"); err == nil {
		t.Fatal("accepted a JIT configuration of two lines")
	}
	g, api := newTestGitHub(t, baseRoutes(map[string]func(map[string]string) answer{
		path: route(answer{201, object{"runner": object{"id": 9}, "encoded_jit_config": "abc"}, nil})}), nil, nil)
	if id, jit, err := g.JITConfig("octo/app", "hc-x", "linux-x64"); err != nil || id != 9 || jit != "abc" {
		t.Fatalf("%v, %v, %v", id, jit, err)
	}
	last := api.calls[len(api.calls)-1]
	if !reflect.DeepEqual(last.body["labels"], array{"linux-x64"}) {
		t.Fatalf("labels %v", last.body["labels"])
	}
}

func TestLatestRunnerNeedsADigest(t *testing.T) {
	sha := strings.Repeat("a", 64)
	link := "https://github.com/actions/runner/releases/download/v2.330.0/actions-runner-win-x64-2.330.0.zip"
	asset := object{"name": "actions-runner-win-x64-2.330.0.zip", "digest": "sha256:" + sha, "browser_download_url": link}
	release := object{"tag_name": "v2.330.0", "assets": array{asset}}
	g, _ := newTestGitHub(t, baseRoutes(map[string]func(map[string]string) answer{
		"GET /repos/actions/runner/releases/latest": func(map[string]string) answer { return answer{200, release, nil} },
	}), nil, nil)
	if runner, err := g.LatestRunner("octo/app", "windows", "x64"); err != nil || runner != (Runner{"2.330.0", link, sha}) {
		t.Fatalf("runner %v, %v", runner, err)
	}
	if _, err := g.LatestRunner("octo/app", "linux", "x64"); err == nil {
		t.Fatal("a runner with no asset")
	}
	asset["digest"] = nil
	if _, err := g.LatestRunner("octo/app", "windows", "x64"); err == nil {
		t.Fatal("a runner with no digest")
	}
}

func TestErrorsDoNotCarryBodies(t *testing.T) {
	g, _ := newTestGitHub(t, map[string]func(map[string]string) answer{
		"GET /app/installations?per_page=100&page=1": route(answer{500, object{"secret": "x"}, nil})}, nil, nil)
	_, err := g.Token("octo")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || strings.Contains(err.Error(), "secret") {
		t.Fatalf("error %v", err)
	}
}

func TestAWrongKeySaysSo(t *testing.T) {
	g, _ := newTestGitHub(t, map[string]func(map[string]string) answer{
		"GET /app/installations?per_page=100&page=1": route(answer{401, object{"secret": "x"}, nil})}, nil, nil)
	_, err := g.Token("octo")
	if err == nil || !strings.Contains(err.Error(), "App ID 123") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("error %v", err)
	}
}

func TestAMissingInstallationSaysWhereToInstall(t *testing.T) {
	app := route(answer{200, object{"slug": "home-ci", "html_url": "https://github.com/apps/home-ci",
		"owner": object{"login": "Octo"}}, nil})
	g, _ := newTestGitHub(t, baseRoutes(map[string]func(map[string]string) answer{"GET /app": app}),
		[]string{"octo", "other"}, nil)
	_, err := g.Token("octo-less")
	var notInstalled *NotInstalledError
	if !errors.As(err, &notInstalled) || !strings.Contains(err.Error(), "https://github.com/apps/home-ci/installations/new") ||
		!strings.Contains(err.Error(), "make it public") {
		t.Fatalf("error %v", err)
	}
	g, _ = newTestGitHub(t, baseRoutes(map[string]func(map[string]string) answer{"GET /app": app,
		"GET /app/installations?per_page=100&page=1": route(answer{200, array{}, nil})}), nil, nil)
	_, err = g.Token("octo")
	if !errors.As(err, &notInstalled) || strings.Contains(err.Error(), "public") {
		t.Fatalf("error %v", err)
	}
}

func TestReachNamesThePublicRepositoriesLeftOut(t *testing.T) {
	g, _ := newTestGitHub(t, baseRoutes(map[string]func(map[string]string) answer{
		"GET /installation/repositories?per_page=100&page=1": route(answer{200, object{"repositories": array{
			object{"full_name": "octo/app", "private": true}, object{"full_name": "octo/site", "private": false},
			object{"full_name": "octo/docs", "private": false},
			object{"full_name": "octo/old", "private": true, "archived": true}}}, nil}),
	}), nil, []string{"octo/docs"})
	served, public, err := g.Reach("octo")
	if err != nil || !reflect.DeepEqual(served, []string{"octo/app", "octo/docs"}) || !reflect.DeepEqual(public, []string{"octo/site"}) {
		t.Fatalf("served %v, public %v, %v", served, public, err)
	}
}

func TestAnOwnerIsRequired(t *testing.T) {
	if _, err := NewGitHub("123", privateKeyPEM(t), nil, nil, nil); err == nil {
		t.Fatal("a client for no account")
	}
}

func TestTheTokenIsSignedWithTheAppsKey(t *testing.T) {
	g, _ := newTestGitHub(t, baseRoutes(nil), nil, nil)
	jwt, err := g.jwt()
	must(t, err)
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("JWT %s", jwt)
	}
	block, _ := pem.Decode(privateKeyPEM(t))
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	must(t, err)
	if err := verifyJWT(&key.PublicKey, parts); err != nil {
		t.Fatal(err)
	}
}

func TestARedirectDoesNotCarryTheToken(t *testing.T) {
	received := map[string]http.Header{}
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		received[r.URL.Path] = r.Header.Clone()
		mu.Unlock()
		if r.URL.Path == "/logs" {
			http.Redirect(w, r, "/storage", http.StatusFound)
			return
		}
		w.Write([]byte("log"))
	}))
	defer server.Close()
	status, _, body, err := sendHTTP("GET", server.URL+"/logs", map[string]string{"Authorization": "Bearer t", "Accept": "a"}, nil)
	if err != nil || status != 200 || string(body) != "log" {
		t.Fatalf("%d %q %v", status, body, err)
	}
	if received["/logs"].Get("Authorization") != "Bearer t" || received["/storage"].Get("Accept") != "a" ||
		received["/storage"].Get("Authorization") != "" {
		t.Fatalf("headers %v", received)
	}
}

func verifyJWT(key *rsa.PublicKey, parts []string) error {
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature); err != nil {
		return err
	}
	claims, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return err
	}
	var parsed struct {
		Issuer  string `json:"iss"`
		Issued  int64  `json:"iat"`
		Expires int64  `json:"exp"`
	}
	if err := json.Unmarshal(claims, &parsed); err != nil {
		return err
	}
	if parsed.Issuer != "123" || parsed.Expires-parsed.Issued != 600 {
		return errors.New("unexpected claims " + string(claims))
	}
	return nil
}
