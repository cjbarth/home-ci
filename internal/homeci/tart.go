package homeci

// Tart on the Mac: the Ubuntu ARM64 and macOS bases.
//
// A base is a stopped Tart VM. A job VM is an APFS clone of it, started with
// the job disc attached, that runs one job and powers itself off; the
// controller then deletes it. Every VM runs on Softnet, which lets it reach
// the internet and nothing on the home network (README.md, Security).
//
// The Ubuntu base starts from Ubuntu's cloud image and runs the same
// linux-base.sh as on Hyper-V, with progress on the VM's serial console. The
// macOS base starts from Cirrus Labs' Xcode image, because Xcode downloads
// need an Apple ID; tart exec runs macos-base.sh in it through the guest
// agent.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// macosImage is the newest Xcode for macOS 27. Cirrus Labs rebuild it from
// each new macOS release, which is how the base gets macOS updates. Bump the
// macOS name when they publish images for the next macOS (README.md, Mac).
const macosImage = "ghcr.io/cirruslabs/macos-golden-gate-xcode:latest"

const guestStage = "/private/var/tmp/homeci"

var manifestDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// macosSource is the image and the digest of its current manifest.
func macosSource() (Record, error) {
	host, image, _ := strings.Cut(macosImage, "/")
	at := strings.LastIndex(image, ":")
	repository, tag := image[:at], image[at+1:]
	query := url.Values{"service": {host}, "scope": {"repository:" + repository + ":pull"}}
	answer, err := fetch("https://"+host+"/token?"+query.Encode(), 30*time.Second)
	if err != nil {
		return nil, err
	}
	var grant struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(answer, &grant); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodHead, "https://"+host+"/v2/"+repository+"/manifests/"+tag, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+grant.Token)
	request.Header.Set("User-Agent", userAgent)
	request.Header.Set("Accept", "application/vnd.oci.image.manifest.v1+json, application/vnd.oci.image.index.v1+json, "+
		"application/vnd.docker.distribution.manifest.v2+json, application/vnd.docker.distribution.manifest.list.v2+json")
	response, err := httpClient.Do(request)
	if err != nil {
		return nil, err
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the macOS image registry answered HTTP %d", response.StatusCode)
	}
	digest := response.Header.Get("Docker-Content-Digest")
	if !manifestDigest.MatchString(digest) {
		return nil, errors.New("the macOS image registry did not give a SHA-256 manifest digest")
	}
	return Record{"source": macosImage, "source_digest": digest}, nil
}

// Tart is the backend of the Mac's Linux and macOS VMs.
type Tart struct {
	root, logs, cache, work string
	cpus, memoryMiB         int

	mu     sync.Mutex
	serial map[string]chan struct{}
	jobs   map[string]*started
}

// NewTart makes the backend, with the settings' "tart" section.
func NewTart(root string, settings Record) *Tart {
	return &Tart{root: root, logs: filepath.Join(root, "logs"), cache: filepath.Join(root, "cache"),
		work: filepath.Join(root, "tart-work"), cpus: settingInt(settings, "cpus", 4),
		memoryMiB: settingInt(settings, "memory_gib", 8) * 1024,
		serial:    map[string]chan struct{}{}, jobs: map[string]*started{}}
}

// env is the environment of tart: the controller's own Tart store, apart
// from any VMs of the user's.
func (t *Tart) env() []string {
	return append(os.Environ(), "TART_HOME="+filepath.Join(t.root, "tart"))
}

// --- Tart plumbing -------------------------------------------------------------------

func (t *Tart) tart(timeout time.Duration, args ...string) (string, error) {
	tart, err := tool("tart")
	if err != nil {
		return "", err
	}
	if timeout == 0 {
		timeout = 10 * time.Minute
	}
	return runTool(timeout, t.env(), nil, tart, args...)
}

// tartShown runs tart with its progress on the terminal.
func (t *Tart) tartShown(timeout time.Duration, args ...string) error {
	tart, err := tool("tart")
	if err != nil {
		return err
	}
	return runShown(timeout, t.env(), tart, args...)
}

func (t *Tart) disk(name string) string {
	return filepath.Join(t.root, "tart", "vms", name, "disk.img")
}

type tartVM struct {
	Name    string `json:"Name"`
	Running bool   `json:"Running"`
}

