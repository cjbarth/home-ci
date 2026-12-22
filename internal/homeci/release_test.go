package homeci

// Releases: finding one, checking its files, and the installed version.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// releaseServer answers for GitHub's releases of home-ci.
func releaseServer(t *testing.T, releases map[string]string) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const prefix = "/repos/" + releaseRepository + "/releases/"
		tag, ok := releases[strings.TrimPrefix(r.URL.Path, prefix)]
		if !strings.HasPrefix(r.URL.Path, prefix) || !ok || r.Header.Get("User-Agent") == "" {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(object{"tag_name": tag, "assets": array{
			object{"name": "SHA256SUMS", "browser_download_url": "https://example.invalid/SHA256SUMS"}}})
	}))
	t.Cleanup(server.Close)
	saved := releaseAPI
	releaseAPI = server.URL
	t.Cleanup(func() { releaseAPI = saved })
}

func TestTheNewestOrANamedReleaseIsFound(t *testing.T) {
	releaseServer(t, map[string]string{"latest": "v0.10.0", "tags/v0.9.0": "v0.9.0", "tags/edge": "edge"})
	if found, err := findRelease(""); err != nil || found.Tag != "v0.10.0" || found.asset("SHA256SUMS") == "" {
		t.Fatalf("%+v %v", found, err)
	}
	if found, err := findRelease("v0.9.0"); err != nil || found.Tag != "v0.9.0" {
		t.Fatalf("%+v %v", found, err)
	}
	if found, err := findRelease("edge"); err != nil || found.Tag != "edge" {
		t.Fatalf("%+v %v", found, err)
	}
	for tag, want := range map[string]string{"v9.9.9": "has no release v9.9.9", "nightly": "a release tag is vX.Y.Z",
		"v1.0.0-rc.1": "a release tag is vX.Y.Z"} {
		if _, err := findRelease(tag); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v", tag, err)
		}
	}
}

func TestNoReleaseYetSaysSo(t *testing.T) {
	releaseServer(t, map[string]string{})
	if _, err := findRelease(""); err == nil || !strings.Contains(err.Error(), "has no release yet") {
		t.Fatalf("error %v", err)
	}
}

func TestAnUnexpectedLatestTagIsRefused(t *testing.T) {
	releaseServer(t, map[string]string{"latest": "nightly"})
	if _, err := findRelease(""); err == nil || !strings.Contains(err.Error(), "unexpected release tag") {
		t.Fatalf("error %v", err)
	}
}

func TestTheDigestOfAReleaseFileComesFromItsSums(t *testing.T) {
	sum := sha256.Sum256([]byte("program"))
	digest := hex.EncodeToString(sum[:])
	sums := []byte(strings.ToUpper(digest) + "  home-ci-linux-amd64\n" + digest + " *home-ci-windows-amd64.exe\n" +
		"not-a-digest  home-ci-darwin-arm64\n")
	for _, name := range []string{"home-ci-linux-amd64", "home-ci-windows-amd64.exe"} {
		if got, err := releaseDigest(sums, name); err != nil || got != digest {
			t.Fatalf("%s: %s %v", name, got, err)
		}
	}
	if _, err := releaseDigest(sums, "home-ci-darwin-arm64"); err == nil {
		t.Fatal("a malformed line was read")
	}
}

func TestAReleaseWithoutThisSystemsFileIsNotDownloaded(t *testing.T) {
	err := downloadRelease(githubRelease{Tag: "v1.0.0"})
	if err == nil || !strings.Contains(err.Error(), "has no "+assetName()) {
		t.Fatalf("error %v", err)
	}
}

func TestTheAssetNameIsThisSystems(t *testing.T) {
	name := assetName()
	if !strings.HasPrefix(name, "home-ci-") || strings.HasSuffix(name, ".exe") != (filepath.Ext(name) == ".exe") {
		t.Fatal(name)
	}
}

func TestTheVersionIsTheReleaseWithoutItsV(t *testing.T) {
	saved := Version
	t.Cleanup(func() { Version = saved })
	Version = "v1.2.3"
	if version() != "1.2.3" {
		t.Fatal(version())
	}
	Version = ""
	if version() == "" {
		t.Fatal("no version")
	}
}

func TestInstalledVersionIsThatOfTheCopy(t *testing.T) {
	root := t.TempDir()
	if installedVersion(root) != "" {
		t.Fatal("a version with nothing installed")
	}
	must(t, os.MkdirAll(filepath.Join(root, "app"), 0o755))
	must(t, os.WriteFile(filepath.Join(root, "app", "version.txt"), []byte("0.3.1\n"), 0o644))
	if installedVersion(root) != "0.3.1" {
		t.Fatal(installedVersion(root))
	}
}

func TestUpgradeCheckOnlyReports(t *testing.T) {
	releaseServer(t, map[string]string{"latest": "v0.10.0"})
	saved, savedVersion := launch, Version
	t.Cleanup(func() { launch, Version = saved, savedVersion })
	launched := false
	launch = func(...string) int { launched = true; return 0 }
	Version = "v0.9.0"
	ctl := guideTest(t, nil, nil)
	var code int
	var err error
	out, _ := captureOutput(t, func() { code, err = upgrade(ctl, "", true) })
	if code != 0 || err != nil || launched || out != "Installed: none; this program: 0.9.0; newest release: 0.10.0\n" {
		t.Fatalf("%d %v %q", code, err, out)
	}
}

func TestUpgradingToThisVersionInstallsItWithTheImagesOfTheHost(t *testing.T) {
	releaseServer(t, map[string]string{"tags/v0.9.0": "v0.9.0"})
	saved, savedVersion := launch, Version
	t.Cleanup(func() { launch, Version = saved, savedVersion })
	var launched []string
	launch = func(args ...string) int { launched = args; return 0 }
	Version = "v0.9.0"
	ctl := guideTest(t, map[string]Record{"ubuntu-x64": {"name": "hc-base-ubuntu-x64-1", "os": "linux"}}, nil)
	captureOutput(t, func() {
		if code, err := upgrade(ctl, "v0.9.0", false); code != 0 || err != nil {
			t.Fatalf("%d %v", code, err)
		}
	})
	if strings.Join(launched, " ") != "install ubuntu-x64" {
		t.Fatalf("launched %v", launched)
	}
	// Once installed, the same release does nothing.
	must(t, os.MkdirAll(filepath.Join(ctl.Root, "app"), 0o755))
	must(t, os.WriteFile(filepath.Join(ctl.Root, "app", "version.txt"), []byte("0.9.0"), 0o644))
	launched = nil
	out, _ := captureOutput(t, func() { upgrade(ctl, "v0.9.0", false) })
	if launched != nil || !strings.Contains(out, "is installed") {
		t.Fatalf("launched %v, %q", launched, out)
	}
}
