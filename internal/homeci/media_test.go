package homeci

// The discs and disks that the hosts write: seeds, ISO 9660, the Windows
// installer copy, and qcow2 to VHD.

import (
	"bytes"
	"compress/flate"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/cjbarth/home-ci/guest"
)

// --- seeds -------------------------------------------------------------------------

func TestCloudConfigIsJSONWithTheScripts(t *testing.T) {
	bake := Bake{[]string{"just@1.58.0", "lychee@0.24.2"}, []Script{{"setup-01-docker.sh", []byte("echo docker\n")}}}
	data, err := linuxUserData(bake)
	must(t, err)
	text := string(data)
	if !strings.HasPrefix(text, "#cloud-config\n") {
		t.Fatalf("user data %q", text[:20])
	}
	var document struct {
		WriteFiles []cloudFile `json:"write_files"`
		RunCmd     [][]string  `json:"runcmd"`
	}
	must(t, json.Unmarshal([]byte(strings.SplitN(text, "\n", 2)[1]), &document))
	written := map[string][]byte{}
	for _, file := range document.WriteFiles {
		content, err := base64.StdEncoding.DecodeString(file.Content)
		must(t, err)
		written[file.Path] = content
	}
	base, _ := guest.Files.ReadFile("linux-base.sh")
	status, _ := guest.Files.ReadFile("homeci-status.sh")
	if !bytes.Equal(written["/var/lib/homeci/linux-base.sh"], base) || !bytes.Equal(written["/var/lib/homeci/homeci-status.sh"], status) ||
		string(written["/var/lib/homeci/tools.txt"]) != "just@1.58.0\nlychee@0.24.2\n" ||
		string(written["/var/lib/homeci/setup-01-docker.sh"]) != "echo docker\n" {
		t.Fatalf("written %v", sortedKeys(written))
	}
	if !strings.Contains(document.RunCmd[0][2], "linux-base.sh; systemctl poweroff") {
		t.Fatalf("runcmd %v", document.RunCmd)
	}
}

func TestAnswerFileIsFilledAndWellFormed(t *testing.T) {
	seed, err := windowsSeed("amd64", "p<&>w", "AAAAA-BBBBB-CCCCC-DDDDD-EEEEE",
		Bake{[]string{"just@1.58.0"}, []Script{{"setup-01-a.ps1", []byte("exit 0")}}}, true, nil)
	must(t, err)
	decoder := xml.NewDecoder(bytes.NewReader(seed["autounattend.xml"]))
	architectures := map[string]bool{}
	var passwords, commands []string
	var path []string
	for {
		token, err := decoder.Token()
		if err != nil {
			break
		}
		switch element := token.(type) {
		case xml.StartElement:
			path = append(path, element.Name.Local)
			if element.Name.Local == "component" {
				for _, attr := range element.Attr {
					if attr.Name.Local == "processorArchitecture" {
						architectures[attr.Value] = true
					}
				}
			}
		case xml.EndElement:
			path = path[:len(path)-1]
		case xml.CharData:
			if len(path) >= 2 && path[len(path)-1] == "Value" && path[len(path)-2] == "Password" {
				passwords = append(passwords, string(element))
			}
			if len(path) >= 2 && path[len(path)-1] == "Path" && path[len(path)-2] == "RunSynchronousCommand" {
				commands = append(commands, string(element))
			}
		}
	}
	if !reflect.DeepEqual(architectures, map[string]bool{"amd64": true}) || !reflect.DeepEqual(passwords, []string{"p<&>w", "p<&>w"}) {
		t.Fatalf("architectures %v, passwords %v", architectures, passwords)
	}
	statusScript, _ := guest.Files.ReadFile("homeci-status.ps1")
	if string(seed["base.txt"]) != "password=p<&>w\nshutdown=1\n" || string(seed["tools.txt"]) != "just@1.58.0\n" ||
		string(seed["setup-01-a.ps1"]) != "exit 0" || seed["windows-base.ps1"] == nil || seed["bake-tools.sh"] == nil ||
		!bytes.Equal(seed["homeci-status.ps1"], statusScript) {
		t.Fatalf("seed %v", sortedKeys(seed))
	}
	bypass := `reg.exe add HKLM\SYSTEM\Setup\LabConfig /v BypassTPMCheck /t REG_DWORD /d 1 /f`
	found := false
	for _, command := range commands {
		found = found || command == bypass
	}
	if !found {
		t.Fatalf("commands %v", commands)
	}
}

