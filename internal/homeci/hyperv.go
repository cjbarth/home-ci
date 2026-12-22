package homeci

// Hyper-V on the Windows PC: the Ubuntu x64 and Windows 11 x64 bases.
//
// A base is a read-only VHDX. A job VM boots a differencing disk on top of it
// with a job disc attached, runs one job and powers itself off; the
// controller then deletes the VM and the disk. The guests write status lines
// that start with "HOMECI " to COM1, which Hyper-V connects to a named pipe
// here.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const hypervSwitch = "Default Switch"

// blockedRanges is the outbound traffic a job VM may not send: the home
// network, link-local and carrier-grade NAT. DNS and DHCP to the Hyper-V
// gateway stay open.
var blockedRanges = []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16",
	"100.64.0.0/10", "fc00::/7", "fe80::/10"}

// convertVHD: Hyper-V makes the VHDX itself from the fixed VHD of qcow2.go,
// and grows it.
const convertVHD = `
Convert-VHD -Path $p.source -DestinationPath $p.disk -VHDType Dynamic
Resize-VHD -Path $p.disk -SizeBytes 64GB
`

const createVM = `
$vm = New-VM -Name $p.name -Generation 2 -MemoryStartupBytes ([int64]$p.memory) -VHDPath $p.disk -SwitchName $p.switch -Path $p.dir
Set-VM -VM $vm -AutomaticCheckpointsEnabled $false -CheckpointType Disabled -AutomaticStartAction Nothing -AutomaticStopAction TurnOff
Set-VMMemory -VM $vm -DynamicMemoryEnabled $false
Set-VMProcessor -VM $vm -Count ([int]$p.cpus)
Set-VMFirmware -VM $vm -EnableSecureBoot On -SecureBootTemplate $p.template
foreach ($iso in @($p.isos)) { Add-VMDvdDrive -VM $vm -Path $iso }
if ($p.install_dvd) {
    $systemDisk = Get-VMHardDiskDrive -VM $vm
    $installer = Get-VMDvdDrive -VM $vm | Where-Object Path -eq $p.install_dvd
    # The empty disk falls through to the installer; subsequent boots use Windows.
    Set-VMFirmware -VM $vm -BootOrder $systemDisk, $installer
}
Set-VMComPort -VM $vm -Number 1 -Path $p.pipe
if ($p.tpm) { Set-VMKeyProtector -VM $vm -NewLocalKeyProtector; Enable-VMTPM -VM $vm }
if ($p.isolate) {
    $gateway = (Get-NetIPAddress -InterfaceAlias "vEthernet ($($p.switch))" -AddressFamily IPv4 |
        Where-Object { $_.IPAddress -notlike '169.254.*' } | Select-Object -First 1).IPAddress
    if (-not $gateway) { throw "No IPv4 address on vEthernet ($($p.switch))" }
    # Hyper-V requires distinct weights for rules in the same direction.
    # The gateway exceptions must have higher weights than all subnet denies.
    $weight = 0
    foreach ($range in @($p.blocked)) {
        $weight += 1
        Add-VMNetworkAdapterExtendedAcl -VMName $p.name -Action Deny -Direction Outbound -RemoteIPAddress $range -Weight $weight
    }
    foreach ($rule in @(@('UDP', 53), @('TCP', 53), @('UDP', 67))) {
        $weight += 1
        Add-VMNetworkAdapterExtendedAcl -VMName $p.name -Action Allow -Direction Outbound -RemoteIPAddress $gateway ` + "`" + `
            -Protocol $rule[0] -RemotePort $rule[1] -Weight $weight -Stateful $true -IdleSessionTimeout 120
    }
    $applied = @(Get-VMNetworkAdapterExtendedAcl -VMName $p.name)
    if ($applied.Count -ne $weight -or (Compare-Object (1..$weight) @($applied.Weight))) {
        throw 'Hyper-V did not apply the complete network isolation rule set'
    }
}
`

