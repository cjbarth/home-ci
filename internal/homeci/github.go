package homeci

// GitHub App authentication and the runner API calls the controller makes.

import (
	"bytes"
	"container/list"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	githubAPI = "https://api.github.com"
	// cacheEntries is how many answers are remembered, for conditional requests.
	cacheEntries = 500
	// parallelReads is how many repositories a poll reads at the same time, so
	// that many of them do not make a poll slow.
	parallelReads = 8
)

// HTTPFunc sends a request: method, URL, headers and body; it returns the
// status, the headers with lower-case names, and the body.
type HTTPFunc func(method, url string, headers map[string]string, body []byte) (int, map[string]string, []byte, error)

// sendHTTP is the HTTPFunc that talks to GitHub.
func sendHTTP(method, url string, headers map[string]string, body []byte) (int, map[string]string, []byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequest(method, url, reader)
	if err != nil {
		return 0, nil, nil, err
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	timeout := 60 * time.Second
	// A build artifact can be much larger than a JSON API answer or a log.
	artifact := strings.Contains(url, "/actions/artifacts/") && strings.HasSuffix(url, "/zip")
	if artifact {
		timeout = 5 * time.Minute
	}
	client := &http.Client{Transport: httpClient.Transport, Timeout: timeout,
		// A job log is a redirect to a storage host, which must not get the token.
		CheckRedirect: func(next *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("too many redirects")
			}
			next.Header.Del("Authorization")
			return nil
		}}
	response, err := client.Do(request)
	if err != nil {
		return 0, nil, nil, err
	}
	defer response.Body.Close()
	var readerBody io.Reader = response.Body
	if artifact {
		readerBody = io.LimitReader(readerBody, iosMaxArchive+1)
	}
	content, err := io.ReadAll(readerBody)
	if artifact && len(content) > iosMaxArchive {
		return 0, nil, nil, errors.New("artifact archive exceeds 512 MiB")
	}
	if err != nil {
		return 0, nil, nil, err
	}
	lower := map[string]string{}
	for name := range response.Header {
		lower[strings.ToLower(name)] = response.Header.Get(name)
	}
	return response.StatusCode, lower, content, nil
}

func repoOwner(repo string) string { return strings.ToLower(strings.SplitN(repo, "/", 2)[0]) }

func b64url(data []byte) string { return base64.RawURLEncoding.EncodeToString(data) }

func githubTime(value string) float64 {
	t, err := time.Parse("2006-01-02T15:04:05Z", value)
	if err != nil {
		return 0
	}
	return float64(t.Unix())
}

// APIError is a GitHub answer with a status that the call does not accept. It
// carries no body, which can echo credentials; the status is enough to
// diagnose.
type APIError struct {
	Method, Path string
	Status       int
}

func (e *APIError) Error() string {
	return fmt.Sprintf("GitHub API %s %s: HTTP %d", e.Method, e.Path, e.Status)
}

// NotInstalledError: the App has no installation on an account that the
// settings name.
type NotInstalledError struct{ Message, InstallURL string }

func (e *NotInstalledError) Error() string { return e.Message }

// Job is a queued job that asks for a label the caller knows.
type Job struct {
	Repo, Label, CreatedAt string
	// Fork: of a run whose code comes from another repository, a pull request
	// from a fork.
	Fork bool
}

type cached struct {
	key, etag string
	content   []byte
}

type token struct {
	value   string
	expires float64
}

// GitHub calls GitHub's API as the App and as its installations.
type GitHub struct {
	AppID  string
	key    *rsa.PrivateKey
	Owners []string
	public map[string]bool
	http   HTTPFunc
	now    func() float64

	mu      sync.Mutex
	tokens  map[string]token
	cache   map[string]*list.Element
	order   *list.List
	failing map[string]bool
	app     Record
}

// parsePrivateKey reads the App's key: GitHub gives PKCS #1, and PKCS #8 is
// accepted too.
func parsePrivateKey(data []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("the private key file is not a PEM file")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("the private key file holds no RSA private key")
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("the private key file holds no RSA private key")
	}
	return key, nil
}