func TestSeedCarriesDriversAndKeepsItsOwnFiles(t *testing.T) {
	seed, err := windowsSeed("arm64", "pw", "AAAAA-BBBBB-CCCCC-DDDDD-EEEEE", Bake{}, false,
		map[string][]byte{"netkvm.inf": []byte("inf"), "base.txt": []byte("not this")})
	must(t, err)
	if string(seed["netkvm.inf"]) != "inf" || string(seed["base.txt"]) != "password=pw\nshutdown=0\n" {
		t.Fatalf("seed %q %q", seed["netkvm.inf"], seed["base.txt"])
	}
}

// --- ISO 9660, read back by ECMA-119 and Joliet rules, apart from the writer -------

func isoDescriptors(image []byte) map[byte][]byte {
	found := map[byte][]byte{}
	for lba := 16; lba < 32; lba++ {
		d := image[lba*isoSector : (lba+1)*isoSector]
		if string(d[1:6]) != "CD001" {
			break
		}
		found[d[0]] = d
		if d[0] == 255 {
			break
		}
	}
	return found
}

func isoFiles(t *testing.T, image, record []byte) map[string][]byte {
	extent := int(binary.LittleEndian.Uint32(record[2:6]))
	size := int(binary.LittleEndian.Uint32(record[10:14]))
	if binary.BigEndian.Uint32(record[6:10]) != uint32(extent) || binary.BigEndian.Uint32(record[14:18]) != uint32(size) {
		t.Fatal("the two byte orders differ")
	}
	data := image[extent*isoSector : extent*isoSector+size]
	files := map[string][]byte{}
	for pos := 0; pos < len(data); {
		length := int(data[pos])
		if length == 0 {
			pos = (pos/isoSector + 1) * isoSector
			continue
		}
		rec := data[pos : pos+length]
		if pos/isoSector != (pos+length-1)/isoSector {
			t.Fatal("a record crosses a sector")
		}
		ident := rec[33 : 33+int(rec[32])]
		if !bytes.Equal(ident, []byte{0}) && !bytes.Equal(ident, []byte{1}) {
			start := int(binary.LittleEndian.Uint32(rec[2:6]))
			count := int(binary.LittleEndian.Uint32(rec[10:14]))
			files[string(ident)] = image[start*isoSector : start*isoSector+count]
		}
		pos += length
	}
	return files
}

func fromUTF16(data []byte) string {
	units := make([]uint16, len(data)/2)
	for i := range units {
		units[i] = binary.BigEndian.Uint16(data[2*i:])
	}
	return string(utf16.Decode(units))
}

func jolietFiles(t *testing.T, image []byte, descriptor []byte) map[string][]byte {
	files := map[string][]byte{}
	for name, data := range isoFiles(t, image, descriptor[156:190]) {
		files[fromUTF16([]byte(name))] = data
	}
	return files
}

var isoTestFiles = map[string][]byte{"user-data": []byte("#cloud-config\n{}\n"), "meta-data": []byte("instance-id: x\n"),
	"autounattend.xml": bytes.Repeat([]byte("<unattend/>"), 500), "job.txt": []byte("name=a\n"), "empty": {}}