// readBootImages: the install ISO's files are on UDF, so Windows mounts it to
// read them.
const readBootImages = `
$image = Get-DiskImage -ImagePath $p.iso
$mountedHere = -not $image.Attached
try {
    if ($mountedHere) { $image = Mount-DiskImage -ImagePath $p.iso -PassThru }
    $volumes = @($image | Get-Volume | Where-Object DriveLetter)
    if ($volumes.Count -ne 1) { throw 'Expected one Windows installation volume' }
    $root = "$($volumes[0].DriveLetter):\"
    foreach ($i in 0, 1) {
        [IO.File]::WriteAllBytes($p.outputs[$i], [IO.File]::ReadAllBytes((Join-Path $root $p.images[$i])))
    }
} finally {
    if ($mountedHere -and $image.Attached) {
        Dismount-DiskImage -ImagePath $p.iso | Out-Null
    }
}
`

const findVM = `
$vm = Get-VM | Where-Object { $_.Name -eq $p.name }
`

const vmState = findVM + `
if ($vm) { $vm.State.ToString() | ConvertTo-Json } else { 'Missing' | ConvertTo-Json }
`

// vmReports writes a line about a VM every $p.interval seconds until the VM
// is off or gone: its state, CPUUsage (its share of the host's CPU, as
// Hyper-V Manager shows it) and, with $p.disk, the VHDX's size on the host.
// A line that home-ci no longer reads fails the write, which ends the script.
const vmReports = `
while ($true) {
    $vm = Get-VM | Where-Object { $_.Name -eq $p.name }
    if ($vm) {
        $size = $null
        if ($p.disk) { try { $size = (Get-VHD -Path $p.disk).FileSize } catch { } }
        $line = @{ state = $vm.State.ToString(); cpu = $vm.CPUUsage; disk = $size } | ConvertTo-Json -Compress
    } else { $line = @{ state = 'Missing' } | ConvertTo-Json -Compress }
    [Console]::Out.WriteLine($line)
    [Console]::Out.Flush()
    if (-not $vm -or $vm.State.ToString() -eq 'Off') { break }
    Start-Sleep -Seconds $p.interval
}
`

// vmReportSeconds is how often a watch reports, and vmQuiet how long it may
// be silent before home-ci stops it.
const (
	vmReportSeconds = 15
	vmQuiet         = 10 * time.Minute
)

// readWindowsStatus: Windows writes its progress to C:\HomeCI\base-status.txt
// as well as COM1.
const readWindowsStatus = `
$disk = Mount-VHD -Path $p.disk -ReadOnly -Passthru
try {
    $text = ''
    foreach ($volume in ($disk | Get-Disk | Get-Partition | Get-Volume)) {
        $file = "$($volume.DriveLetter):\HomeCI\base-status.txt"
        if ($volume.DriveLetter -and (Test-Path -LiteralPath $file)) { $text = [IO.File]::ReadAllText($file); break }
    }
    # Windows PowerShell 5.1 serializes provider metadata on Get-Content
    # strings. Return an explicit object with a plain .NET string.
    ConvertTo-Json -InputObject @{text = $text} -Compress
} finally {
    Dismount-VHD -Path $p.disk | Out-Null
}
`

const removeVM = findVM + `
if ($vm) {
    if ($vm.State -ne 'Off') { Stop-VM -VM $vm -TurnOff -Force }
    Remove-VM -VM $vm -Force
}
`

// HyperV is the backend of the Windows PC.
type HyperV struct {
	root, basesDir, jobsDir, cache string
	cpus                           int
	memory                         int64
	isolate                        bool
	productKey                     string

	mu      sync.Mutex
	readers map[string]chan struct{}
	watches map[string]*vmWatch
	serial  sync.WaitGroup
	sleep   func(time.Duration)
	clock   func() float64
}

func settingInt(settings Record, key string, fallback int) int {
	if has(settings, key) {
		return int(num(settings, key))
	}
	return fallback
}

func settingBool(settings Record, key string, fallback bool) bool {
	if value, ok := settings[key].(bool); ok {
		return value
	}
	return fallback
}

