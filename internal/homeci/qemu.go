package homeci

// QEMU on the Mac: the Windows 11 ARM64 base.
//
// Virtualization.framework, which Tart uses, does not run Windows, so this
// base runs in QEMU on Apple's hypervisor. A base is a raw system disk and its
// UEFI variables. A job VM boots APFS clones of both with the job disc
// attached, runs one job and shuts down; the controller then deletes the
// clones. Like the Tart VMs, each VM reaches the network through Softnet, so
// it reaches the internet and nothing on the home network (README.md,
// Security).
//
// Windows has its own drivers for what QEMU shows it here: the system disk is
// NVMe and the discs are USB CD drives. The network adapter is virtio, whose
// driver comes from the virtio-win disc and is on the seed disc. The base and
// job agents write status to a 1 MiB raw USB disk, which the host reads,
// because Windows on ARM has no serial port driver for QEMU's.

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// virtioWin is the virtio-win release Lima's Windows 11 template uses on ARM64.
const (
	virtioWin = "https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/archive-virtio/" +
		"virtio-win-0.1.271-1/virtio-win-0.1.271.iso"
	virtioWinSHA256 = "bbe6166ad86a490caefad438fef8aa494926cb0a1b37fa1212925cfd81656429"
	netKVM          = "NetKVM/w11/ARM64"
	statusBytes     = 1 << 20
	vncDisplay      = 1
	qemuDiskBytes   = 128 * GiB
)

