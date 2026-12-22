package homeci

// Making the GitHub App from its manifest, through the browser.

import (
	"encoding/json"
	"errors"
	"html"
	"io"
	"maps"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// browser reads the local page, then comes back as GitHub's redirect would.
type browser struct {
	t        *testing.T
	done     sync.WaitGroup
	action   string
	manifest map[string]any
	forged   int
}

func (b *browser) open(address string) {
	b.done.Add(1)
	go func() {
		defer b.done.Done()
		b.visit(address)
	}()
}

func (b *browser) get(address string) (int, string) {
	response, err := http.Get(address)
	if err != nil {
		b.t.Error(err)
		return 0, ""
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(body)
}

func (b *browser) visit(address string) {
	_, page := b.get(address)
	action := regexp.MustCompile(`action="([^"]+)"`).FindStringSubmatch(page)
	manifest := regexp.MustCompile(`name="manifest" value="([^"]+)"`).FindStringSubmatch(page)
	if action == nil || manifest == nil {
		b.t.Errorf("page %s", page)
		return
	}
	b.action = html.UnescapeString(action[1])
	if err := json.Unmarshal([]byte(html.UnescapeString(manifest[1])), &b.manifest); err != nil {
		b.t.Error(err)
		return
	}
	_, state, _ := strings.Cut(b.action, "state=")
	redirect, _ := b.manifest["redirect_url"].(string)
	b.forged, _ = b.get(redirect + "?code=forged&state=wrong")
	b.get(redirect + "?code=c0de&state=" + state)
}

type conversions struct{ calls []string }

func (c *conversions) send(method, address string, headers map[string]string, body []byte) (int, map[string]string, []byte, error) {
	c.calls = append(c.calls, method+" "+address)
	answer, _ := json.Marshal(object{"id": 42, "slug": "home-ci", "pem": "PEM", "owner": object{"login": "octo"},
		"html_url": "https://github.com/apps/home-ci"})
	return 201, nil, answer, nil
}

func TestTheFormMakesTheAppAndTheCodeIsTradedForItsKey(t *testing.T) {
	fake, b := &conversions{}, &browser{t: t}
	made, err := createApp("", "home-ci", false, fake.send, b.open, 30*time.Second)
	b.done.Wait()
	if err != nil || made.PEM != "PEM" || made.ID != 42 || made.Owner.Login != "octo" {
		t.Fatalf("%+v %v", made, err)
	}
	if !strings.HasPrefix(b.action, "https://github.com/settings/apps/new?state=") {
		t.Fatalf("action %s", b.action)
	}
	permissions, _ := b.manifest["default_permissions"].(map[string]any)
	hook, _ := b.manifest["hook_attributes"].(map[string]any)
	want := map[string]any{}
	for key, value := range appPermissions {
		want[key] = value
	}
	if !maps.Equal(permissions, want) || b.manifest["public"] != false || hook["active"] != false ||
		!strings.HasPrefix(b.manifest["redirect_url"].(string), "http://127.0.0.1:") {
		t.Fatalf("manifest %v", b.manifest)
	}
	if b.forged != 404 || len(fake.calls) != 1 ||
		fake.calls[0] != "POST https://api.github.com/app-manifests/c0de/conversions" {
		t.Fatalf("forged %d, calls %v", b.forged, fake.calls)
	}
}

func TestAnOrganizationGetsItsOwnForm(t *testing.T) {
	if got := appFormURL("my org", "s"); got != "https://github.com/organizations/my%20org/settings/apps/new?state=s" {
		t.Fatal(got)
	}
}

func TestNoAnswerInTimeIsAnError(t *testing.T) {
	fake := &conversions{}
	if _, err := createApp("", "home-ci", false, fake.send, func(string) {}, 50*time.Millisecond); err == nil ||
		len(fake.calls) != 0 {
		t.Fatalf("%v %v", err, fake.calls)
	}
}

func TestGitHubRefusingTheConversionIsAnError(t *testing.T) {
	b := &browser{t: t}
	refuse := func(string, string, map[string]string, []byte) (int, map[string]string, []byte, error) {
		return 422, nil, nil, nil
	}
	_, err := createApp("", "home-ci", true, refuse, b.open, 30*time.Second)
	b.done.Wait()
	if err == nil || !strings.Contains(err.Error(), "HTTP 422") || errors.Is(err, io.EOF) {
		t.Fatalf("error %v", err)
	}
}
