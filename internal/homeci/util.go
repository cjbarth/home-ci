package homeci

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// GiB is a gibibyte.
const GiB = 1 << 30

const userAgent = "home-ci"

// --- logging -------------------------------------------------------------------

// The terminal gets sentences, wrapped at lineWidth, and a table of each
// build's progress. The log file gets one event a line (logLine), for reading
// later and for tools.
var (
	logMu     sync.Mutex
	logOutput io.Writer = os.Stderr
	logFile   *os.File
	// tableLast: the terminal's last line is a row of a progress table.
	tableLast bool
)

// logLine is a line of the log file: the time, the level and the message,
// then name=value fields, separated by tabs. No part holds a tab or a line
// break, so no value needs quotes or escapes.
func logLine(level, message string, fields ...any) string {
	parts := []string{time.Now().Format("2006-01-02T15:04:05.000Z07:00"), level, oneLine(message)}
	for i := 0; i+1 < len(fields); i += 2 {
		parts = append(parts, fmt.Sprintf("%v=%s", fields[i], oneLine(fmt.Sprint(fields[i+1]))))
	}
	return strings.Join(parts, "\t") + "\n"
}

var lineBreaks = strings.NewReplacer("\t", " ", "\r\n", " ", "\n", " ", "\r", " ")

func oneLine(text string) string { return lineBreaks.Replace(text) }

// setupLogging sends the log to stderr and, when file is set, to that file.
func setupLogging(file string) error {
	logMu.Lock()
	defer logMu.Unlock()
	if logFile != nil {
		logFile.Close()
		logFile = nil
	}
	logOutput, tableLast = os.Stderr, false
	if file == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	logFile = f
	return nil
}

var logPrefixes = map[string]string{"WARN": "Warning: ", "ERROR": "Error: "}

func logAt(level, format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	logMu.Lock()
	defer logMu.Unlock()
	io.WriteString(logOutput, wrap(logPrefixes[level]+message)+"\n")
	tableLast = false
	if logFile != nil {
		io.WriteString(logFile, logLine(level, message))
	}
}

func logInfo(format string, args ...any)  { logAt("INFO", format, args...) }
func logWarn(format string, args ...any)  { logAt("WARN", format, args...) }
func logError(format string, args ...any) { logAt("ERROR", format, args...) }

// progressColumn is where the Status column of the progress table starts.
const progressColumn = 35

// logProgress adds a row to the terminal's progress table, under a header
// when the row before it is no row of the table, and a progress event to the
// log file. diskBytes and cpuPercent are -1 when the backend cannot read them.
func logProgress(name, logPath, state, status string, elapsed, quiet float64, diskBytes int64, cpuPercent float64) {
	disk, cpu := "-", "-"
	if diskBytes >= 0 {
		disk = fmt.Sprintf("%.1f GiB", float64(diskBytes)/GiB)
	}
	if cpuPercent >= 0 {
		cpu = fmt.Sprintf("%.0f%%", cpuPercent)
	}
	shown := strings.TrimPrefix(strings.TrimPrefix(status, "HOMECI "), "base-step ")
	if shown == "" {
		shown = "waiting for guest setup status"
	}
	if !strings.EqualFold(state, "running") {
		shown = state + "; " + shown
	}
	if quiet >= 300 {
		shown += fmt.Sprintf("; no progress for %.0f min", quiet/60)
	}
	row := fmt.Sprintf("%-8s  %7s  %8s  %4s  %s", time.Now().Format("15:04:05"), clockTime(elapsed), disk, cpu, shown)
	logMu.Lock()
	defer logMu.Unlock()
	if !tableLast {
		fmt.Fprintf(logOutput, "%-8s  %7s  %8s  %4s  %s\n", "Time", "Elapsed", "Disk", "CPU", "Status")
	}
	io.WriteString(logOutput, hang(row, progressColumn)+"\n")
	tableLast = true
	if logFile != nil {
		fields := []any{"vm", name, "state", state, "elapsed_s", int(elapsed), "quiet_s", int(quiet), "status", status}
		if diskBytes >= 0 {
			fields = append(fields, "disk_bytes", diskBytes)
		}
		if cpuPercent >= 0 {
			fields = append(fields, "cpu_percent", int(cpuPercent+0.5))
		}
		io.WriteString(logFile, logLine("INFO", "progress", append(fields, "log", logPath)...))
	}
}