func TestBothTreesHoldEveryFile(t *testing.T) {
	image, err := buildISO("cidata", isoTestFiles, time.Unix(0, 0))
	must(t, err)
	if len(image)%isoSector != 0 {
		t.Fatal("not whole sectors")
	}
	d := isoDescriptors(image)
	if len(d) != 3 || d[1] == nil || d[2] == nil || d[255] == nil {
		t.Fatalf("descriptors %v", sortedBytes(d))
	}
	if string(d[2][88:91]) != "%/E" || strings.TrimRight(string(d[1][40:72]), " ") != "CIDATA" ||
		strings.TrimRight(fromUTF16(d[2][40:72]), " ") != "cidata" {
		t.Fatal("wrong labels")
	}
	if int(binary.LittleEndian.Uint32(d[1][80:84]))*isoSector != len(image) {
		t.Fatal("wrong size")
	}
	if !reflect.DeepEqual(jolietFiles(t, image, d[2]), isoTestFiles) {
		t.Fatal("the Joliet tree differs")
	}
	primary := isoFiles(t, image, d[1][156:190])
	var got, want []string
	for name, data := range primary {
		if !regexp.MustCompile(`^[A-Z0-9_]{1,8}\.[A-Z0-9_]{0,3};1$`).MatchString(name) {
			t.Fatalf("name %q", name)
		}
		got = append(got, string(data))
	}
	for _, data := range isoTestFiles {
		want = append(want, string(data))
	}
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatal("the primary tree differs")
	}
}

func sortedBytes(m map[byte][]byte) []byte {
	var keys []byte
	for key := range m {
		keys = append(keys, key)
	}
	return keys
}

func TestManyFilesSpanDirectorySectors(t *testing.T) {
	files := map[string][]byte{}
	for i := range 120 {
		files[strings.ReplaceAll("file-"+itoa(1000 + i)[1:]+".txt", " ", "")] = bytes.Repeat([]byte{byte(i)}, i)
	}
	image, err := buildISO("HOMECI", files, time.Unix(0, 0))
	must(t, err)
	d := isoDescriptors(image)
	if !reflect.DeepEqual(jolietFiles(t, image, d[2]), files) || len(isoFiles(t, image, d[1][156:190])) != 120 {
		t.Fatal("files missing")
	}
}

func TestRejectsBadLabel(t *testing.T) {
	if _, err := buildISO("not valid!", nil, time.Unix(0, 0)); err == nil {
		t.Fatal("accepted a bad label")
	}
}

func TestBlkidSeesJolietLabel(t *testing.T) {
	// cloud-init finds its seed by this label, through blkid.
	if _, err := exec.LookPath("blkid"); err != nil {
		t.Skip("blkid is not installed")
	}
	path, err := writeISO(filepath.Join(t.TempDir(), "seed.iso"), "cidata", isoTestFiles)
	must(t, err)
	out, _ := exec.Command("blkid", "-p", "-o", "export", path).Output()
	for _, want := range []string{"TYPE=iso9660", "LABEL=cidata", "Joliet"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("blkid: %s", out)
		}
	}
}

// --- the Windows installer copy that boots Setup without a key press --------------

func elTorito(original []byte, platform byte, section bool) []byte {
	data := make([]byte, 24*isoSector)
	record := data[16*isoSector : 17*isoSector]
	copy(record, "\x01CD001\x01")
	record = data[17*isoSector : 18*isoSector]
	copy(record, "\x00CD001\x01")
	copy(record[7:], "EL TORITO SPECIFICATION")
	binary.LittleEndian.PutUint32(record[71:75], 20)
	catalog := data[20*isoSector : 21*isoSector]
	catalog[0] = 1
	if !section {
		catalog[1] = platform
	}
	catalog[30], catalog[31] = 0x55, 0xaa
	sum := 0
	for i := 0; i < 32; i += 2 {
		sum += int(binary.LittleEndian.Uint16(catalog[i:]))
	}
	binary.LittleEndian.PutUint16(catalog[28:30], uint16((65536-sum%65536)%65536))
	entry := catalog[32:64]
	if section {
		copy(catalog[64:68], []byte{0x91, platform, 1, 0})
		entry = catalog[96:128]
	}
	entry[0] = 0x88
	binary.LittleEndian.PutUint16(entry[6:8], uint16(len(original)/512))
	binary.LittleEndian.PutUint32(entry[8:12], 21)
	copy(data[21*isoSector:], original)
	return data
}