func (t *Tart) vms() (map[string]tartVM, error) {
	output, err := t.tart(0, "list", "--source", "local", "--format", "json")
	if err != nil {
		return nil, err
	}
	var listed []tartVM
	if strings.TrimSpace(output) != "" {
		if err := json.Unmarshal([]byte(output), &listed); err != nil {
			return nil, err
		}
	}
	result := map[string]tartVM{}
	for _, vm := range listed {
		result[vm.Name] = vm
	}
	return result, nil
}

// run starts a VM in its own session, so it outlives a controller restart.
func (t *Tart) run(name string, disks []string, serial string) (*started, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	tart, err := tool("tart")
	if err != nil {
		return nil, err
	}
	args := []string{"run", name, "--no-graphics", "--no-audio", "--no-clipboard", "--net-softnet"}
	for _, disk := range disks {
		args = append(args, "--disk="+disk+":ro")
	}
	if err := os.MkdirAll(t.logs, 0o755); err != nil {
		return nil, err
	}
	var terminal *os.File
	if serial != "" {
		if terminal, err = t.serialLog(name, serial); err != nil {
			return nil, err
		}
		args = append(args, "--serial-path="+terminal.Name())
	}
	out, err := os.OpenFile(filepath.Join(t.logs, name+".tart.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	defer out.Close()
	command := exec.Command(tart, args...)
	command.Env, command.Stdout, command.Stderr = t.env(), out, out
	detach(command)
	process, err := startProcess(command)
	if err != nil {
		if terminal != nil {
			terminal.Close()
		}
		return nil, err
	}
	if terminal != nil {
		// Held open until the VM stops: with no open terminal, reads of the
		// other end fail and the log copy would stop early.
		go func() {
			<-process.done
			terminal.Close()
		}()
	}
	return process, nil
}

// serialLog copies the VM's serial console into path, and returns the
// terminal that Tart opens.
func (t *Tart) serialLog(name, path string) (*os.File, error) {
	primary, secondary, err := openPTY()
	if err != nil {
		return nil, err
	}
	out, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		primary.Close()
		secondary.Close()
		return nil, err
	}
	done := make(chan struct{})
	t.mu.Lock()
	t.serial[name] = done
	t.mu.Unlock()
	go func() {
		defer close(done)
		defer primary.Close()
		defer out.Close()
		io.Copy(out, primary)
	}()
	return secondary, nil
}

// joinSerial waits up to 30 s for a VM's serial copy to finish.
func (t *Tart) joinSerial(name string) {
	t.mu.Lock()
	done := t.serial[name]
	delete(t.serial, name)
	t.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-time.After(30 * time.Second):
		}
	}
}

func (t *Tart) wait(process *started, name string, timeout int) error {
	logPath, err := vmLogPath(t.root, name)
	if err != nil {
		return err
	}
	// Tart runs the VM in a separate Virtualization.framework process, so its
	// CPU use is not read here.
	progress := newBuildProgress(name, logPath, timeout, nil)
	for process.running() {
		if err := progress.check("", allocatedBytes(t.disk(name)), -1); err != nil {
			return err
		}
		process.wait(15 * time.Second)
	}
	return nil
}

// exec runs a command in the guest through its agent, with its output in the
// VM's log, and returns that output.
func (t *Tart) exec(name string, stdin []byte, expectShutdown bool, command ...string) (string, error) {
	tart, err := tool("tart")
	if err != nil {
		return "", err
	}
	args := []string{"exec"}
	if stdin != nil {
		args = append(args, "-i")
	}
	args = append(append(args, name), command...)
	logPath, err := vmLogPath(t.root, name)
	if err != nil {
		return "", err
	}
	progress := newBuildProgress(name, logPath, 3*3600, nil)
	out, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	info, err := out.Stat()
	if err != nil {
		out.Close()
		return "", err
	}
	offset := info.Size()
	cmd := exec.Command(tart, args...)
	cmd.Env, cmd.Stdout, cmd.Stderr = t.env(), out, out
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	process, err := startProcess(cmd)
	if err != nil {
		out.Close()
		return "", err
	}
	for !process.wait(15 * time.Second) {
		if err := progress.check("", allocatedBytes(t.disk(name)), -1); err != nil {
			process.kill()
			<-process.done
			out.Close()
			return "", err
		}
	}
	out.Close()
	data, _ := os.ReadFile(logPath)
	text := ""
	if int64(len(data)) >= offset {
		text = strings.ToValidUTF8(string(data[offset:]), "\uFFFD")
	}
	if code := process.exitCode(); code != 0 {
		if !expectShutdown {
			return "", fmt.Errorf("guest command failed in %s (exit %d); see %s", name, code, logPath)
		}
		// A shutdown can close the guest agent stream before its exit status
		// arrives. The caller must also confirm the VM has stopped.
		if err := requireBaseReady(text, name, logPath); err != nil {
			return "", err
		}
		logInfo("%s: guest agent exited %d after base-ready; checking VM shutdown", name, code)
	}
	return text, nil
}