// clockTime is seconds as m:ss, or h:mm:ss from an hour.
func clockTime(seconds float64) string {
	total := int(seconds)
	if total >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", total/3600, total/60%60, total%60)
	}
	return fmt.Sprintf("%d:%02d", total/60, total%60)
}

// --- state files -----------------------------------------------------------------

// Record is a JSON object of a state file: an image's record, a journal.
type Record = map[string]any

// loadJSON reads path into value; false when the file does not exist.
func loadJSON(path string, value any) (bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(data, value); err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	return true, nil
}

// loadRecord reads a JSON object; nil when the file does not exist.
func loadRecord(path string) (Record, error) {
	var record Record
	found, err := loadJSON(path, &record)
	if !found || err != nil {
		return nil, err
	}
	return record, nil
}

// saveJSON writes value to path through a temporary file, so a crash leaves
// the old file or the new one.
func saveJSON(path string, value any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return err
	}
	temp := path + ".tmp"
	if err := os.WriteFile(temp, buffer.Bytes(), 0o644); err != nil {
		return err
	}
	return os.Rename(temp, path)
}

// str, num and flag read a field of a record, with a zero value when it is
// missing or of another type.
func str(record Record, key string) string {
	value, _ := record[key].(string)
	return value
}

func num(record Record, key string) float64 {
	switch value := record[key].(type) {
	case float64:
		return value
	case int:
		return float64(value)
	case int64:
		return float64(value)
	}
	return 0
}

func has(record Record, key string) bool {
	_, ok := record[key]
	return ok
}

func stringList(value any) []string {
	switch items := value.(type) {
	case []string:
		return items
	case []any:
		result := make([]string, 0, len(items))
		for _, item := range items {
			if text, ok := item.(string); ok {
				result = append(result, text)
			}
		}
		return result
	}
	return nil
}

// --- downloads -----------------------------------------------------------------

var httpClient = &http.Client{Transport: &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	DialContext:           (&net.Dialer{Timeout: 30 * time.Second}).DialContext,
	TLSHandshakeTimeout:   30 * time.Second,
	ResponseHeaderTimeout: 120 * time.Second,
}}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// fetch reads a small document.
func fetch(url string, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", userAgent)
	response, err := httpClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode/100 != 2 {
		return nil, fmt.Errorf("%s: HTTP %d", url, response.StatusCode)
	}
	return io.ReadAll(response.Body)
}