// NewHyperV makes the backend, with the settings' "hyperv" section.
func NewHyperV(root string, settings Record) *HyperV {
	key := str(settings, "windows_product_key")
	if key == "" {
		key = genericProKey
	}
	return &HyperV{root: root, basesDir: filepath.Join(root, "hyperv", "bases"), jobsDir: filepath.Join(root, "hyperv", "jobs"),
		cache: filepath.Join(root, "cache"), cpus: settingInt(settings, "cpus", 4),
		memory: int64(settingInt(settings, "memory_gib", 8)) * GiB, isolate: settingBool(settings, "lan_isolation", true),
		productKey: key, readers: map[string]chan struct{}{}, watches: map[string]*vmWatch{}, sleep: time.Sleep}
}

// --- VM plumbing -------------------------------------------------------------------

func hypervPipe(name string) string { return `\\.\pipe\homeci-` + name }

// readSerial copies the VM's COM1 to its log until the VM is removed.
func (h *HyperV) readSerial(name, logPath string) {
	os.MkdirAll(filepath.Dir(logPath), 0o755)
	out, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		logWarn("The serial log of %s is not written: %v", name, err)
		return
	}
	stop := make(chan struct{})
	h.mu.Lock()
	if earlier, ok := h.readers[name]; ok {
		close(earlier)
	}
	h.readers[name] = stop
	h.mu.Unlock()
	h.serial.Add(1)
	go func() {
		defer h.serial.Done()
		defer out.Close()
		block := make([]byte, 4096)
		for {
			select {
			case <-stop:
				return
			default:
			}
			stream, err := os.Open(hypervPipe(name))
			if err != nil {
				select {
				case <-stop:
					return
				case <-time.After(500 * time.Millisecond):
				}
				continue
			}
			for {
				n, err := stream.Read(block)
				if n > 0 {
					out.Write(block[:n])
				}
				if err != nil {
					break
				}
			}
			stream.Close()
		}
	}()
}

// stopReaders stops copying the COM1 of every VM, and waits until the logs
// are closed.
func (h *HyperV) stopReaders() {
	h.mu.Lock()
	for name, stop := range h.readers {
		close(stop)
		delete(h.readers, name)
	}
	h.mu.Unlock()
	h.serial.Wait()
}

func (h *HyperV) create(name, disk, osName string, isos []string, installDVD string, tpm bool) error {
	if err := checkName(name); err != nil {
		return err
	}
	template := "MicrosoftUEFICertificateAuthority"
	if osName == "windows" {
		template = "MicrosoftWindows"
	}
	if isos == nil {
		isos = []string{}
	}
	var install any
	if installDVD != "" {
		install = installDVD
	}
	return powershell(createVM, 0, P{"name": name, "disk": disk, "dir": filepath.Join(h.jobsDir, name),
		"switch": hypervSwitch, "memory": h.memory, "cpus": h.cpus, "isos": isos, "install_dvd": install,
		"pipe": hypervPipe(name), "template": template, "tpm": tpm, "isolate": h.isolate, "blocked": blockedRanges}, nil)
}

func (h *HyperV) start(name string) error {
	logPath, err := vmLogPath(h.root, name)
	if err != nil {
		return err
	}
	h.readSerial(name, logPath)
	return powershell("Start-VM -Name $p.name", 0, P{"name": name}, nil)
}

func (h *HyperV) state(name string) (string, error) {
	var state string
	err := powershell(vmState, 0, P{"name": name}, &state)
	return state, err
}

type hypervProgress struct {
	State string   `json:"state"`
	CPU   *float64 `json:"cpu"`
	Disk  *int64   `json:"disk"`
}

func (vm hypervProgress) ended() bool { return vm.State == "Off" || vm.State == "Missing" }

// vmWatch is one PowerShell process that reports a VM's state until the VM
// is off or gone (vmReports), and the newest of its reports.
type vmWatch struct {
	reports chan hypervProgress
	stop    chan struct{}
	done    chan struct{}
	once    sync.Once
	err     error
	last    *hypervProgress
}