func (t *Tart) waitForAgent(name string) error {
	tart, err := tool("tart")
	if err != nil {
		return err
	}
	deadline := time.Now().Add(10 * time.Minute)
	for {
		if _, err := runTool(time.Minute, t.env(), nil, tart, "exec", name, "true"); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the guest agent of %s did not answer within 10 minutes", name)
		}
		time.Sleep(10 * time.Second)
	}
}

func (t *Tart) delete(name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	vms, err := t.vms()
	if err != nil {
		return err
	}
	vm, found := vms[name]
	if !found {
		return nil
	}
	if vm.Running {
		if _, err := t.tart(0, "stop", name, "--timeout", "0"); err != nil {
			return err
		}
	}
	_, err = t.tart(0, "delete", name)
	return err
}

// --- bases ---------------------------------------------------------------------------

// BuildBase builds ubuntu-arm64 or macos-arm64.
func (t *Tart) BuildBase(baseID, name string, bake Bake) (Record, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(t.work, 0o755); err != nil {
		return nil, err
	}
	var record Record
	var err error
	switch baseID {
	case "ubuntu-arm64":
		record, err = t.buildUbuntu(name, bake)
	case "macos-arm64":
		record, err = t.buildMacOS(name, bake)
	default:
		err = errors.New("Tart does not build " + baseID)
	}
	os.RemoveAll(t.work)
	if err != nil {
		if deleteErr := t.delete(name); deleteErr != nil {
			logWarn("%s was not deleted: %v", name, deleteErr)
		}
		return nil, err
	}
	// Old image layers would fill the disk over a few refreshes; the base is
	// a full VM and does not need them.
	if _, err := t.tart(30*time.Minute, "prune", "--entries", "caches", "--space-budget", "0"); err != nil {
		return nil, err
	}
	record["name"], record["os"] = name, Bases[baseID].OS
	return record, nil
}

func (t *Tart) buildUbuntu(name string, bake Bake) (Record, error) {
	image, source, err := ubuntuImage(t.cache, "arm64")
	if err != nil {
		return nil, err
	}
	raw := filepath.Join(t.work, "disk.img")
	logInfo("Converting the Ubuntu cloud image to a Tart disk")
	qemuImg, err := tool("qemu-img")
	if err != nil {
		return nil, err
	}
	convert := exec.Command(qemuImg, "convert", "-p", "-f", "qcow2", "-O", "raw", image, raw)
	convert.Stdout, convert.Stderr = os.Stderr, os.Stderr
	if err := convert.Run(); err != nil {
		return nil, fmt.Errorf("qemu-img convert: %w", err)
	}
	if _, err := t.tart(0, "create", "--linux", name); err != nil {
		return nil, err
	}
	if _, err := t.tart(30*time.Minute, "set", name, "--disk", raw, "--disk-size", "64", "--cpu", strconv.Itoa(t.cpus),
		"--memory", strconv.Itoa(t.memoryMiB)); err != nil {
		return nil, err
	}
	os.Remove(raw)
	seed, err := linuxSeed(filepath.Join(t.work, "seed.iso"), name, bake)
	if err != nil {
		return nil, err
	}
	serial, err := vmLogPath(t.root, name)
	if err != nil {
		return nil, err
	}
	process, err := t.run(name, []string{seed}, serial)
	if err != nil {
		return nil, err
	}
	if err := t.wait(process, name, 2*3600); err != nil {
		process.kill()
		return nil, err
	}
	t.joinSerial(name)
	data, _ := os.ReadFile(serial)
	if err := requireBaseReady(strings.ToValidUTF8(string(data), "\uFFFD"), name, serial); err != nil {
		return nil, err
	}
	return source, nil
}

// macosSourceOf is macosSource; tests replace it.
var macosSourceOf = macosSource

