package homeci

// The host, not the job VM, installs iOS apps. The only input from a workflow
// is an IPA artifact of a successful run of an explicitly trusted branch.

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	iosRulesFile    = "ios-deployments.json"
	iosStatusFile   = "ios-deployment-status.json"
	iosArtifactName = "home-ci-ios"
	iosIPAName      = "app.ipa"
	iosRetry        = 5 * time.Minute
	iosMaxArchive   = 512 << 20
	iosMaxIPA       = 1 << 30
)

// IOSDeployment is an opt-in rule owned by the host user. It is never made
// from a runner's log, a guest file or a workflow's input.
type IOSDeployment struct {
	Repo     string `json:"repository"`
	Workflow string `json:"workflow"`
	Branch   string `json:"branch"`
	Artifact string `json:"artifact"`
	UDID     string `json:"udid"`
}

var iosRepoPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
var iosWorkflowPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+\.ya?ml$`)
var iosUDIDPattern = regexp.MustCompile(`^[A-Fa-f0-9-]{20,64}$`)

func (r IOSDeployment) validate() error {
	owner, name, _ := strings.Cut(r.Repo, "/")
	if !iosRepoPattern.MatchString(r.Repo) || owner == "." || owner == ".." || name == "." || name == ".." {
		return fmt.Errorf("name a repository as OWNER/NAME")
	}
	if !iosWorkflowPattern.MatchString(r.Workflow) {
		return fmt.Errorf("name the workflow file, for example ios.yml (not its path or display name)")
	}
	if r.Branch == "" || strings.ContainsAny(r.Branch, "\r\n\t |") {
		return fmt.Errorf("name a branch, for example main")
	}
	if r.Artifact == "" || strings.ContainsAny(r.Artifact, "\r\n\t|") {
		return fmt.Errorf("name an Actions artifact")
	}
	if !iosUDIDPattern.MatchString(r.UDID) {
		return fmt.Errorf("use the device UDID that xtool devices shows")
	}
	return nil
}

func (r IOSDeployment) key() string {
	return strings.Join([]string{strings.ToLower(r.Repo), r.Workflow, r.Branch, r.Artifact, strings.ToLower(r.UDID)}, "|")
}

func (r IOSDeployment) description() string {
	return fmt.Sprintf("%s %s (%s), %s -> %s", r.Repo, r.Workflow, r.Branch, r.Artifact, r.UDID)
}

func iosBinary(root string) string {
	return filepath.Join(root, "ios", "xtool-"+xtoolVersion, "xtool")
}

func readIOSRules(root string) ([]IOSDeployment, error) {
	var rules []IOSDeployment
	_, err := loadJSON(filepath.Join(root, iosRulesFile), &rules)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, r := range rules {
		if err := r.validate(); err != nil {
			return nil, fmt.Errorf("iOS deployment: %w", err)
		}
		if seen[r.key()] {
			return nil, fmt.Errorf("duplicate iOS deployment: %s", r.description())
		}
		seen[r.key()] = true
	}
	return rules, nil
}

type iosRun struct {
	ID        int64  `json:"id"`
	Number    int64  `json:"run_number"`
	Attempt   int    `json:"run_attempt"`
	CreatedAt string `json:"created_at"`
}

func (r iosRun) newerThan(old iosRun) bool {
	if r.ID == old.ID {
		return r.Attempt > old.Attempt
	}
	if r.CreatedAt != old.CreatedAt {
		return r.CreatedAt > old.CreatedAt
	}
	return r.ID > old.ID
}

type iosArtifact struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Expired bool   `json:"expired"`
	Size    int64  `json:"size_in_bytes"`
	Digest  string `json:"digest"`
}

type iosStatus struct {
	Installed iosRun    `json:"installed"`
	Message   string    `json:"message"`
	RetryAt   time.Time `json:"retry_at,omitempty"`
}

func readIOSStatus(root string) (map[string]iosStatus, error) {
	state := map[string]iosStatus{}
	_, err := loadJSON(filepath.Join(root, iosStatusFile), &state)
	if state == nil {
		state = map[string]iosStatus{}
	}
	return state, err
}

// iosHub is deliberately read-only. Deployment needs no new App permission.
type iosHub interface {
	LatestIOSRun(IOSDeployment) (iosRun, error)
	IOSArtifact(IOSDeployment, iosRun) (iosArtifact, error)
	DownloadIOSArtifact(IOSDeployment, iosArtifact) ([]byte, error)
}

type iosInstaller interface {
	Ready(udid string) error
	Install(udid, ipa string) error
}

type xtoolInstaller struct{ Binary string }

type iosDevice struct {
	name string
	udid string
}

// xtool 1.26 prints one "name [connection type]: UDID" line per device.
func listIOSDevices(binary, connection string) ([]iosDevice, error) {
	out, err := runTool(30*time.Second, nil, nil, binary, "devices", connection, "--no-wait")
	if err != nil {
		return nil, err
	}
	var devices []iosDevice
	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		_, id, found := strings.Cut(line, "]: ")
		id = strings.TrimSpace(id)
		if found && iosUDIDPattern.MatchString(id) {
			key := strings.ToLower(id)
			if !seen[key] {
				seen[key] = true
				devices = append(devices, iosDevice{name: line, udid: id})
			}
		}
	}
	if len(devices) == 0 && strings.TrimSpace(out) != "" {
		return nil, fmt.Errorf("xtool returned an unrecognized device list: %q", strings.TrimSpace(out))
	}
	return devices, nil
}

func waitIOSDevices(binary string, wait time.Duration) ([]iosDevice, error) {
	until := time.Now().Add(wait)
	for {
		devices, err := listIOSDevices(binary, "--network")
		if err != nil || len(devices) > 0 || !time.Now().Before(until) {
			return devices, err
		}
		time.Sleep(min(time.Second, time.Until(until)))
	}
}

func (x xtoolInstaller) Ready(udid string) error {
	devices, err := listIOSDevices(x.Binary, "--network")
	if err != nil {
		return err
	}
	for _, device := range devices {
		if strings.EqualFold(device.udid, udid) {
			return nil
		}
	}
	return fmt.Errorf("device %s is not visible on Wi-Fi; unlock it and check Finder", udid)
}

func (x xtoolInstaller) Install(udid, ipa string) error {
	// No stdin: never agree to revoke a certificate, or wait for a password
	// or a two-factor code in the boot service.
	return runShown(5*time.Minute, nil, x.Binary, "install", "--network", "--udid", udid, ipa)
}

// extractIOSIPA accepts exactly a single app.ipa in the upload-artifact ZIP.
// Never extract filenames, symlinks or executable files supplied by the job
// into the host's state folder.
func extractIOSIPA(data []byte, artifact iosArtifact, dir string) (string, error) {
	if len(data) == 0 || len(data) > iosMaxArchive {
		return "", fmt.Errorf("invalid artifact archive size")
	}
	if artifact.Digest != "" {
		sum := sha256.Sum256(data)
		if artifact.Digest != "sha256:"+hex.EncodeToString(sum[:]) {
			return "", fmt.Errorf("artifact SHA-256 does not match GitHub")
		}
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", err
	}
	if len(archive.File) != 1 {
		return "", fmt.Errorf("the artifact must contain only %s", iosIPAName)
	}
	f := archive.File[0]
	if f.Name != iosIPAName || !f.Mode().IsRegular() || f.UncompressedSize64 == 0 || f.UncompressedSize64 > iosMaxIPA {
		return "", fmt.Errorf("the artifact must contain one regular %s file (maximum 1 GiB)", iosIPAName)
	}
	in, err := f.Open()
	if err != nil {
		return "", err
	}
	defer in.Close()
	path := filepath.Join(dir, iosIPAName)
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	n, err := io.Copy(out, io.LimitReader(in, iosMaxIPA+1))
	closeErr := out.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if n > iosMaxIPA || uint64(n) != f.UncompressedSize64 {
		return "", fmt.Errorf("invalid IPA size")
	}
	if err := validateIOSIPA(path); err != nil {
		return "", err
	}
	return path, nil
}

// Check the package structure without extracting or executing inner files.
func validateIOSIPA(path string) error {
	ipa, err := zip.OpenReader(path)
	if err != nil {
		return fmt.Errorf("%s is not a valid ZIP archive: %w", iosIPAName, err)
	}
	defer ipa.Close()
	// An app extension or framework can also have an Info.plist. Only
	// the main app at Payload/<name>.app/Info.plist identifies the IPA.
	apps := 0
	for _, f := range ipa.File {
		parts := strings.Split(f.Name, "/")
		if len(parts) == 3 && parts[0] == "Payload" &&
			strings.HasSuffix(parts[1], ".app") && len(parts[1]) > len(".app") &&
			parts[2] == "Info.plist" && f.Mode().IsRegular() && f.UncompressedSize64 > 0 {
			apps++
		}
	}
	if apps != 1 {
		return fmt.Errorf("%s must contain one Payload/*.app/Info.plist", iosIPAName)
	}
	return nil
}

type iosDeployer struct {
	Root      string
	GitHub    iosHub
	Installer iosInstaller
	Clock     func() time.Time
}

func (d *iosDeployer) install(r IOSDeployment, run iosRun) error {
	if err := d.Installer.Ready(r.UDID); err != nil {
		return err
	}
	artifact, err := d.GitHub.IOSArtifact(r, run)
	if err != nil {
		return err
	}
	data, err := d.GitHub.DownloadIOSArtifact(r, artifact)
	if err != nil {
		return err
	}
	folder, err := os.MkdirTemp(d.Root, "ios-install-")
	if err != nil {
		return err
	}
	defer removeAll(folder)
	path, err := extractIOSIPA(data, artifact, folder)
	if err != nil {
		return err
	}
	return d.Installer.Install(r.UDID, path)
}

// Poll tries one new successful run while no job is waiting. The
// latest successful run replaces an unapplied one. Failure never changes a
// workflow's result or prevents the controller from running jobs.
func (d *iosDeployer) Poll() error {
	rules, err := readIOSRules(d.Root)
	if err != nil || len(rules) == 0 {
		return err
	}
	state, err := readIOSStatus(d.Root)
	if err != nil {
		return err
	}
	for _, rule := range rules {
		last := state[rule.key()]
		if d.Clock().Before(last.RetryAt) {
			continue
		}
		run, err := d.GitHub.LatestIOSRun(rule)
		if err == nil && (run.ID == 0 || !run.newerThan(last.Installed)) {
			continue
		}
		if err == nil {
			logInfo("iOS deployment: %s, run %d attempt %d", rule.description(), run.Number, run.Attempt)
			err = d.install(rule, run)
		}
		if err != nil {
			last.Message = err.Error()
			last.RetryAt = d.Clock().Add(iosRetry)
			logWarn("iOS deployment %s: %v; retry in %s", rule.description(), err, iosRetry)
		} else {
			last = iosStatus{Installed: run, Message: fmt.Sprintf("Installed run %d, attempt %d", run.Number, run.Attempt)}
			logInfo("iOS deployment: %s: %s", rule.description(), last.Message)
		}
		state[rule.key()] = last
		// Give GitHub jobs a chance to run before trying another device.
		return saveJSON(filepath.Join(d.Root, iosStatusFile), state)
	}
	return nil
}

func iosStatusLines(root string) []string {
	rules, err := readIOSRules(root)
	if err != nil {
		return []string{"iOS deployments: " + err.Error()}
	}
	if len(rules) == 0 {
		return []string{"iOS deployments: none"}
	}
	states, err := readIOSStatus(root)
	if err != nil {
		return []string{"iOS deployments: " + err.Error()}
	}
	lines := []string{"iOS deployments:"}
	for _, r := range rules {
		state := states[r.key()]
		message := state.Message
		if message == "" {
			message = "Waiting for a successful workflow"
		}
		if !state.RetryAt.IsZero() {
			message += "; retry after " + state.RetryAt.Local().Format("2006-01-02 15:04")
		}
		lines = append(lines, "  "+r.description()+": "+message)
	}
	return lines
}