func TestEFIBootLocationFromDefaultOrSectionEntry(t *testing.T) {
	original := bytes.Repeat([]byte("o"), 2048)
	for _, section := range []bool{false, true} {
		offset, err := efiBootOffset(bytes.NewReader(elTorito(original, 0xEF, section)), original)
		if err != nil || offset != 21*isoSector {
			t.Fatalf("section %v: %d, %v", section, offset, err)
		}
	}
}

func TestRejectsNonEFICatalog(t *testing.T) {
	original := bytes.Repeat([]byte("o"), 2048)
	if _, err := efiBootOffset(bytes.NewReader(elTorito(original, 0, true)), original); err == nil ||
		!strings.Contains(err.Error(), "expected one bootable EFI") {
		t.Fatalf("error %v", err)
	}
}

func TestRejectsMismatchedOriginal(t *testing.T) {
	image := elTorito(bytes.Repeat([]byte("o"), 2048), 0xEF, true)
	if _, err := efiBootOffset(bytes.NewReader(image), bytes.Repeat([]byte("x"), 2048)); err == nil ||
		!strings.Contains(err.Error(), "does not match efisys.bin") {
		t.Fatalf("error %v", err)
	}
}

func TestChangesOnlyEFIImageInTheCopy(t *testing.T) {
	original, replacement := bytes.Repeat([]byte("o"), 2048), bytes.Repeat([]byte("n"), 2048)
	data := elTorito(original, 0xEF, true)
	folder := t.TempDir()
	source, destination := filepath.Join(folder, "microsoft.iso"), filepath.Join(folder, "job", "installer.iso")
	must(t, os.WriteFile(source, data, 0o644))
	got, err := noPromptISO(source, destination, original, replacement)
	if err != nil || got != destination {
		t.Fatalf("%s, %v", got, err)
	}
	if kept, _ := os.ReadFile(source); !bytes.Equal(kept, data) {
		t.Fatal("the source changed")
	}
	offset := 21 * isoSector
	want := append(append(append([]byte{}, data[:offset]...), replacement...), data[offset+len(original):]...)
	if copied, _ := os.ReadFile(destination); !bytes.Equal(copied, want) {
		t.Fatal("the copy differs")
	}
}

func TestRejectsImagesOfDifferentSizes(t *testing.T) {
	folder := t.TempDir()
	source := filepath.Join(folder, "microsoft.iso")
	must(t, os.WriteFile(source, elTorito(bytes.Repeat([]byte("o"), 2048), 0xEF, true), 0o644))
	if _, err := noPromptISO(source, filepath.Join(folder, "copy.iso"), bytes.Repeat([]byte("o"), 2048),
		bytes.Repeat([]byte("n"), 4096)); err == nil || !strings.Contains(err.Error(), "same-sized") {
		t.Fatalf("error %v", err)
	}
	if exists(filepath.Join(folder, "copy.iso")) {
		t.Fatal("a copy was made")
	}
}

// --- Microsoft's page, MSDL's answers and the ISO cache ---------------------------

const windowsPage = "<p>(Current release: Windows 11 2026 Update l Version 26H2)</p><table>" +
	"<tr><th>Language</th><th>Hash</th></tr>" +
	"<tr><td>English International 64-bit</td><td>BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB</td></tr>" +
	"<tr><td>English 64-bit</td><td>AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA</td></tr></table>"

const msdlListing = "Consumer products:\n  3813   Windows 11 26H2 (26300.9457)\n" +
	"  3814   Windows 11 26H2 Home China (26300.9457)\n" +
	"  3831   Windows 11 Arm64 26H2 (26300.9457)\n  3262   Windows 11 25H2 (26200.6584)\n"