func (t *Tart) buildMacOS(name string, bake Bake) (record Record, err error) {
	source, err := macosSourceOf()
	if err != nil {
		return nil, err
	}
	pinned := strings.TrimSuffix(str(source, "source"), ":latest") + "@" + str(source, "source_digest")
	logInfo("Cloning the macOS Xcode image %s", pinned)
	if err := t.tartShown(6*time.Hour, "clone", pinned, name); err != nil {
		return nil, err
	}
	if _, err := t.tart(0, "set", name, "--cpu", strconv.Itoa(t.cpus), "--memory", strconv.Itoa(t.memoryMiB)); err != nil {
		return nil, err
	}
	process, err := t.run(name, nil, "")
	if err != nil {
		return nil, err
	}
	defer func() {
		if process.running() {
			t.tart(0, "stop", name, "--timeout", "0")
			process.wait(2 * time.Minute)
		}
	}()
	if err := t.waitForAgent(name); err != nil {
		return nil, err
	}
	if _, err := t.exec(name, nil, false, "mkdir", "-p", guestStage); err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	for _, script := range GuestFiles["macos"] {
		data, err := guestFile(script)
		if err != nil {
			return nil, err
		}
		files[script] = data
	}
	for file, data := range bake.files() {
		files[file] = data
	}
	for _, file := range sortedKeys(files) {
		if _, err := t.exec(name, files[file], false, "sh", "-c", fmt.Sprintf(`cat > "%s/%s"`, guestStage, file)); err != nil {
			return nil, err
		}
	}
	logPath, _ := vmLogPath(t.root, name)
	logInfo("Preparing the macOS guest %s; log: %s", name, logPath)
	text, err := t.exec(name, nil, true, "sudo", "bash", guestStage+"/macos-base.sh")
	if err != nil {
		return nil, err
	}
	if err := requireBaseReady(text, name, logPath); err != nil {
		return nil, err
	}
	// The root provisioning script schedules shutdown before reporting
	// readiness. Wait for the guest to power off cleanly.
	if err := t.wait(process, name, 600); err != nil {
		return nil, err
	}
	if code := process.exitCode(); code != 0 {
		return nil, fmt.Errorf("%s: Tart exited with %d; see %s", name, code, filepath.Join(t.logs, name+".tart.log"))
	}
	return source, nil
}

// BaseOK reports whether the base VM is there.
func (t *Tart) BaseOK(record Record) (bool, error) {
	vms, err := t.vms()
	if err != nil {
		return false, err
	}
	_, found := vms[str(record, "name")]
	return found, nil
}

// DeleteBase deletes a base VM.
func (t *Tart) DeleteBase(record Record) error { return t.delete(str(record, "name")) }

// DiscardBase deletes what an unfinished build left.
func (t *Tart) DiscardBase(name string) error {
	err := t.delete(name)
	os.RemoveAll(t.work)
	return err
}

// --- jobs ----------------------------------------------------------------------------

func (t *Tart) jobFolder(name string) string { return filepath.Join(t.root, "tart-jobs", name) }

// StartJob starts a clone of a base with a job disc.
func (t *Tart) StartJob(record Record, name, job string) error {
	if err := checkName(name); err != nil {
		return err
	}
	if _, err := t.tart(30*time.Minute, "clone", str(record, "name"), name); err != nil {
		return err
	}
	folder := t.jobFolder(name)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return err
	}
	disc, err := jobDisc(filepath.Join(folder, "job.iso"), job)
	if err != nil {
		return err
	}
	serial, err := vmLogPath(t.root, name)
	if err != nil {
		return err
	}
	process, err := t.run(name, []string{disc}, serial)
	if err != nil {
		return err
	}
	t.mu.Lock()
	t.jobs[name] = process
	t.mu.Unlock()
	return nil
}

// JobRunning reports whether a job VM still runs.
func (t *Tart) JobRunning(name string) (bool, error) {
	t.mu.Lock()
	process := t.jobs[name]
	t.mu.Unlock()
	if process != nil {
		// The child is alive during startup, before Tart reports Running.
		return process.running(), nil
	}
	vms, err := t.vms()
	if err != nil {
		return false, err
	}
	return vms[name].Running, nil
}

// VMExists reports whether a job VM or its folder is there.
func (t *Tart) VMExists(name string) (bool, error) {
	vms, err := t.vms()
	if err != nil {
		return false, err
	}
	_, found := vms[name]
	return found || exists(t.jobFolder(name)), nil
}

// Discard deletes a job VM.
func (t *Tart) Discard(name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	err := t.delete(name)
	t.mu.Lock()
	process := t.jobs[name]
	delete(t.jobs, name)
	t.mu.Unlock()
	if process != nil {
		process.terminate()
		process.wait(time.Minute)
	}
	t.joinSerial(name)
	os.RemoveAll(t.jobFolder(name))
	return err
}