// qemuFirmware is QEMU's UEFI code and empty variable store, from QEMU's own
// install.
func qemuFirmware() (string, string, error) {
	qemu, err := tool("qemu-system-aarch64")
	if err != nil {
		return "", "", err
	}
	if resolved, err := filepath.EvalSymlinks(qemu); err == nil {
		qemu = resolved
	}
	share := filepath.Join(filepath.Dir(filepath.Dir(qemu)), "share", "qemu")
	descriptor := filepath.Join(share, "firmware", "60-edk2-aarch64.json")
	fail := func(err error) (string, string, error) {
		return "", "", fmt.Errorf("cannot read QEMU's ARM64 UEFI firmware descriptor %s: %w", descriptor, err)
	}
	data, err := os.ReadFile(descriptor)
	if err != nil {
		return fail(err)
	}
	type image struct {
		Filename string `json:"filename"`
		Format   string `json:"format"`
	}
	var parsed struct {
		Mapping *struct {
			Device     string `json:"device"`
			Executable *image `json:"executable"`
			Template   *image `json:"nvram-template"`
		} `json:"mapping"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return fail(err)
	}
	if parsed.Mapping == nil || parsed.Mapping.Device != "flash" {
		return fail(errors.New("expected flash firmware"))
	}
	find := func(key string, entry *image) (string, error) {
		if entry == nil {
			return "", fmt.Errorf("no %s", key)
		}
		if entry.Format != "raw" {
			return "", fmt.Errorf("%s is not raw firmware", key)
		}
		file := strings.ReplaceAll(entry.Filename, "@DATADIR@", share)
		if !filepath.IsAbs(file) {
			file = filepath.Join(share, file)
		}
		if resolved, err := filepath.EvalSymlinks(file); err == nil {
			file = resolved
		}
		if info, err := os.Stat(file); err != nil || !info.Mode().IsRegular() {
			return "", fmt.Errorf("QEMU's UEFI firmware is missing: %s", file)
		}
		return file, nil
	}
	code, err := find("executable", parsed.Mapping.Executable)
	if err != nil {
		return fail(err)
	}
	variables, err := find("nvram-template", parsed.Mapping.Template)
	if err != nil {
		return fail(err)
	}
	return code, variables, nil
}

// macAddress is a random unicast, locally administered address; Softnet
// admits only this one.
func macAddress() string {
	b := make([]byte, 6)
	rand.Read(b)
	b[0] = b[0]&0xFC | 0x02
	parts := make([]string, 6)
	for i, value := range b {
		parts[i] = fmt.Sprintf("%02x", value)
	}
	return strings.Join(parts, ":")
}

func qemuCommand(name, folder, code string, cpus, memoryMiB int, mac string, netFD int, cds []string, status string,
	showScreen bool) []string {
	args := []string{
		"qemu-system-aarch64", "-name", name, "-nodefaults", "-no-user-config",
		"-machine", "virt", "-accel", "hvf", "-cpu", "host", "-smp", strconv.Itoa(cpus), "-m", strconv.Itoa(memoryMiB),
		"-drive", "if=pflash,format=raw,readonly=on,file=" + code,
		"-drive", "if=pflash,format=raw,file=" + filepath.Join(folder, "vars.fd"),
		"-drive", "if=none,id=system,format=raw,discard=unmap,file=" + filepath.Join(folder, "disk.raw"),
		"-device", "nvme,drive=system,serial=homeci-system,bootindex=0",
		"-device", "qemu-xhci,id=usb", "-device", "usb-kbd,bus=usb.0", "-device", "ramfb",
		"-netdev", fmt.Sprintf("dgram,id=net,local.type=fd,local.str=%d", netFD),
		"-device", "virtio-net-pci,netdev=net,mac=" + mac,
		"-display", "none", "-monitor", "none", "-serial", "none",
	}
	for index, cd := range cds {
		args = append(args, "-drive", fmt.Sprintf("if=none,id=cd%d,format=raw,media=cdrom,readonly=on,file=%s", index, cd),
			"-device", fmt.Sprintf("usb-storage,bus=usb.0,drive=cd%d", index))
	}
	if status != "" {
		args = append(args, "-drive", "if=none,id=status,format=raw,file="+status,
			"-device", "usb-storage,bus=usb.0,drive=status")
	}
	if showScreen {
		// Only a base build gets a VNC screen; job code must not expose one.
		args = append(args, "-vnc", fmt.Sprintf("127.0.0.1:%d", vncDisplay))
	}
	return args
}

// mounted mounts a disc image read-only at mount for use, then removes it.
func mounted(image, mount string, use func(string) error) error {
	if err := os.MkdirAll(mount, 0o755); err != nil {
		return err
	}
	if _, err := runTool(10*time.Minute, nil, nil, "hdiutil", "attach", "-readonly", "-nobrowse", "-mountpoint", mount, image); err != nil {
		return err
	}
	err := use(mount)
	if _, detachErr := runTool(10*time.Minute, nil, nil, "hdiutil", "detach", mount); err == nil {
		err = detachErr
	}
	os.Remove(mount)
	return err
}

// cpuSeconds is a process's total CPU time; ps shows it as [dd-][hh:]mm:ss[.ss].
func cpuSeconds(pid int) (float64, bool) {
	output, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "time=").Output()
	if err != nil {
		return 0, false
	}
	return parseCPUTime(strings.TrimSpace(string(output)))
}

func parseCPUTime(text string) (float64, bool) {
	days, clock := "", text
	if at := strings.LastIndex(text, "-"); at >= 0 {
		days, clock = text[:at], text[at+1:]
	}
	if clock == "" {
		return 0, false
	}
	seconds := 0.0
	for _, part := range strings.Split(clock, ":") {
		value, err := strconv.ParseFloat(part, 64)
		if err != nil {
			return 0, false
		}
		seconds = seconds*60 + value
	}
	if days != "" {
		count, err := strconv.Atoi(days)
		if err != nil {
			return 0, false
		}
		seconds += 86400 * float64(count)
	}
	return seconds, true
}

// cpuShare is a process's share of this host's CPU since the previous
// reading, in percent, which is how Hyper-V reports a VM's CPU on the PC.
type cpuShare struct {
	pid     int
	cpus    int
	read    func(int) (float64, bool)
	clock   func() float64
	last    bool
	seconds float64
	at      float64
}

func newCPUShare(pid int) *cpuShare {
	return &cpuShare{pid: pid, cpus: runtime.NumCPU(), read: cpuSeconds, clock: monotonic}
}

// percent is -1 when there is no earlier reading to compare.
func (c *cpuShare) percent() float64 {
	seconds, ok := c.read(c.pid)
	now := c.clock()
	previous, before, had := c.seconds, c.at, c.last
	c.last, c.seconds, c.at = ok, seconds, now
	if !ok || !had || now <= before {
		return -1
	}
	return 100 * (seconds - previous) / (now - before) / float64(c.cpus)
}

// qemuStatusText: the guest writes its status lines from sector 0, padded
// with zeros.
func qemuStatusText(file string) string {
	data, _ := os.ReadFile(file)
	if at := bytes.IndexByte(data, 0); at >= 0 {
		data = data[:at]
	}
	return strings.ToValidUTF8(string(data), "\uFFFD")
}

// Qemu is the backend of the Mac's Windows VMs.
type Qemu struct {
	root, basesDir, jobsDir, cache, logs string
	cpus, memoryMiB                      int
	productKey                           string

	mu        sync.Mutex
	processes map[string][]*started
}

// NewQemu makes the backend, with the settings' "qemu" section.
func NewQemu(root string, settings Record) *Qemu {
	key := str(settings, "windows_product_key")
	if key == "" {
		key = genericProKey
	}
	return &Qemu{root: root, basesDir: filepath.Join(root, "qemu", "bases"), jobsDir: filepath.Join(root, "qemu", "jobs"),
		cache: filepath.Join(root, "cache"), logs: filepath.Join(root, "logs"), cpus: settingInt(settings, "cpus", 4),
		memoryMiB: settingInt(settings, "memory_gib", 8) * 1024, productKey: key, processes: map[string][]*started{}}
}

// --- VM plumbing -------------------------------------------------------------------

// start starts Softnet and QEMU in their own sessions, so they outlive a
// controller restart.
func (q *Qemu) start(name, folder string, cds []string, status string, showScreen bool) (*started, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	code, _, err := qemuFirmware()
	if err != nil {
		return nil, err
	}
	softnetPath, err := tool("softnet")
	if err != nil {
		return nil, err
	}
	qemuPath, err := tool("qemu-system-aarch64")
	if err != nil {
		return nil, err
	}
	mac := macAddress()
	vmEnd, netEnd, err := datagramPair()
	if err != nil {
		return nil, err
	}
	defer vmEnd.Close()
	defer netEnd.Close()
	if err := os.MkdirAll(q.logs, 0o755); err != nil {
		return nil, err
	}
	out, err := os.OpenFile(filepath.Join(q.logs, name+".qemu.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	defer out.Close()
	softnetCmd := exec.Command(softnetPath, "--vm-fd", "0", "--vm-mac-address", mac)
	softnetCmd.Stdin, softnetCmd.Stdout, softnetCmd.Stderr = netEnd, out, out
	detach(softnetCmd)
	softnet, err := startProcess(softnetCmd)
	if err != nil {
		return nil, err
	}
	// The child gets the VM's end as its first extra file, descriptor 3.
	args := qemuCommand(name, folder, code, q.cpus, q.memoryMiB, mac, 3, cds, status, showScreen)
	qemuCmd := exec.Command(qemuPath, args[1:]...)
	qemuCmd.ExtraFiles = []*os.File{vmEnd}
	qemuCmd.Stdout, qemuCmd.Stderr = out, out
	detach(qemuCmd)
	qemu, err := startProcess(qemuCmd)
	if err != nil {
		softnet.kill()
		return nil, err
	}
	pids, _ := json.Marshal(map[string]int{"qemu": qemu.pid(), "softnet": softnet.pid()})
	if err := os.WriteFile(filepath.Join(folder, "pids.json"), pids, 0o644); err != nil {
		return nil, err
	}
	q.mu.Lock()
	q.processes[name] = []*started{qemu, softnet}
	q.mu.Unlock()
	return qemu, nil
}

// alive: a pid can be reused; the process must still be the one started here.
func processAlive(pid int, mark string) bool {
	output, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "command=").Output()
	return err == nil && strings.Contains(string(output), mark)
}

func (q *Qemu) pids(folder string) map[string]int {
	pids := map[string]int{}
	if _, err := loadJSON(filepath.Join(folder, "pids.json"), &pids); err != nil || pids == nil {
		return map[string]int{}
	}
	return pids
}

func (q *Qemu) running(name, folder string) bool {
	q.mu.Lock()
	processes := q.processes[name]
	q.mu.Unlock()
	if len(processes) > 0 {
		return processes[0].running()
	}
	pid := q.pids(folder)["qemu"]
	return pid != 0 && processAlive(pid, name)
}

func (q *Qemu) stop(name, folder string) {
	marks := map[string]string{"qemu": name, "softnet": "softnet"}
	for role, pid := range q.pids(folder) {
		mark, ok := marks[role]
		if !ok {
			mark = name
		}
		if processAlive(pid, mark) {
			if process, err := os.FindProcess(pid); err == nil {
				process.Kill()
			}
		}
	}
	q.mu.Lock()
	processes := q.processes[name]
	delete(q.processes, name)
	q.mu.Unlock()
	for _, process := range processes {
		process.kill()
		process.wait(time.Minute)
	}
}

func statusDisk(folder string) (string, error) {
	file := filepath.Join(folder, "status.raw")
	out, err := os.Create(file)
	if err != nil {
		return "", err
	}
	defer out.Close()
	return file, out.Truncate(statusBytes)
}

func (q *Qemu) captureStatus(name, folder string) string {
	status := filepath.Join(folder, "status.raw")
	text := qemuStatusText(status)
	if exists(status) {
		logPath, err := vmLogPath(q.root, name)
		if err != nil {
			return text
		}
		os.MkdirAll(filepath.Dir(logPath), 0o755)
		// A status disk holds a snapshot of the same log that serial backends
		// append to. Preserve the snapshot outside the VM.
		if current, _ := os.ReadFile(logPath); text != "" && string(current) != text {
			os.WriteFile(logPath, []byte(text), 0o644)
		}
	}
	return text
}

// --- bases -------------------------------------------------------------------------

// BuildBase builds windows-arm64.
func (q *Qemu) BuildBase(baseID, name string, bake Bake) (Record, error) {
	if baseID != "windows-arm64" {
		return nil, errors.New("QEMU does not build " + baseID)
	}
	if err := checkName(name); err != nil {
		return nil, err
	}
	folder := filepath.Join(q.basesDir, name)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return nil, err
	}
	record, err := q.buildWindows(name, folder, bake)
	if err != nil {
		q.stop(name, folder)
		q.captureStatus(name, folder)
		os.RemoveAll(folder)
		return nil, err
	}
	for _, part := range []string{"disk.raw", "vars.fd"} {
		if err := os.Chmod(filepath.Join(folder, part), 0o400); err != nil {
			return nil, err
		}
	}
	record["name"], record["folder"], record["os"] = name, folder, Bases[baseID].OS
	return record, nil
}

func copyFile(source, dest string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func (q *Qemu) buildWindows(name, folder string, bake Bake) (Record, error) {
	_, variables, err := qemuFirmware()
	if err != nil {
		return nil, err
	}
	iso, sha, err := acquireWindowsISO(filepath.Join(q.root, "iso"), "arm64")
	if err != nil {
		return nil, err
	}
	var images [2][]byte
	err = mounted(iso, filepath.Join(folder, "windows-iso"), func(mount string) error {
		for i, image := range windowsBootImages {
			data, err := os.ReadFile(filepath.Join(mount, filepath.FromSlash(image)))
			if err != nil {
				return err
			}
			images[i] = data
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	installer, err := noPromptISO(iso, filepath.Join(folder, "windows-install.iso"), images[0], images[1])
	if err != nil {
		return nil, err
	}
	virtio, err := download(virtioWin, filepath.Join(q.cache, path.Base(virtioWin)), virtioWinSHA256)
	if err != nil {
		return nil, err
	}
	if err := copyFile(variables, filepath.Join(folder, "vars.fd")); err != nil {
		return nil, err
	}
	disk, err := os.Create(filepath.Join(folder, "disk.raw"))
	if err != nil {
		return nil, err
	}
	err = disk.Truncate(qemuDiskBytes)
	if closeErr := disk.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	status, err := statusDisk(folder)
	if err != nil {
		return nil, err
	}
	drivers, err := q.netKVM(virtio, folder)
	if err != nil {
		return nil, err
	}
	files, err := windowsSeed("arm64", windowsPassword(), q.productKey, bake, true, drivers)
	if err != nil {
		return nil, err
	}
	seed, err := writeISO(filepath.Join(folder, "seed.iso"), "HOMECISEED", files)
	if err != nil {
		return nil, err
	}
	qemu, err := q.start(name, folder, []string{installer, seed}, status, true)
	if err != nil {
		return nil, err
	}
	logInfo("Windows Setup runs in %s; a VNC viewer at 127.0.0.1:%d shows it", name, 5900+vncDisplay)
	logPath, err := vmLogPath(q.root, name)
	if err != nil {
		return nil, err
	}
	progress := newBuildProgress(name, logPath, 12*3600, nil)
	cpu := newCPUShare(qemu.pid())
	for qemu.running() {
		q.captureStatus(name, folder)
		if err := progress.check("", allocatedBytes(filepath.Join(folder, "disk.raw")), cpu.percent()); err != nil {
			return nil, err
		}
		qemu.wait(30 * time.Second)
	}
	q.stop(name, folder)
	text := q.captureStatus(name, folder)
	for _, part := range []string{"windows-install.iso", "seed.iso", "status.raw", "pids.json"} {
		os.Remove(filepath.Join(folder, part))
	}
	if err := requireBaseReady(text, name, logPath); err != nil {
		return nil, err
	}
	return Record{"iso_sha256": sha, "virtio_win": virtioWin}, nil
}

func (q *Qemu) netKVM(virtio, folder string) (map[string][]byte, error) {
	drivers := map[string][]byte{}
	err := mounted(virtio, filepath.Join(folder, "virtio-win"), func(mount string) error {
		directory := filepath.Join(mount, filepath.FromSlash(netKVM))
		entries, err := os.ReadDir(directory)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if entry.Type().IsRegular() {
				data, err := os.ReadFile(filepath.Join(directory, entry.Name()))
				if err != nil {
					return err
				}
				drivers[entry.Name()] = data
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for name := range drivers {
		if strings.HasSuffix(strings.ToLower(name), ".inf") {
			return drivers, nil
		}
	}
	return nil, fmt.Errorf("virtio-win has no driver in %s", netKVM)
}

// BaseOK reports whether the base's disk and variables are there.
func (q *Qemu) BaseOK(record Record) (bool, error) {
	folder := str(record, "folder")
	for _, part := range []string{"disk.raw", "vars.fd"} {
		if info, err := os.Stat(filepath.Join(folder, part)); err != nil || !info.Mode().IsRegular() {
			return false, nil
		}
	}
	return true, nil
}

// DeleteBase deletes a base's folder.
func (q *Qemu) DeleteBase(record Record) error {
	folder := str(record, "folder")
	if folder == "" || !exists(folder) {
		return nil
	}
	// A published base's parts are read-only, which does not stop their
	// deletion from a writable folder.
	return os.RemoveAll(folder)
}

// DiscardBase deletes what an unfinished build left.
func (q *Qemu) DiscardBase(name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	folder := filepath.Join(q.basesDir, name)
	q.stop(name, folder)
	q.captureStatus(name, folder)
	if mount := filepath.Join(folder, "virtio-win"); exists(mount) {
		exec.Command("hdiutil", "detach", mount).Run()
	}
	return q.DeleteBase(Record{"folder": folder})
}

// --- jobs --------------------------------------------------------------------------

// StartJob starts a job VM on APFS clones of a base's disk and variables.
func (q *Qemu) StartJob(record Record, name, job string) error {
	if err := checkName(name); err != nil {
		return err
	}
	folder := filepath.Join(q.jobsDir, name)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return err
	}
	base := str(record, "folder")
	for _, part := range []string{"disk.raw", "vars.fd"} {
		// An APFS clone: instant, and it shares the base's blocks.
		if _, err := runTool(30*time.Minute, nil, nil, "cp", "-c", filepath.Join(base, part), filepath.Join(folder, part)); err != nil {
			return err
		}
		if err := os.Chmod(filepath.Join(folder, part), 0o600); err != nil {
			return err
		}
	}
	status, err := statusDisk(folder)
	if err != nil {
		return err
	}
	disc, err := jobDisc(filepath.Join(folder, "job.iso"), job)
	if err != nil {
		return err
	}
	_, err = q.start(name, folder, []string{disc}, status, false)
	return err
}

// JobRunning reports whether a job VM still runs.
func (q *Qemu) JobRunning(name string) (bool, error) {
	folder := filepath.Join(q.jobsDir, name)
	q.captureStatus(name, folder)
	return q.running(name, folder), nil
}

// VMExists reports whether a job VM's folder is there.
func (q *Qemu) VMExists(name string) (bool, error) {
	return exists(filepath.Join(q.jobsDir, name)), nil
}

// Discard stops a job VM and deletes its folder.
func (q *Qemu) Discard(name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	folder := filepath.Join(q.jobsDir, name)
	q.stop(name, folder)
	q.captureStatus(name, folder)
	return os.RemoveAll(folder)
}
