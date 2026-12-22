package homeci

// Make the GitHub App from a manifest (README.md, GitHub App).
//
// GitHub's own form makes the App with the permissions that home-ci needs. It
// then sends the browser back to a page on this host with a code, which the
// host trades for the App's ID and private key.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"time"
)

var appPermissions = map[string]string{"administration": "write", "actions": "read", "metadata": "read"}

func appManifest(name, redirect string, public bool) map[string]any {
	const homepage = "https://github.com"
	return map[string]any{
		"name": name, "url": homepage, "redirect_url": redirect, "public": public,
		// home-ci polls; it needs no webhook.
		"hook_attributes":     map[string]any{"url": homepage, "active": false},
		"default_permissions": appPermissions, "default_events": []string{},
	}
}

func appFormURL(organization, state string) string {
	base := "https://github.com/settings/apps/new"
	if organization != "" {
		base = "https://github.com/organizations/" + url.PathEscape(organization) + "/settings/apps/new"
	}
	return base + "?state=" + state
}

// appPage posts the manifest to GitHub's form as soon as it loads.
func appPage(action string, manifest map[string]any) []byte {
	content, _ := json.Marshal(manifest)
	return []byte(`<!DOCTYPE html><html><head><meta charset="utf-8"><title>home-ci</title></head>` +
		`<body onload="document.forms[0].submit()">` +
		`<form action="` + html.EscapeString(action) + `" method="post">` +
		`<input type="hidden" name="manifest" value="` + html.EscapeString(string(content)) + `">` +
		`<p>This page sends you to GitHub to make the home-ci App.</p>` +
		`<button type="submit">Continue to GitHub</button></form></body></html>`)
}

// MadeApp is GitHub's answer when it makes an App.
type MadeApp struct {
	ID      int64  `json:"id"`
	Slug    string `json:"slug"`
	HTMLURL string `json:"html_url"`
	PEM     string `json:"pem"`
	Owner   struct {
		Login string `json:"login"`
	} `json:"owner"`
}

// createApp makes the App, and returns GitHub's answer.
func createApp(organization, name string, public bool, send HTTPFunc, openBrowser func(string), timeout time.Duration) (*MadeApp, error) {
	if send == nil {
		send = sendHTTP
	}
	random := make([]byte, 24)
	rand.Read(random)
	state := base64.RawURLEncoding.EncodeToString(random)
	// Only this machine's browser reaches the page, and the state shows that
	// GitHub's answer is for this request.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	here := "http://" + listener.Addr().String()
	form := appPage(appFormURL(organization, state), appManifest(name, here+"/created", public))
	codes := make(chan string, 1)
	answer := func(w http.ResponseWriter, status int, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		w.Write([]byte(body))
	}
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		switch {
		case r.URL.Path == "/":
			answer(w, 200, string(form))
		case r.URL.Path == "/created" && query.Get("state") == state && query.Get("code") != "":
			answer(w, 200, "<p>GitHub made the App. Go back to the terminal.</p>")
			select {
			case codes <- query.Get("code"):
			default:
			}
		default:
			answer(w, 404, "<p>Not a page of home-ci.</p>")
		}
	})}
	go server.Serve(listener)
	// Shutdown, not Close: the browser gets the page that says to go back to
	// the terminal before the server goes.
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		server.Shutdown(ctx)
	}()
	openBrowser(here + "/")
	var code string
	select {
	case code = <-codes:
	case <-time.After(timeout):
		return nil, errors.New("GitHub did not send the new App back in time")
	}
	headers := map[string]string{"Accept": "application/vnd.github+json", "User-Agent": userAgent,
		"X-GitHub-Api-Version": "2022-11-28"}
	status, _, content, err := send("POST", githubAPI+"/app-manifests/"+url.PathEscape(code)+"/conversions", headers, nil)
	if err != nil {
		return nil, err
	}
	if status != 201 {
		return nil, fmt.Errorf("GitHub did not make the App: HTTP %d", status)
	}
	var made MadeApp
	if err := json.Unmarshal(content, &made); err != nil {
		return nil, err
	}
	return &made, nil
}
