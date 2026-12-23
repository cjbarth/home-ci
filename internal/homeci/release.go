package homeci

// Releases: the version of this program, and the upgrade of a host to a
// release (docs/releasing.md).

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"
	"time"
)

// Version is the release that this program was built from; the release
// build sets it.
var Version = ""

// releaseRepository publishes home-ci's releases.
const releaseRepository = "cjbarth/home-ci"

var releaseTag = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)
var edgeVersion = regexp.MustCompile(`^edge-[0-9a-f]{40}$`)

// edgeTag is the prerelease that holds the newest build of main.
const edgeTag = "edge"
const stableChannel = "stable"

func isReleaseTag(tag string) bool { return releaseTag.MatchString(tag) || tag == edgeTag }

// version is this program's version: X.Y.Z of a release, edge-COMMIT of a
// published main build, else what Go recorded of a local build.
func version() string {
	if Version != "" {
		return strings.TrimPrefix(Version, "v")
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return strings.TrimPrefix(info.Main.Version, "v")
	}
	return "dev"
}

// The published executable carries its channel. Local builds default to stable.
func updateChannel(current string) string {
	if edgeVersion.MatchString(current) {
		return edgeTag
	}
	return stableChannel
}

// assetName is the release file of home-ci for this system.
func assetName() string {
	name := "home-ci-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

type githubRelease struct {
	Tag    string `json:"tag_name"`
	Name   string `json:"name"`
	Assets []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

// The moving edge tag names a channel, not a version. Publishing sets its
// release title to the same version that is in the executable.
func (r githubRelease) version() (string, error) {
	if r.Tag == edgeTag {
		if !edgeVersion.MatchString(r.Name) {
			return "", fmt.Errorf("the edge release has no build version; try again after it is published")
		}
		return r.Name, nil
	}
	return strings.TrimPrefix(r.Tag, "v"), nil
}

func (r githubRelease) asset(name string) string {
	for _, asset := range r.Assets {
		if asset.Name == name {
			return asset.URL
		}
	}
	return ""
}

// releaseAPI is GitHub's API, which tests replace.
var releaseAPI = "https://api.github.com"

// findRelease is the newest stable release, or the one tagged tag.
func findRelease(tag string) (githubRelease, error) {
	path := "/repos/" + releaseRepository + "/releases/latest"
	latest := tag == "" || tag == stableChannel
	if !latest {
		if !isReleaseTag(tag) {
			return githubRelease{}, fmt.Errorf("a release tag is vX.Y.Z, %s or %s, not %s", stableChannel, edgeTag, tag)
		}
		path = "/repos/" + releaseRepository + "/releases/tags/" + tag
	}
	request, err := http.NewRequest(http.MethodGet, releaseAPI+path, nil)
	if err != nil {
		return githubRelease{}, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", userAgent)
	response, err := httpClient.Do(request)
	if err != nil {
		return githubRelease{}, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		if !latest {
			return githubRelease{}, fmt.Errorf("%s has no release %s", releaseRepository, tag)
		}
		return githubRelease{}, fmt.Errorf("%s has no stable release yet", releaseRepository)
	}
	if response.StatusCode != http.StatusOK {
		return githubRelease{}, fmt.Errorf("GitHub's releases of %s: HTTP %d", releaseRepository, response.StatusCode)
	}
	var found githubRelease
	if err := json.NewDecoder(response.Body).Decode(&found); err != nil {
		return githubRelease{}, err
	}
	if latest && !releaseTag.MatchString(found.Tag) || !latest && found.Tag != tag {
		return githubRelease{}, fmt.Errorf("unexpected release tag %s", found.Tag)
	}
	return found, nil
}

func releaseForUpgrade(to, current string) (githubRelease, string, error) {
	if to == "" {
		to = updateChannel(current)
	}
	found, err := findRelease(to)
	if err != nil {
		return githubRelease{}, "", err
	}
	target, err := found.version()
	return found, target, err
}

// releaseDigest is the SHA-256 of a file of a release, from its SHA256SUMS.
func releaseDigest(sums []byte, name string) (string, error) {
	scanner := bufio.NewScanner(bytes.NewReader(sums))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == name && sha256Hex.MatchString(fields[0]) {
			return strings.ToLower(fields[0]), nil
		}
	}
	return "", fmt.Errorf("the release's SHA256SUMS does not list %s", name)
}

// thisProgram is the path of this program, with links resolved.
func thisProgram() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return exe, nil
}

// downloadRelease replaces this program with the release's, after it checks
// the release's SHA-256.
func downloadRelease(found githubRelease) error {
	name := assetName()
	link, sumsLink := found.asset(name), found.asset("SHA256SUMS")
	if link == "" || sumsLink == "" {
		return fmt.Errorf("the release %s has no %s for this system", found.Tag, name)
	}
	sums, err := fetch(sumsLink, 2*time.Minute)
	if err != nil {
		return err
	}
	sha, err := releaseDigest(sums, name)
	if err != nil {
		return err
	}
	exe, err := thisProgram()
	if err != nil {
		return err
	}
	fresh := exe + ".new"
	os.Remove(fresh)
	if _, err := download(link, fresh, sha); err != nil {
		if errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("%s cannot be replaced: %w", exe, err)
		}
		return err
	}
	if err := os.Chmod(fresh, 0o755); err != nil {
		return err
	}
	return replaceProgram(fresh, exe)
}

// launch runs a command of this program, which upgrade may just have
// replaced, with the terminal.
var launch = func(args ...string) int {
	exe, err := thisProgram()
	if err != nil {
		fmt.Fprintln(os.Stderr, "home-ci:", err)
		return 1
	}
	command := exec.Command(exe, args...)
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	code := 0
	if err := command.Run(); err != nil {
		code = 1
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		}
	}
	if code != 0 && code != restartExit {
		fmt.Printf("Command failed (exit %d). See the output and logs.\n", code)
	}
	return code
}

// upgrade moves this program to the newest release of its channel or the
// one named. It builds no missing image, only the controller, when this host
// has images (docs/releasing.md, Upgrade a host).
func upgrade(ctl *Controller, to string, check bool) (int, error) {
	current := version()
	found, target, err := releaseForUpgrade(to, current)
	if err != nil {
		return 1, err
	}
	installed := installedVersion(ctl.Root)
	if installed == "" {
		installed = "none"
	}
	if check {
		fmt.Printf("Installed: %s; this program: %s; selected release: %s\n", installed, current, target)
		if current == target && installed == target {
			fmt.Println("home-ci is up to date.")
		}
		return 0, nil
	}
	if target == current {
		if installed == current {
			fmt.Printf("home-ci %s is installed, the release that you asked for.\n", target)
			return 0, nil
		}
	} else {
		fmt.Printf("Downloading home-ci %s...\n", target)
		if err := downloadRelease(found); err != nil {
			return 1, err
		}
	}
	fmt.Printf("This program is home-ci %s; installing it.\n", target)
	bases, err := ctl.BaseRecords()
	if err != nil {
		return 1, err
	}
	return launch(append([]string{"install"}, sortedKeys(bases)...)...), nil
}
