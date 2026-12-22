package homeci

// The current Windows 11 ISO, verified against the SHA-256 Microsoft
// publishes.
//
// Microsoft's download page names the current release and lists the digest of
// each language's ISO. MSDL resolves a Microsoft download link for that
// release (the page itself needs a browser session). The download must match
// the published digest before any VM boots it.

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

var windowsPages = map[string]string{
	"x64":   "https://www.microsoft.com/en-us/software-download/windows11",
	"arm64": "https://www.microsoft.com/en-us/software-download/windows11arm64",
}

var windowsProduct = map[string]string{"x64": "Windows 11", "arm64": "Windows 11 Arm64"}

var (
	htmlToken = regexp.MustCompile(`(?s)<!--.*?-->|<![^>]*>|<\?[^>]*>|<(/?)([a-zA-Z][a-zA-Z0-9]*)(?:\s[^>]*)?/?>`)
	// The page's text: "Current release: Windows 11 ... Version 25H2".
	currentRelease = regexp.MustCompile(`(?i)Current release\s*:\s*Windows 11[^)]{0,100}?Version\s+(\d{2}H[12])`)
	hex64          = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
)

// pageText is the text of an HTML page, and the cells of each table row.
func pageText(document string) (string, [][]string) {
	var text []string
	var rows [][]string
	var row []string
	var cell []string
	inRow, inCell := false, false
	data := func(value string) {
		value = html.UnescapeString(value)
		text = append(text, value)
		if inCell {
			cell = append(cell, value)
		}
	}
	at := 0
	for _, m := range htmlToken.FindAllStringSubmatchIndex(document, -1) {
		if m[0] > at {
			data(document[at:m[0]])
		}
		at = m[1]
		if m[4] < 0 {
			continue
		}
		closing := document[m[2]:m[3]] == "/"
		switch tag := strings.ToLower(document[m[4]:m[5]]); {
		case tag == "tr" && !closing:
			row, inRow = []string{}, true
		case tag == "tr" && inRow:
			rows = append(rows, row)
			inRow = false
		case (tag == "td" || tag == "th") && !closing && inRow:
			cell, inCell = []string{}, true
		case (tag == "td" || tag == "th") && closing && inCell && inRow:
			row = append(row, strings.Join(strings.Fields(strings.Join(cell, " ")), " "))
			inCell = false
		}
	}
	if at < len(document) {
		data(document[at:])
	}
	return strings.Join(strings.Fields(strings.Join(text, " ")), " "), rows
}

// publishedWindowsISO is the release and the SHA-256 of the English ISO, from
// Microsoft's download page.
func publishedWindowsISO(document string) (string, string, error) {
	text, rows := pageText(document)
	releases := map[string]bool{}
	for _, match := range currentRelease.FindAllStringSubmatch(text, -1) {
		releases[match[1]] = true
	}
	digests := map[string]bool{}
	for _, row := range rows {
		if len(row) == 2 && strings.EqualFold(row[0], "english 64-bit") && hex64.MatchString(row[1]) {
			digests[strings.ToLower(row[1])] = true
		}
	}
	if len(releases) != 1 || len(digests) != 1 {
		return "", "", errors.New("Microsoft's download page did not give one current release and one English SHA-256")
	}
	return strings.ToUpper(sortedKeys(releases)[0]), sortedKeys(digests)[0], nil
}