func TestPublishedReleaseAndEnglishDigest(t *testing.T) {
	release, sha, err := publishedWindowsISO(windowsPage)
	if err != nil || release != "26H2" || sha != strings.Repeat("a", 64) {
		t.Fatalf("%s %s %v", release, sha, err)
	}
	// Markup and scripts around the text, as Microsoft's page has them.
	page := `<script>if (a<b) { x = "<td>"; }</script><!-- <tr><td>English 64-bit</td> -->` +
		strings.ReplaceAll(windowsPage, "Current release:", "Current&nbsp;release&#58;")
	if release, _, err := publishedWindowsISO(page); err != nil || release != "26H2" {
		t.Fatalf("%s %v", release, err)
	}
	if _, _, err := publishedWindowsISO("<p>nothing</p>"); err == nil {
		t.Fatal("read a page with no release")
	}
}

func TestProductIDsByArchitecture(t *testing.T) {
	if got := productIDs(msdlListing, "x64", "26H2"); !reflect.DeepEqual(got, []int{3813}) {
		t.Fatalf("x64 %v", got)
	}
	if got := productIDs(msdlListing, "arm64", "26H2"); !reflect.DeepEqual(got, []int{3831}) {
		t.Fatalf("arm64 %v", got)
	}
}

func TestOnlyMicrosoftHTTPSISOLinks(t *testing.T) {
	good := "https://software.download.prss.microsoft.com/dbazure/Win11_26H2_English_x64.iso?t=1"
	if got, err := microsoftURL("Link:\n" + good + "\n"); err != nil || got != good {
		t.Fatalf("%s %v", got, err)
	}
	for _, bad := range []string{"http://software.download.prss.microsoft.com/a.iso",
		"https://microsoft.com.evil.example/a.iso", "https://user@download.microsoft.com/a.iso"} {
		if _, err := microsoftURL(bad); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func TestISOCacheKeepsCurrentAndUserSuppliedFiles(t *testing.T) {
	folder := t.TempDir()
	names := []string{"windows-11-x64-25H2-0123456789abcdef.iso", "windows-11-x64-25H2-0123456789abcdef.iso.partial",
		"windows-11-x64-26H2-abcdef0123456789.iso", "windows-11-x64-manual.iso", "windows-11-arm64-25H2-0123456789abcdef.iso"}
	for _, name := range names {
		must(t, os.WriteFile(filepath.Join(folder, name), nil, 0o644))
	}
	pruneISOCache(folder, "x64", filepath.Join(folder, names[2]))
	entries, _ := os.ReadDir(folder)
	var left []string
	for _, entry := range entries {
		left = append(left, entry.Name())
	}
	want := []string{names[4], names[2], names[3]}
	sort.Strings(want)
	if !reflect.DeepEqual(left, want) {
		t.Fatalf("left %v", left)
	}
}

// --- qcow2 to VHD ------------------------------------------------------------------

const qcowCluster = 512

type qcowFields struct {
	magic                       string
	version, crypt              uint32
	backing, incompatible, l2At uint64
}

// qcowImage is a qcow2 of four 512-byte clusters: stored, compressed, marked
// zero and unallocated.
func qcowImage(f qcowFields) []byte {
	if f.magic == "" {
		f.magic = "QFI\xfb"
	}
	if f.version == 0 {
		f.version = 3
	}
	if f.l2At == 0 {
		f.l2At = 2 * qcowCluster
	}
	var head bytes.Buffer
	head.WriteString(f.magic)
	for _, value := range []any{f.version, f.backing, uint32(0), uint32(9), uint64(4 * qcowCluster), f.crypt,
		uint32(1), uint64(qcowCluster), uint64(0), uint32(0), uint32(0), uint64(0),
		f.incompatible, uint64(0), uint64(0), uint32(4), uint32(112)} {
		binary.Write(&head, binary.BigEndian, value)
	}
	var packed bytes.Buffer
	writer, _ := flate.NewWriter(&packed, 9)
	writer.Write(bytes.Repeat([]byte("B"), qcowCluster))
	writer.Close()
	copied := uint64(1) << 63
	l1 := binary.BigEndian.AppendUint64(nil, copied|f.l2At)
	var l2 []byte
	// Compressed: 61 bits of offset (cluster_bits 9), no sectors after its first.
	for _, entry := range []uint64{copied | 3*qcowCluster, qcowCompressed | 4*qcowCluster, qcowZero, 0} {
		l2 = binary.BigEndian.AppendUint64(l2, entry)
	}
	var image []byte
	for _, part := range [][]byte{head.Bytes(), l1, l2, bytes.Repeat([]byte("A"), qcowCluster), packed.Bytes()} {
		image = append(image, part...)
		image = append(image, make([]byte, qcowCluster-len(part)%qcowCluster)[:(qcowCluster-len(part)%qcowCluster)%qcowCluster]...)
	}
	return image
}

func convertQcow(t *testing.T, data []byte) ([]byte, error) {
	folder := t.TempDir()
	must(t, os.WriteFile(filepath.Join(folder, "in.img"), data, 0o644))
	size, err := qcowToVHD(filepath.Join(folder, "in.img"), filepath.Join(folder, "out.vhd"))
	if err != nil {
		return nil, err
	}
	out, _ := os.ReadFile(filepath.Join(folder, "out.vhd"))
	if int64(len(out)) != size+512 {
		t.Fatalf("size %d, file %d", size, len(out))
	}
	return out, nil
}

func TestEachKindOfClusterBecomesItsData(t *testing.T) {
	out, err := convertQcow(t, qcowImage(qcowFields{}))
	must(t, err)
	disk, footer := out[:len(out)-512], out[len(out)-512:]
	want := append(append(bytes.Repeat([]byte("A"), qcowCluster), bytes.Repeat([]byte("B"), qcowCluster)...), make([]byte, 2*qcowCluster)...)
	if !bytes.Equal(disk[:4*qcowCluster], want) || len(bytes.Trim(disk[4*qcowCluster:], "\x00")) != 0 {
		t.Fatal("the disk differs")
	}
	if string(footer[:8]) != "conectix" || binary.BigEndian.Uint64(footer[48:]) != uint64(len(disk)) {
		t.Fatal("the footer differs")
	}
	cylinders, heads, track := binary.BigEndian.Uint16(footer[56:]), footer[58], footer[59]
	if int(cylinders)*int(heads)*int(track)*512 != len(disk) {
		t.Fatal("the geometry does not state the size")
	}
	blank := append([]byte{}, footer...)
	copy(blank[64:68], make([]byte, 4))
	sum := uint32(0)
	for _, b := range blank {
		sum += uint32(b)
	}
	if binary.BigEndian.Uint32(footer[64:]) != ^sum {
		t.Fatal("wrong checksum")
	}
}

func TestFeaturesItDoesNotReadAreRefused(t *testing.T) {
	for _, fields := range []qcowFields{{magic: "VHDX"}, {version: 4}, {backing: 4096}, {crypt: 2}, {incompatible: 1 << 2}} {
		if _, err := convertQcow(t, qcowImage(fields)); err == nil {
			t.Fatalf("converted %+v", fields)
		}
	}
}

func TestATablePastTheEndIsRefused(t *testing.T) {
	if _, err := convertQcow(t, qcowImage(qcowFields{l2At: 64 * qcowCluster})); err == nil ||
		!strings.Contains(err.Error(), "ends inside") {
		t.Fatalf("error %v", err)
	}
}

func TestUbuntusDiskGetsTheSizeThatItsGeometryStates(t *testing.T) {
	// Ubuntu 24.04's cloud image is 3.5 GiB, which the geometry of a VHD
	// cannot state; checked against QEMU's reader of VHDs.
	size := int64(3758096384)
	if c, h, s := vhdGeometry(size / 512); c != 7281 || h != 16 || s != 63 {
		t.Fatalf("geometry %d %d %d", c, h, s)
	}
	exact := int64(7282 * 16 * 63 * 512)
	if paddedDisk(size) != exact || paddedDisk(exact) != exact {
		t.Fatalf("padded %d", paddedDisk(size))
	}
}