// watchVM starts the watch of a VM; disk, if not empty, is the disk whose
// size it reports.
func watchVM(name, disk string) *vmWatch {
	w := &vmWatch{reports: make(chan hypervProgress, 1), stop: make(chan struct{}), done: make(chan struct{})}
	params := P{"name": name, "disk": disk, "interval": vmReportSeconds}
	go func() {
		defer close(w.done)
		w.err = powershellReports(vmReports, params, vmQuiet, w.stop, func(line []byte) (bool, error) {
			var vm hypervProgress
			if err := json.Unmarshal(line, &vm); err != nil || vm.State == "" {
				return false, fmt.Errorf("unexpected Hyper-V report %q", line)
			}
			// The newest report replaces one that was not read.
			select {
			case <-w.reports:
			default:
			}
			w.reports <- vm
			return !vm.ended(), nil
		})
	}()
	return w
}

// next waits for the next report. After the VM's last report, it returns
// that again.
func (w *vmWatch) next() (hypervProgress, error) {
	select {
	case vm := <-w.reports:
		w.last = &vm
		return vm, nil
	case <-w.done:
	}
	select {
	case vm := <-w.reports:
		w.last = &vm
	default:
	}
	if w.last != nil && w.last.ended() {
		return *w.last, nil
	}
	if w.err == nil {
		w.err = errors.New("the Hyper-V watch stopped")
	}
	return hypervProgress{}, w.err
}

// latest returns the newest report: it waits only for the first.
func (w *vmWatch) latest() (hypervProgress, error) {
	if w.last == nil {
		return w.next()
	}
	select {
	case vm := <-w.reports:
		w.last = &vm
	case <-w.done:
		return w.next()
	default:
	}
	return *w.last, nil
}

// close stops the watch and waits for its process to end.
func (w *vmWatch) close() {
	w.once.Do(func() { close(w.stop) })
	<-w.done
}

func (h *HyperV) remove(name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	h.mu.Lock()
	if stop, ok := h.readers[name]; ok {
		close(stop)
		delete(h.readers, name)
	}
	watch := h.watches[name]
	delete(h.watches, name)
	h.mu.Unlock()
	if watch != nil {
		watch.close()
	}
	if err := powershell(removeVM, 0, P{"name": name}, nil); err != nil {
		return err
	}
	folder := filepath.Join(h.jobsDir, name)
	// Hyper-V can hold the disk for a moment after it removes the VM.
	for range 15 {
		if _, err := os.Stat(folder); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err := os.RemoveAll(folder); err == nil {
			return nil
		}
		h.sleep(2 * time.Second)
	}
	return fmt.Errorf("%s could not be deleted", folder)
}

// bootToOff boots a base candidate until it powers itself off, and returns
// its serial log.
func (h *HyperV) bootToOff(name, disk, osName string, isos []string, timeout int, installDVD string, tpm bool) (string, error) {
	logPath, err := vmLogPath(h.root, name)
	if err != nil {
		return "", err
	}
	run := func() error {
		logInfo("Creating and starting Hyper-V VM %s; log: %s", name, logPath)
		if err := h.create(name, disk, osName, isos, installDVD, tpm); err != nil {
			return err
		}
		if err := h.start(name); err != nil {
			return err
		}
		progress := newBuildProgress(name, logPath, timeout, h.clock)
		watch := watchVM(name, disk)
		defer watch.close()
		for {
			vm, err := watch.next()
			if err != nil {
				return err
			}
			if vm.State == "Off" {
				return nil
			}
			if vm.State == "Missing" {
				return fmt.Errorf("%s disappeared; see %s", name, logPath)
			}
			diskBytes, cpu := int64(-1), -1.0
			if vm.Disk != nil {
				diskBytes = *vm.Disk
			}
			if vm.CPU != nil {
				cpu = *vm.CPU
			}
			if err := progress.check(vm.State, diskBytes, cpu); err != nil {
				return err
			}
		}
	}
	err = run()
	if removeErr := h.remove(name); err == nil {
		err = removeErr
	}
	if err != nil {
		return "", err
	}
	data, _ := os.ReadFile(logPath)
	text := strings.ToValidUTF8(string(data), "\uFFFD")
	if osName == "windows" && baseTerminalStatus(text) == "" {
		// COM1 normally carries the result. Mount the stopped guest's disk
		// only if the serial reader missed the terminal status.
		for attempt := 1; ; attempt++ {
			var result struct {
				Text *string `json:"text"`
			}
			err := powershell(readWindowsStatus, 2*time.Minute, P{"disk": disk}, &result)
			if err == nil && result.Text == nil {
				err = errors.New("unexpected Windows base status response")
			}
			if err == nil {
				status := strings.ReplaceAll(*result.Text, "\r\n", "\n")
				if f, openErr := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); openErr == nil {
					f.WriteString("\n" + status + "\n")
					f.Close()
				}
				text += "\n" + *result.Text
				break
			}
			logWarn("Could not read Windows base status (attempt %d/3): %v", attempt, err)
			if attempt == 3 {
				return "", fmt.Errorf("cannot verify %s; see %s: %w", name, logPath, err)
			}
			h.sleep(5 * time.Second)
		}
	}
	return text, requireBaseReady(text, name, logPath)
}