func productIDs(listing, arch, release string) []int {
	pattern := regexp.MustCompile(`(?im)^\s*(\d+)\s+` + regexp.QuoteMeta(windowsProduct[arch]) + `\s+` +
		regexp.QuoteMeta(release) + `\s+\([^\r\n]*\)\s*$`)
	var ids []int
	for _, match := range pattern.FindAllStringSubmatch(listing, -1) {
		if id, err := strconv.Atoi(match[1]); err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

func microsoftURL(lines string) (string, error) {
	urls := map[string]bool{}
	for _, line := range splitLines(lines) {
		line = strings.TrimSpace(line)
		parsed, err := url.Parse(line)
		if err != nil {
			continue
		}
		host := parsed.Hostname()
		if parsed.Scheme == "https" && (host == "microsoft.com" || strings.HasSuffix(host, ".microsoft.com")) &&
			parsed.User == nil && strings.HasSuffix(strings.ToLower(parsed.Path), ".iso") {
			urls[line] = true
		}
	}
	if len(urls) != 1 {
		return "", errors.New("MSDL did not return exactly one Microsoft HTTPS ISO URL")
	}
	return sortedKeys(urls)[0], nil
}

// resumeDownload continues a download where partial ends, when the server can.
func resumeDownload(link, partial string) error {
	var offset int64
	if info, err := os.Stat(partial); err == nil {
		offset = info.Size()
	}
	request, err := http.NewRequest(http.MethodGet, link, nil)
	if err != nil {
		return err
	}
	request.Header.Set("User-Agent", userAgent)
	if offset > 0 {
		request.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	response, err := httpClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusPartialContent {
		return fmt.Errorf("HTTP %d", response.StatusCode)
	}
	flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if offset > 0 && response.StatusCode == http.StatusPartialContent {
		flags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
	} else {
		offset = 0
	}
	out, err := os.OpenFile(partial, flags, 0o644)
	if err != nil {
		return err
	}
	err = copyDownload(response.Body, response.ContentLength, out, filepath.Base(partial), offset)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	return err
}

// currentWindowsISO is the current release and its SHA-256.
func currentWindowsISO(arch string) (string, string, error) {
	page, err := fetch(windowsPages[arch], 60*time.Second)
	if err != nil {
		return "", "", err
	}
	return publishedWindowsISO(strings.ToValidUTF8(string(page), "\uFFFD"))
}

// pruneISOCache removes the downloader's other ISOs; it keeps ISOs that the
// owner put there.
func pruneISOCache(cache, arch, keep string) {
	managed := regexp.MustCompile(`^windows-11-` + regexp.QuoteMeta(arch) + `-\d{2}H[12]-[0-9a-f]{16}\.iso(?:\.partial)?$`)
	entries, _ := os.ReadDir(cache)
	for _, entry := range entries {
		path := filepath.Join(cache, entry.Name())
		if path != keep && entry.Type().IsRegular() && managed.MatchString(entry.Name()) {
			os.Remove(path)
		}
	}
}

func findMSDL() (string, error) {
	if path, err := exec.LookPath("msdl"); err == nil {
		return path, nil
	}
	if runtime.GOOS == "windows" {
		// The boot task runs as SYSTEM, without the PATH of the shell that
		// installed MSDL.
		installed := filepath.Join(programFiles(), "WinGet", "Links", "msdl.exe")
		if _, err := os.Stat(installed); err == nil {
			return installed, nil
		}
	}
	return "", errors.New("MSDL is missing; install, refresh and check-updates install it")
}

func programFiles() string {
	if folder := os.Getenv("ProgramFiles"); folder != "" {
		return folder
	}
	return `C:\Program Files`
}

// runMSDL runs MSDL for at most 2 minutes; it can prompt for Enter after it
// prints the URL.
func runMSDL(msdl string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, msdl, args...)
	command.Env = append(os.Environ(), "MSDL_NO_TELEMETRY=1", "MSDL_NO_CONTRIBUTE=1")
	command.Stdin = strings.NewReader("\n")
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", fmt.Errorf("msdl %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String() + "\n" + stderr.String(), nil
}

// acquireWindowsISO is the verified current ISO in cache, downloaded if need be.
func acquireWindowsISO(cache, arch string) (string, string, error) {
	logInfo("Resolving the current Windows 11 %s ISO and its SHA-256", arch)
	release, expected, err := currentWindowsISO(arch)
	if err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return "", "", err
	}
	dest := filepath.Join(cache, fmt.Sprintf("windows-11-%s-%s-%s.iso", arch, release, expected[:16]))
	candidates, _ := filepath.Glob(filepath.Join(cache, "windows-11-"+arch+"-*.iso"))
	slices.Sort(candidates)
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err != nil || !info.Mode().IsRegular() {
			continue
		}
		logInfo("Verifying cached Windows ISO %s", filepath.Base(candidate))
		if actual, err := sha256File(candidate); err == nil && actual == expected {
			logInfo("Reusing verified Windows ISO %s", candidate)
			pruneISOCache(cache, arch, candidate)
			return candidate, expected, nil
		}
	}
	msdl, err := findMSDL()
	if err != nil {
		return "", "", err
	}
	logInfo("Resolving the Microsoft ISO link through MSDL")
	listing, err := runMSDL(msdl, "--list")
	if err != nil {
		return "", "", err
	}
	ids := productIDs(listing, arch, release)
	if len(ids) == 0 {
		return "", "", fmt.Errorf("MSDL's catalog does not list %s %s; update MSDL", windowsProduct[arch], release)
	}
	partial := dest + ".partial"
	for attempt := 1; attempt <= 3; attempt++ {
		links, err := runMSDL(msdl, "--id", strconv.Itoa(slices.Max(ids)), "--lang", "English", "--no-contribute")
		if errors.Is(err, context.DeadlineExceeded) {
			logWarn("MSDL link request timed out (attempt %d of 3)", attempt)
			if attempt < 3 {
				time.Sleep(10 * time.Second)
			}
			continue
		}
		if err != nil {
			return "", "", err
		}
		link, err := microsoftURL(links)
		if err != nil {
			return "", "", err
		}
		logInfo("Downloading %s %s ISO (attempt %d)", windowsProduct[arch], release, attempt)
		if err := resumeDownload(link, partial); err != nil {
			logInfo("ISO transfer interrupted: %v", err)
			time.Sleep(10 * time.Second)
			continue
		}
		logInfo("Verifying SHA-256 of %s", filepath.Base(dest))
		actual, err := sha256File(partial)
		if err != nil {
			return "", "", err
		}
		if actual != expected {
			os.Remove(partial)
			return "", "", fmt.Errorf("Windows ISO SHA-256 %s does not match Microsoft's %s", actual, expected)
		}
		if err := os.Rename(partial, dest); err != nil {
			return "", "", err
		}
		pruneISOCache(cache, arch, dest)
		return dest, expected, nil
	}
	return "", "", errors.New("Windows ISO link or download failed three times; any partial file is kept for resume")
}