// copyDownload copies a download's body to out and logs its progress.
func copyDownload(body io.Reader, length int64, out io.Writer, name string, offset int64) error {
	total := int64(-1)
	if length >= 0 {
		total = offset + length
	}
	start := time.Now()
	last := start
	done := offset
	report := func(at time.Time) {
		amount := fmt.Sprintf("%.2f GiB", float64(done)/GiB)
		if total > 0 {
			amount += fmt.Sprintf(" / %.2f GiB (%.0f%%)", float64(total)/GiB, 100*float64(done)/float64(total))
		}
		rate := float64(done-offset) / (1 << 20) / math.Max(at.Sub(start).Seconds(), 0.01)
		logInfo("%s: %s, %.1f MiB/s", name, amount, rate)
	}
	report(start)
	block := make([]byte, 1<<20)
	for {
		n, err := body.Read(block)
		if n > 0 {
			if _, werr := out.Write(block[:n]); werr != nil {
				return werr
			}
			done += int64(n)
			if at := time.Now(); at.Sub(last) >= 10*time.Second {
				report(at)
				last = at
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	report(time.Now())
	return nil
}

// download fetches url to dest unless dest already has the digest, and
// verifies it before use.
func download(url, dest, sha string) (string, error) {
	sha = strings.ToLower(sha)
	if _, err := os.Stat(dest); err == nil {
		logInfo("Verifying cached %s", filepath.Base(dest))
		if actual, err := sha256File(dest); err == nil && actual == sha {
			return dest, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", err
	}
	partial := dest + ".partial"
	request, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("User-Agent", userAgent)
	response, err := httpClient.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: HTTP %d", url, response.StatusCode)
	}
	out, err := os.Create(partial)
	if err != nil {
		return "", err
	}
	err = copyDownload(response.Body, response.ContentLength, out, filepath.Base(dest), 0)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	logInfo("Verifying SHA-256 of %s", filepath.Base(dest))
	actual, err := sha256File(partial)
	if err != nil {
		return "", err
	}
	if actual != sha {
		os.Remove(partial)
		return "", fmt.Errorf("%s: SHA-256 %s, expected %s", url, actual, sha)
	}
	return dest, os.Rename(partial, dest)
}

// freeGiB is the free space where path is, which it makes if it is missing.
func freeGiB(path string) (float64, error) {
	if err := os.MkdirAll(path, 0o755); err != nil {
		return 0, err
	}
	free, err := diskFree(path)
	return float64(free) / GiB, err
}

// --- guest status ----------------------------------------------------------------

func vmLogPath(root, name string) (string, error) {
	if err := checkName(name); err != nil {
		return "", err
	}
	return filepath.Join(root, "logs", name+".log"), nil
}

// lastGuestStatus is the newest "HOMECI <kind>-" line of a VM's log; it reads
// only the end of the log, because serial output can be large.
func lastGuestStatus(path, kind, previous string) string {
	f, err := os.Open(path)
	if err != nil {
		return previous
	}
	defer f.Close()
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return previous
	}
	start := max(0, end-65536)
	data := make([]byte, end-start)
	if _, err := f.ReadAt(data, start); err != nil && err != io.EOF {
		return previous
	}
	lines := splitLines(strings.ToValidUTF8(string(data), "\uFFFD"))
	marker := "HOMECI " + kind + "-"
	for i := len(lines) - 1; i >= 0; i-- {
		if at := strings.Index(lines[i], marker); at >= 0 {
			status := lines[i][at:]
			if len(status) > 300 {
				status = status[:300]
			}
			return status
		}
	}
	return previous
}

// splitLines splits as Python's str.splitlines does for \n, \r\n and \r.
func splitLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

// baseTerminalStatus is base-ready or base-failed ..., from the newest such
// line; "" when the guest reported neither.
func baseTerminalStatus(text string) string {
	lines := splitLines(text)
	for i := len(lines) - 1; i >= 0; i-- {
		at := strings.Index(lines[i], "HOMECI ")
		if at < 0 {
			continue
		}
		status := lines[i][at+len("HOMECI "):]
		if strings.TrimSpace(status) == "base-ready" || strings.HasPrefix(status, "base-failed ") {
			return strings.TrimSpace(status)
		}
	}
	return ""
}

func requireBaseReady(text, name, logPath string) error {
	status := baseTerminalStatus(text)
	if status != "base-ready" {
		if status == "" {
			status = "stopped without reporting base-ready"
		}
		return fmt.Errorf("%s: %s; see %s", name, status, logPath)
	}
	return nil
}

// A base build makes progress while its guest reports new setup status or
// its disk takes on new data. A build that does neither for an hour has
// stalled: say, a VM that never booted the installer, or a guest waiting on
// a screen nobody will answer. 32 MiB is one block of a dynamic VHDX; a
// setup phase doing real work writes more than that in an hour, and an idle
// guest rarely does. CPU use is logged but is not progress: a guest stuck in
// a loop keeps its CPU busy, and would then run to the overall time limit.
const (
	stallSeconds   = 60 * 60
	stallDiskBytes = 32 << 20
)

func duration(seconds int) string {
	switch {
	case seconds%3600 == 0:
		return fmt.Sprintf("%d h", seconds/3600)
	case seconds%60 == 0:
		return fmt.Sprintf("%d min", seconds/60)
	}
	return fmt.Sprintf("%d s", seconds)
}

// BuildProgress logs a base build's progress and fails the build when it
// stalls or runs out of time.
type BuildProgress struct {
	name, path   string
	timeout      float64
	clock        func() float64
	start        float64
	lastReport   float64
	lastProgress float64
	lastStatus   string
	diskLow      int64
}

func monotonic() float64 { return float64(time.Since(processStart)) / float64(time.Second) }

var processStart = time.Now()

func newBuildProgress(name, path string, timeout int, clock func() float64) *BuildProgress {
	if clock == nil {
		clock = monotonic
	}
	start := clock()
	return &BuildProgress{name: name, path: path, timeout: float64(timeout), clock: clock, start: start,
		lastReport: start - 60, lastProgress: start, diskLow: -1}
}

// check is called on every poll, with the disk's host allocation and the VM's
// share of host CPU where the backend can read them; -1 when it cannot.
func (p *BuildProgress) check(state string, diskBytes int64, cpuPercent float64) error {
	if state == "" {
		state = "running"
	}
	at := p.clock()
	status := lastGuestStatus(p.path, "base", p.lastStatus)
	changed := status != p.lastStatus
	p.lastStatus = status
	if diskBytes >= 0 {
		// Growth counts from the lowest reading since the last progress, so
		// space the guest frees and then fills again still counts.
		if p.diskLow < 0 || diskBytes < p.diskLow {
			p.diskLow = diskBytes
		}
		if diskBytes-p.diskLow >= stallDiskBytes {
			changed = true
		}
	}
	if changed {
		p.lastProgress = at
		p.diskLow = diskBytes
	}
	quiet := at - p.lastProgress
	if changed || at-p.lastReport >= 60 {
		logProgress(p.name, p.path, state, status, at-p.start, quiet, diskBytes, cpuPercent)
		p.lastReport = at
	}
	if quiet >= stallSeconds {
		cpu := ""
		if cpuPercent >= 0 {
			cpu = fmt.Sprintf(" (CPU %.0f%% at the end)", cpuPercent)
		}
		return fmt.Errorf("%s stalled: no new guest status and under %d MiB of new disk data in %d min%s; see %s",
			p.name, stallDiskBytes>>20, stallSeconds/60, cpu, p.path)
	}
	if at-p.start >= p.timeout {
		return fmt.Errorf("%s did not finish within %s; see %s", p.name, duration(int(p.timeout)), p.path)
	}
	return nil
}

// --- names -----------------------------------------------------------------------

var generatedName = regexp.MustCompile(`^hc-[a-z0-9-]+-\d{14}-[0-9a-f]{6}$`)

func newName(kind string) string {
	suffix := make([]byte, 3)
	rand.Read(suffix)
	return fmt.Sprintf("hc-%s-%s-%s", kind, time.Now().UTC().Format("20060102150405"), hex.EncodeToString(suffix))
}

// checkName: backends act only on VMs this controller named, never on the
// user's own.
func checkName(name string) error {
	if !generatedName.MatchString(name) {
		return fmt.Errorf("not a generated VM name: %s", name)
	}
	return nil
}

// --- the lock ----------------------------------------------------------------------

// Lock is an exclusive lock held for the life of the process that takes it.
type Lock struct {
	path string
	file *os.File
}

func (l *Lock) acquire(wait bool) (bool, error) {
	if err := os.MkdirAll(filepath.Dir(l.path), 0o755); err != nil {
		return false, err
	}
	for {
		f, err := os.OpenFile(l.path, os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			return false, err
		}
		if err := lockFile(f); err == nil {
			l.file = f
			return true, nil
		}
		f.Close()
		if !wait {
			return false, nil
		}
		time.Sleep(5 * time.Second)
	}
}

func (l *Lock) release() {
	if l.file != nil {
		l.file.Close()
		l.file = nil
	}
}

// lineWidth is the width that home-ci's sentences wrap at, the standard
// width of a terminal.
const lineWidth = 80

// wrap breaks each line of text between words, to lines of at most
// lineWidth characters. A continuation keeps the line's indent. A word longer
// than a line, such as a path, stays whole.
func wrap(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = hang(line, len(line)-len(strings.TrimLeft(line, " ")))
	}
	return strings.Join(lines, "\n")
}

// section is a Markdown heading, which reads as plain text too.
func section(title string) string { return "## " + title }

// items is a Markdown list of entries, numbered or with bullets, each wrapped
// under its own text.
func items(numbered bool, entries ...string) string {
	lines := make([]string, len(entries))
	for i, item := range entries {
		mark := "- "
		if numbered {
			mark = fmt.Sprintf("%d. ", i+1)
		}
		lines[i] = hang(mark+item, len(mark))
	}
	return strings.Join(lines, "\n")
}

// nextText is the Next section of what home-ci prints.
func nextText(steps []string) string {
	return section("Next") + "\n\n" + items(false, steps...)
}

// hang wraps one line as wrap does, with its continuations indented by
// column spaces, as under the second column of a table.
func hang(line string, column int) string {
	var out []string
	rest := []rune(strings.TrimRight(line, " "))
	for len(rest) > lineWidth {
		indent := len(rest) - len(strings.TrimLeft(string(rest), " "))
		cut := -1
		for i := lineWidth; i > indent; i-- {
			if rest[i] == ' ' {
				cut = i
				break
			}
		}
		if cut < 0 { // A word longer than the line stays whole.
			for i := lineWidth; i < len(rest); i++ {
				if rest[i] == ' ' {
					cut = i
					break
				}
			}
			if cut < 0 {
				break
			}
		}
		out = append(out, strings.TrimRight(string(rest[:cut]), " "))
		rest = []rune(strings.Repeat(" ", column) + strings.TrimLeft(string(rest[cut:]), " "))
	}
	return strings.Join(append(out, string(rest)), "\n")
}