// NewGitHub makes a client. owners are the accounts and organizations whose
// jobs the hosts run; public are the public repositories, OWNER/NAME, whose
// jobs they run too.
func NewGitHub(appID string, keyPEM []byte, owners, public []string, send HTTPFunc) (*GitHub, error) {
	if len(owners) == 0 {
		return nil, errors.New("name at least one account or organization")
	}
	key, err := parsePrivateKey(keyPEM)
	if err != nil {
		return nil, err
	}
	if send == nil {
		send = sendHTTP
	}
	g := &GitHub{AppID: appID, key: key, public: map[string]bool{}, http: send,
		now:    func() float64 { return float64(time.Now().Unix()) },
		tokens: map[string]token{}, cache: map[string]*list.Element{}, order: list.New(), failing: map[string]bool{}}
	for _, owner := range owners {
		g.Owners = append(g.Owners, strings.ToLower(owner))
	}
	for _, name := range public {
		g.public[strings.ToLower(name)] = true
	}
	return g, nil
}

func (g *GitHub) jwt() (string, error) {
	at := int64(g.now())
	header := b64url([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, _ := json.Marshal(map[string]any{"iat": at - 60, "exp": at + 540, "iss": g.AppID})
	unsigned := header + "." + b64url(claims)
	digest := sha256.Sum256([]byte(unsigned))
	signature, err := rsa.SignPKCS1v15(nil, g.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return unsigned + "." + b64url(signature), nil
}

func (g *GitHub) send(method, path, auth string, body any, ok []int, cacheKey string) ([]byte, error) {
	headers := map[string]string{"Accept": "application/vnd.github+json", "Authorization": "Bearer " + auth,
		"X-GitHub-Api-Version": "2022-11-28", "User-Agent": userAgent}
	// GitHub counts no rate limit for a 304 answer, so a poll of a quiet
	// repository is free.
	var hit *cached
	if cacheKey != "" {
		g.mu.Lock()
		if element, found := g.cache[cacheKey]; found {
			hit = element.Value.(*cached)
		}
		g.mu.Unlock()
	}
	if hit != nil {
		headers["If-None-Match"] = hit.etag
	}
	var data []byte
	if body != nil {
		data, _ = json.Marshal(body)
		headers["Content-Type"] = "application/json"
	}
	status, answer, content, err := g.http(method, githubAPI+path, headers, data)
	if err != nil {
		return nil, err
	}
	if status == 304 && hit != nil {
		return hit.content, nil
	}
	if len(ok) == 0 {
		ok = []int{200, 201, 204}
	}
	accepted := false
	for _, code := range ok {
		accepted = accepted || code == status
	}
	if !accepted {
		return nil, &APIError{method, path, status}
	}
	if etag := answer["etag"]; cacheKey != "" && etag != "" {
		g.mu.Lock()
		if element, found := g.cache[cacheKey]; found {
			g.order.Remove(element)
		}
		g.cache[cacheKey] = g.order.PushBack(&cached{cacheKey, etag, content})
		for g.order.Len() > cacheEntries {
			oldest := g.order.Front()
			g.order.Remove(oldest)
			delete(g.cache, oldest.Value.(*cached).key)
		}
		g.mu.Unlock()
	}
	return content, nil
}

func (g *GitHub) call(method, path, auth string, body any, ok []int, cacheKey string, into any) error {
	content, err := g.send(method, path, auth, body, ok, cacheKey)
	if err != nil {
		return err
	}
	if len(content) == 0 || into == nil {
		return nil
	}
	return json.Unmarshal(content, into)
}

// appCall is a call as the App itself, which only a wrong ID or key fails.
func (g *GitHub) appCall(method, path, jwt string, body any, into any) error {
	err := g.call(method, path, jwt, body, nil, "", into)
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		if apiErr.Status == 401 {
			return fmt.Errorf("GitHub did not accept the App's key: check that App ID %s and the private key file "+
				"belong to the same GitHub App", g.AppID)
		}
		if apiErr.Status == 404 && path == "/app" {
			return fmt.Errorf("GitHub has no App with ID %s", g.AppID)
		}
	}
	return err
}

// App is the App as GitHub describes it: slug, html_url, owner.
func (g *GitHub) App() (Record, error) {
	g.mu.Lock()
	app := g.app
	g.mu.Unlock()
	if app != nil {
		return app, nil
	}
	jwt, err := g.jwt()
	if err != nil {
		return nil, err
	}
	if err := g.appCall("GET", "/app", jwt, nil, &app); err != nil {
		return nil, err
	}
	g.mu.Lock()
	g.app = app
	g.mu.Unlock()
	return app, nil
}

// InstallURL is where an account's owner installs the App and picks its
// repositories.
func (g *GitHub) InstallURL() (string, error) {
	app, err := g.App()
	if err != nil {
		return "", err
	}
	return str(app, "html_url") + "/installations/new", nil
}

func appOwner(app Record) string {
	owner, _ := app["owner"].(map[string]any)
	return str(owner, "login")
}

func (g *GitHub) installation(owner, jwt string) (int64, error) {
	for page := 1; page <= 10; page++ {
		var items []struct {
			ID      int64 `json:"id"`
			Account struct {
				Login string `json:"login"`
			} `json:"account"`
		}
		if err := g.appCall("GET", fmt.Sprintf("/app/installations?per_page=100&page=%d", page), jwt, nil, &items); err != nil {
			return 0, err
		}
		for _, item := range items {
			if strings.ToLower(item.Account.Login) == owner {
				return item.ID, nil
			}
		}
		if len(items) < 100 {
			break
		}
	}
	app, err := g.App()
	if err != nil {
		return 0, err
	}
	install, _ := g.InstallURL()
	hint := "Install it: " + install
	if strings.ToLower(appOwner(app)) != owner {
		owns := appOwner(app)
		if owns == "" {
			owns = "its owner"
		}
		hint = fmt.Sprintf("The owner of %s installs it at %s. If the App is private, only %s can install it: "+
			"make it public in its settings (Advanced)", owner, install, owns)
	}
	slug := str(app, "slug")
	if slug == "" {
		slug = g.AppID
	}
	return 0, &NotInstalledError{fmt.Sprintf("The GitHub App %s is not installed on %s. %s", slug, owner, hint), install}
}

// Token is a token for the repositories that the App's installation on owner
// reaches.
func (g *GitHub) Token(owner string) (string, error) {
	owner = strings.ToLower(owner)
	g.mu.Lock()
	held := g.tokens[owner]
	g.mu.Unlock()
	if held.value != "" && g.now() < held.expires-300 {
		return held.value, nil
	}
	jwt, err := g.jwt()
	if err != nil {
		return "", err
	}
	id, err := g.installation(owner, jwt)
	if err != nil {
		return "", err
	}
	var grant struct {
		Token     string `json:"token"`
		ExpiresAt string `json:"expires_at"`
	}
	permissions := map[string]any{"permissions": map[string]string{"administration": "write", "actions": "read"}}
	if err := g.appCall("POST", fmt.Sprintf("/app/installations/%d/access_tokens", id), jwt, permissions, &grant); err != nil {
		return "", err
	}
	g.mu.Lock()
	g.tokens[owner] = token{grant.Token, githubTime(grant.ExpiresAt)}
	g.mu.Unlock()
	return grant.Token, nil
}

func (g *GitHub) api(owner, method, path string, body any, ok []int, cache bool, into any) error {
	auth, err := g.Token(owner)
	if err != nil {
		return err
	}
	key := ""
	if cache {
		key = owner + " " + path
	}
	return g.call(method, path, auth, body, ok, key, into)
}

// pages reads the items of a paged list, from at most 10 pages of 100.
func (g *GitHub) pages(owner, path, key string) ([]json.RawMessage, error) {
	var all []json.RawMessage
	for page := 1; page <= 10; page++ {
		var answer map[string]json.RawMessage
		if err := g.api(owner, "GET", fmt.Sprintf("%sper_page=100&page=%d", path, page), nil, nil, true, &answer); err != nil {
			return nil, err
		}
		var items []json.RawMessage
		if err := json.Unmarshal(answer[key], &items); err != nil {
			return nil, err
		}
		all = append(all, items...)
		if len(items) < 100 {
			break
		}
	}
	return all, nil
}

func (g *GitHub) unavailable(name string, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.failing[name] {
		logWarn("The jobs of %s are not read: %v", name, err)
		g.failing[name] = true
	}
}

func (g *GitHub) available(name string) {
	g.mu.Lock()
	delete(g.failing, name)
	g.mu.Unlock()
}

// Reach is the repositories of owner that the App reaches, OWNER/NAME: those
// whose jobs the hosts run, and the public ones that the settings do not name.
// Archived ones are in neither.
func (g *GitHub) Reach(owner string) (served, public []string, err error) {
	items, err := g.pages(owner, "/installation/repositories?", "repositories")
	if err != nil {
		return nil, nil, err
	}
	for _, raw := range items {
		var repo struct {
			FullName string `json:"full_name"`
			Private  bool   `json:"private"`
			Archived bool   `json:"archived"`
		}
		if err := json.Unmarshal(raw, &repo); err != nil {
			return nil, nil, err
		}
		switch {
		case repo.Archived:
		case repo.Private || g.public[strings.ToLower(repo.FullName)]:
			served = append(served, repo.FullName)
		default:
			public = append(public, repo.FullName)
		}
	}
	return served, public, nil
}

// Repositories are those whose jobs the hosts run, OWNER/NAME: those that the
// App's installations on the owners reach, except archived ones and public
// ones that the settings do not name.
func (g *GitHub) Repositories() []string {
	var names []string
	for _, owner := range g.Owners {
		served, _, err := g.Reach(owner)
		if err != nil {
			g.unavailable(owner, err)
			continue
		}
		g.available(owner)
		names = append(names, served...)
	}
	return names
}

// QueuedJobs are the queued jobs of every repository that ask for a known
// label, oldest first.
func (g *GitHub) QueuedJobs(known map[string]bool) []Job {
	repos := g.Repositories()
	results := make([][]Job, len(repos))
	slots := make(chan struct{}, parallelReads)
	var wait sync.WaitGroup
	for i, repo := range repos {
		wait.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wait.Done() }()
			jobs, err := g.QueuedIn(repo, known)
			var apiErr *APIError
			if errors.As(err, &apiErr) {
				g.unavailable(repo, err)
				return
			}
			if err != nil {
				g.unavailable(repo, err)
				return
			}
			g.available(repo)
			results[i] = jobs
		}()
	}
	wait.Wait()
	var found []Job
	for _, jobs := range results {
		found = append(found, jobs...)
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].CreatedAt < found[j].CreatedAt })
	return found
}