// windowsBootImages: the install ISO's EFI boot image asks for a key before
// it starts Setup, and the same ISO carries Microsoft's no-prompt image. The
// usual fix rebuilds the ISO with that image, with oscdimg, which runs only on
// Windows. The two images are the same size, so both hosts instead write the
// no-prompt image over the original in a copy of the ISO. Paths are relative
// to the ISO's root.
var windowsBootImages = [2]string{"efi/microsoft/boot/efisys.bin", "efi/microsoft/boot/efisys_noprompt.bin"}

// efiBootOffset locates the EFI no-emulation image in the El Torito boot
// catalog.
func efiBootOffset(stream io.ReaderAt, original []byte) (int64, error) {
	read := func(at int64, size int) []byte {
		data := make([]byte, size)
		n, _ := stream.ReadAt(data, at)
		return data[:n]
	}
	noRecord := errors.New("Windows ISO has no El Torito boot record")
	var catalogAt int64 = -1
	for sector := int64(16); ; sector++ {
		descriptor := read(sector*isoSector, isoSector)
		if len(descriptor) != isoSector || !bytes.Equal(descriptor[1:7], []byte("CD001\x01")) {
			return 0, noRecord
		}
		if descriptor[0] == 0 && string(bytes.TrimRight(descriptor[7:39], "\x00 ")) == "EL TORITO SPECIFICATION" {
			catalogAt = int64(binary.LittleEndian.Uint32(descriptor[71:75])) * isoSector
			break
		}
		if descriptor[0] == 255 {
			return 0, noRecord
		}
	}
	catalog := read(catalogAt, isoSector)
	if len(catalog) != isoSector {
		return 0, errors.New("invalid Windows ISO boot catalog")
	}
	validation := catalog[:32]
	sum := 0
	for i := 0; i < 32; i += 2 {
		sum += int(binary.LittleEndian.Uint16(validation[i : i+2]))
	}
	if validation[0] != 1 || validation[30] != 0x55 || validation[31] != 0xaa || sum%65536 != 0 {
		return 0, errors.New("invalid Windows ISO boot catalog")
	}
	type entry struct {
		platform byte
		data     []byte
	}
	entries := []entry{{validation[1], catalog[32:64]}}
	index := 64
	for index+32 <= len(catalog) && (catalog[index] == 0x90 || catalog[index] == 0x91) {
		header := catalog[index : index+32]
		count := int(binary.LittleEndian.Uint16(header[2:4]))
		index += 32
		end := index + count*32
		if count == 0 || end > len(catalog) {
			return 0, errors.New("invalid Windows ISO boot catalog section")
		}
		for i := index; i < end; i += 32 {
			entries = append(entries, entry{header[1], catalog[i : i+32]})
		}
		index = end
		if header[0] == 0x91 {
			break
		}
	}
	var efi [][]byte
	for _, e := range entries {
		if e.platform == 0xEF && e.data[0] == 0x88 && e.data[1] == 0 {
			efi = append(efi, e.data)
		}
	}
	if len(efi) != 1 {
		return 0, errors.New("expected one bootable EFI no-emulation entry in Windows ISO")
	}
	count := int(binary.LittleEndian.Uint16(efi[0][6:8]))
	if count != 0 && count != 1 && count != len(original)/512 {
		return 0, errors.New("EFI boot catalog size does not match efisys.bin")
	}
	offset := int64(binary.LittleEndian.Uint32(efi[0][8:12])) * isoSector
	if !bytes.Equal(read(offset, len(original)), original) {
		return 0, errors.New("EFI boot image in Windows ISO does not match efisys.bin")
	}
	return offset, nil
}

// noPromptISO copies the verified Microsoft ISO with only its EFI boot image
// replaced by the no-prompt one; the two images are read from the ISO's
// files.
func noPromptISO(source, destination string, efisys, noprompt []byte) (string, error) {
	if len(efisys) == 0 || len(efisys) != len(noprompt) || len(efisys)%512 != 0 || bytes.Equal(efisys, noprompt) {
		return "", errors.New("Windows ISO does not contain distinct, same-sized EFI boot images")
	}
	in, err := os.Open(source)
	if err != nil {
		return "", err
	}
	defer in.Close()
	offset, err := efiBootOffset(in, efisys)
	if err != nil {
		return "", err
	}
	logInfo("Copying the Windows ISO with Microsoft's no-prompt EFI boot image to %s", destination)
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return "", err
	}
	out, err := os.Create(destination)
	if err != nil {
		return "", err
	}
	defer out.Close()
	if _, err := in.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	if _, err := io.Copy(out, in); err != nil {
		return "", err
	}
	if _, err := out.WriteAt(noprompt, offset); err != nil {
		return "", err
	}
	check := make([]byte, len(noprompt))
	if _, err := out.ReadAt(check, offset); err != nil || !bytes.Equal(check, noprompt) {
		return "", errors.New("could not verify the no-prompt EFI boot image")
	}
	return destination, out.Close()
}