// --- bases -------------------------------------------------------------------------

// BuildBase builds ubuntu-x64 or windows-x64.
func (h *HyperV) BuildBase(baseID, name string, bake Bake) (Record, error) {
	if err := os.MkdirAll(h.basesDir, 0o755); err != nil {
		return nil, err
	}
	disk := filepath.Join(h.basesDir, name+".vhdx")
	var record Record
	var err error
	switch baseID {
	case "ubuntu-x64":
		record, err = h.buildUbuntu(name, disk, bake)
	case "windows-x64":
		record, err = h.buildWindows(name, disk, bake)
	default:
		err = errors.New("Hyper-V does not build " + baseID)
	}
	if err != nil {
		os.Remove(disk)
		return nil, err
	}
	if err := os.Chmod(disk, 0o444); err != nil {
		return nil, err
	}
	record["name"], record["vhd"], record["os"] = name, disk, Bases[baseID].OS
	return record, nil
}

func (h *HyperV) buildUbuntu(name, disk string, bake Bake) (Record, error) {
	image, source, err := ubuntuImage(h.cache, "amd64")
	if err != nil {
		return nil, err
	}
	logInfo("Converting the Ubuntu cloud image to VHDX")
	fixed := strings.TrimSuffix(disk, filepath.Ext(disk)) + ".vhd"
	_, err = qcowToVHD(image, fixed)
	if err == nil {
		err = powershell(convertVHD, 0, P{"source": fixed, "disk": disk}, nil)
	}
	os.Remove(fixed)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(h.jobsDir, 0o755); err != nil {
		return nil, err
	}
	seed, err := linuxSeed(filepath.Join(h.jobsDir, name+"-seed.iso"), name, bake)
	if err != nil {
		return nil, err
	}
	defer os.Remove(seed)
	if _, err := h.bootToOff(name, disk, "linux", []string{seed}, 2*3600, "", false); err != nil {
		return nil, err
	}
	return source, nil
}

func (h *HyperV) bootImages(iso string) ([]byte, []byte, error) {
	if err := os.MkdirAll(h.jobsDir, 0o755); err != nil {
		return nil, nil, err
	}
	folder, err := os.MkdirTemp(h.jobsDir, "boot-")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(folder)
	outputs := []string{filepath.Join(folder, path.Base(windowsBootImages[0])), filepath.Join(folder, path.Base(windowsBootImages[1]))}
	if err := powershell(readBootImages, 0, P{"iso": iso, "images": windowsBootImages[:], "outputs": outputs}, nil); err != nil {
		return nil, nil, err
	}
	efisys, err := os.ReadFile(outputs[0])
	if err != nil {
		return nil, nil, err
	}
	noprompt, err := os.ReadFile(outputs[1])
	return efisys, noprompt, err
}