type workflowRun struct {
	ID             int64  `json:"id"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
	HeadRepository *struct {
		FullName string `json:"full_name"`
	} `json:"head_repository"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
}

type workflowJob struct {
	ID         int64    `json:"id"`
	Status     string   `json:"status"`
	Labels     []string `json:"labels"`
	CreatedAt  string   `json:"created_at"`
	RunnerName string   `json:"runner_name"`
}

func decodeAll[T any](items []json.RawMessage) ([]T, error) {
	result := make([]T, 0, len(items))
	for _, raw := range items {
		var item T
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, nil
}

// QueuedIn are the queued jobs of one repository that ask for a known label.
func (g *GitHub) QueuedIn(repo string, known map[string]bool) ([]Job, error) {
	owner := repoOwner(repo)
	runsPath := "/repos/" + repo + "/actions/runs"
	seen := map[int64]bool{}
	var jobs []Job
	// GitHub can leave a run pending after a cancelled concurrency group
	// member exits, even though its jobs are already queued.
	for _, status := range []string{"queued", "in_progress", "pending"} {
		raw, err := g.pages(owner, runsPath+"?status="+status+"&", "workflow_runs")
		if err != nil {
			return nil, err
		}
		runs, err := decodeAll[workflowRun](raw)
		if err != nil {
			return nil, err
		}
		for _, run := range runs {
			if seen[run.ID] {
				continue
			}
			seen[run.ID] = true
			head := ""
			if run.HeadRepository != nil {
				head = run.HeadRepository.FullName
			}
			fork := head != run.Repository.FullName
			raw, err := g.pages(owner, fmt.Sprintf("%s/%d/jobs?filter=latest&", runsPath, run.ID), "jobs")
			if err != nil {
				return nil, err
			}
			runJobs, err := decodeAll[workflowJob](raw)
			if err != nil {
				return nil, err
			}
			for _, job := range runJobs {
				// A run in progress can hold queued jobs.
				if job.Status != "queued" {
					continue
				}
				for _, label := range job.Labels {
					if known[label] {
						created := job.CreatedAt
						if created == "" {
							created = run.CreatedAt
						}
						jobs = append(jobs, Job{repo, label, created, fork})
						break
					}
				}
			}
		}
	}
	return jobs, nil
}

// JobLog is the log of the job that a one-job runner ran; found is false if
// it ran none. GitHub names a job's runner but not a runner's job. A run's
// update time moves when one of its jobs starts, so a run with an older one is
// not it.
func (g *GitHub) JobLog(repo, runner string, since float64) (string, bool, error) {
	owner := repoOwner(repo)
	actions := "/repos/" + repo + "/actions"
	raw, err := g.pages(owner, actions+"/runs?", "workflow_runs")
	if err != nil {
		return "", false, err
	}
	runs, err := decodeAll[workflowRun](raw)
	if err != nil {
		return "", false, err
	}
	for _, run := range runs {
		if githubTime(run.UpdatedAt) < since {
			continue
		}
		raw, err := g.pages(owner, fmt.Sprintf("%s/runs/%d/jobs?filter=all&", actions, run.ID), "jobs")
		if err != nil {
			return "", false, err
		}
		jobs, err := decodeAll[workflowJob](raw)
		if err != nil {
			return "", false, err
		}
		for _, job := range jobs {
			if job.RunnerName == runner {
				auth, err := g.Token(owner)
				if err != nil {
					return "", false, err
				}
				content, err := g.send("GET", fmt.Sprintf("%s/jobs/%d/logs", actions, job.ID), auth, nil, nil, "")
				if err != nil {
					return "", false, err
				}
				return strings.ToValidUTF8(string(content), "\uFFFD"), true, nil
			}
		}
	}
	return "", false, nil
}

// JITConfig registers a one-job runner and returns its ID and configuration.
func (g *GitHub) JITConfig(repo, name, label string) (int64, string, error) {
	var answer struct {
		Encoded string `json:"encoded_jit_config"`
		Runner  struct {
			ID int64 `json:"id"`
		} `json:"runner"`
	}
	body := map[string]any{"name": name, "runner_group_id": 1, "labels": []string{label}, "work_folder": "_work"}
	if err := g.api(repoOwner(repo), "POST", "/repos/"+repo+"/actions/runners/generate-jitconfig", body, nil, false, &answer); err != nil {
		return 0, "", err
	}
	if answer.Encoded == "" || strings.ContainsAny(answer.Encoded, "\r\n") {
		return 0, "", errors.New("GitHub returned an invalid JIT configuration")
	}
	return answer.Runner.ID, answer.Encoded, nil
}

// RetireIdle is true when the runner is gone or was idle and is now
// deregistered. GitHub refuses to delete a runner that has taken a job, so a
// job that arrives between the status read and the delete keeps its runner.
func (g *GitHub) RetireIdle(repo string, runnerID int64) (bool, error) {
	owner := repoOwner(repo)
	path := fmt.Sprintf("/repos/%s/actions/runners/%d", repo, runnerID)
	var runner struct {
		Busy bool `json:"busy"`
	}
	if err := g.api(owner, "GET", path, nil, nil, false, &runner); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status == 404 {
			return true, nil
		}
		return false, err
	}
	if runner.Busy {
		return false, nil
	}
	if err := g.api(owner, "DELETE", path, nil, []int{204, 404}, false, nil); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) {
			logInfo("Runner %d was not deregistered: HTTP %d", runnerID, apiErr.Status)
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// Runner is a release of actions/runner for a guest.
type Runner struct{ Version, URL, SHA256 string }

var (
	runnerTag    = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)
	sha256Hex    = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	runnerAssets = map[string]string{"linux": "linux", "windows": "win", "macos": "osx"}
)