func (h *HyperV) buildWindows(name, disk string, bake Bake) (Record, error) {
	iso, sha, err := acquireWindowsISO(filepath.Join(h.root, "iso"), "x64")
	if err != nil {
		return nil, err
	}
	efisys, noprompt, err := h.bootImages(iso)
	if err != nil {
		return nil, err
	}
	installer, err := noPromptISO(iso, filepath.Join(h.jobsDir, name, "windows-install.iso"), efisys, noprompt)
	if err != nil {
		return nil, err
	}
	if err := powershell("New-VHD -Path $p.disk -SizeBytes 128GB -Dynamic | Out-Null", 0, P{"disk": disk}, nil); err != nil {
		return nil, err
	}
	files, err := windowsSeed("amd64", windowsPassword(), h.productKey, bake, true, nil)
	if err != nil {
		return nil, err
	}
	seed, err := writeISO(filepath.Join(h.jobsDir, name+"-seed.iso"), "HOMECISEED", files)
	if err != nil {
		return nil, err
	}
	defer os.Remove(seed)
	if _, err := h.bootToOff(name, disk, "windows", []string{installer, seed}, 8*3600, installer, true); err != nil {
		return nil, err
	}
	return Record{"iso_sha256": sha}, nil
}

// BaseOK reports whether the base's disk is there.
func (h *HyperV) BaseOK(record Record) (bool, error) {
	info, err := os.Stat(str(record, "vhd"))
	return err == nil && info.Mode().IsRegular(), nil
}

// DeleteBase deletes a base's disk.
func (h *HyperV) DeleteBase(record Record) error {
	disk := str(record, "vhd")
	if _, err := os.Stat(disk); err != nil {
		return nil
	}
	os.Chmod(disk, 0o644)
	return os.Remove(disk)
}

// DiscardBase deletes what an unfinished build left.
func (h *HyperV) DiscardBase(name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	if err := h.remove(name); err != nil {
		return err
	}
	if err := h.DeleteBase(Record{"vhd": filepath.Join(h.basesDir, name+".vhdx")}); err != nil {
		return err
	}
	return removeFile(filepath.Join(h.jobsDir, name+"-seed.iso"))
}

// --- jobs --------------------------------------------------------------------------

// StartJob starts a clone of a base with a job disc.
func (h *HyperV) StartJob(record Record, name, job string) error {
	jobDir := filepath.Join(h.jobsDir, name)
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		return err
	}
	disk := filepath.Join(jobDir, "disk.vhdx")
	if err := powershell("New-VHD -Path $p.disk -ParentPath $p.parent -Differencing | Out-Null", 0,
		P{"disk": disk, "parent": str(record, "vhd")}, nil); err != nil {
		return err
	}
	disc, err := jobDisc(filepath.Join(jobDir, "job.iso"), job)
	if err != nil {
		return err
	}
	if err := h.create(name, disk, str(record, "os"), []string{disc}, "", false); err != nil {
		return err
	}
	return h.start(name)
}

// JobRunning reports whether a job VM still runs.
// JobRunning reads a job VM's state from its watch, which it starts on the
// first call: one PowerShell process for the job, not one for each call.
func (h *HyperV) JobRunning(name string) (bool, error) {
	h.mu.Lock()
	watch := h.watches[name]
	if watch == nil {
		watch = watchVM(name, "")
		h.watches[name] = watch
	}
	h.mu.Unlock()
	vm, err := watch.latest()
	if err != nil {
		// The next call starts a new watch.
		h.mu.Lock()
		if h.watches[name] == watch {
			delete(h.watches, name)
		}
		h.mu.Unlock()
		return false, err
	}
	return !vm.ended(), nil
}

// VMExists reports whether a job VM or its folder is there.
func (h *HyperV) VMExists(name string) (bool, error) {
	state, err := h.state(name)
	if err != nil {
		return false, err
	}
	return state != "Missing" || exists(filepath.Join(h.jobsDir, name)), nil
}

// Discard deletes a job VM and its disk.
func (h *HyperV) Discard(name string) error { return h.remove(name) }