// LatestRunner is the current actions/runner release asset for a guest, with
// its SHA-256. GitHub only sends jobs to runners within 30 days of the newest
// release, so every job downloads the current one.
func (g *GitHub) LatestRunner(repo, osName, arch string) (Runner, error) {
	var release struct {
		TagName string `json:"tag_name"`
		Assets  []struct {
			Name   string `json:"name"`
			Digest string `json:"digest"`
			URL    string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := g.api(repoOwner(repo), "GET", "/repos/actions/runner/releases/latest", nil, nil, false, &release); err != nil {
		return Runner{}, err
	}
	tag := release.TagName
	if !runnerTag.MatchString(tag) {
		return Runner{}, fmt.Errorf("unexpected actions/runner tag: %s", tag)
	}
	suffix := ".tar.gz"
	if osName == "windows" {
		suffix = ".zip"
	}
	name := fmt.Sprintf("actions-runner-%s-%s-%s%s", runnerAssets[osName], arch, tag[1:], suffix)
	for _, asset := range release.Assets {
		if asset.Name != name {
			continue
		}
		sha := strings.TrimPrefix(asset.Digest, "sha256:")
		if !sha256Hex.MatchString(sha) {
			return Runner{}, fmt.Errorf("actions/runner asset has no SHA-256 digest: %s", name)
		}
		if !strings.HasPrefix(asset.URL, "https://github.com/actions/runner/releases/download/") {
			return Runner{}, fmt.Errorf("unexpected actions/runner download URL: %s", asset.URL)
		}
		return Runner{tag[1:], asset.URL, strings.ToLower(sha)}, nil
	}
	return Runner{}, fmt.Errorf("actions/runner release has no asset %s", name)
}
