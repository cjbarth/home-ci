package homeci

// A read-only ISO 9660 image with Joliet names, holding files in its root.
//
// The discs hand data to a VM that has no network share or shell from the host:
// cloud-init's NoCloud seed (label cidata), the Windows answer file, and each
// job's one-time runner configuration. ECMA-119 for the primary volume, Joliet
// (UCS-2 level 3) for names that ISO 9660 cannot spell, such as user-data.

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf16"
)

const isoSector = 2048

func both16(value int) []byte {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint16(b, uint16(value))
	binary.BigEndian.PutUint16(b[2:], uint16(value))
	return b
}

func both32(value int) []byte {
	b := make([]byte, 8)
	binary.LittleEndian.PutUint32(b, uint32(value))
	binary.BigEndian.PutUint32(b[4:], uint32(value))
	return b
}

func sectors(size int) int { return (size + isoSector - 1) / isoSector }

func isoRecord(extent, size int, flags byte, ident, stamp []byte) []byte {
	var pad []byte
	if len(ident)%2 == 0 {
		pad = []byte{0}
	}
	length := 33 + len(ident) + len(pad)
	var b bytes.Buffer
	b.Write([]byte{byte(length), 0})
	b.Write(both32(extent))
	b.Write(both32(size))
	b.Write(stamp)
	b.Write([]byte{flags, 0, 0})
	b.Write(both16(1))
	b.WriteByte(byte(len(ident)))
	b.Write(ident)
	b.Write(pad)
	return b.Bytes()
}

type isoEntry struct {
	ident        []byte
	extent, size int
}

func sortEntries(entries []isoEntry) {
	sort.Slice(entries, func(i, j int) bool { return bytes.Compare(entries[i].ident, entries[j].ident) < 0 })
}

// isoDirectory holds the records for '.', '..' and the files; none crosses a
// sector boundary.
func isoDirectory(extent int, entries []isoEntry, stamp []byte) []byte {
	size := sectors(directoryLength(entries)) * isoSector
	records := [][]byte{isoRecord(extent, size, 2, []byte{0}, stamp), isoRecord(extent, size, 2, []byte{1}, stamp)}
	for _, entry := range entries {
		records = append(records, isoRecord(entry.extent, entry.size, 0, entry.ident, stamp))
	}
	var data []byte
	for _, record := range records {
		if len(data)/isoSector != (len(data)+len(record)-1)/isoSector {
			data = append(data, make([]byte, isoSector-len(data)%isoSector)...)
		}
		data = append(data, record...)
	}
	return append(data, make([]byte, size-len(data))...)
}

func directoryLength(entries []isoEntry) int {
	lengths := []int{34, 34}
	for _, entry := range entries {
		lengths = append(lengths, 33+len(entry.ident)+(len(entry.ident)+1)%2)
	}
	used := 0
	for _, length := range lengths {
		if used/isoSector != (used+length-1)/isoSector {
			used += isoSector - used%isoSector
		}
		used += length
	}
	return used
}

func pathTable(extent int, bigEndian bool) []byte {
	b := []byte{1, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	if bigEndian {
		binary.BigEndian.PutUint32(b[2:], uint32(extent))
		binary.BigEndian.PutUint16(b[6:], 1)
	} else {
		binary.LittleEndian.PutUint32(b[2:], uint32(extent))
		binary.LittleEndian.PutUint16(b[6:], 1)
	}
	return b
}

var notISOName = regexp.MustCompile(`[^A-Z0-9_]`)

func primaryNames(names []string) map[string][]byte {
	result := map[string][]byte{}
	used := map[string]bool{}
	for _, name := range names {
		stem, ext := name, ""
		if dot := strings.LastIndex(name, "."); dot >= 0 {
			stem, ext = name[:dot], name[dot+1:]
		}
		stem = notISOName.ReplaceAllString(strings.ToUpper(stem), "_")
		if len(stem) > 8 {
			stem = stem[:8]
		}
		if stem == "" {
			stem = "_"
		}
		ext = notISOName.ReplaceAllString(strings.ToUpper(ext), "_")
		if len(ext) > 3 {
			ext = ext[:3]
		}
		ident := fmt.Sprintf("%s.%s;1", stem, ext)
		for counter := 1; used[ident]; counter++ {
			short := stem
			if len(short) > 6 {
				short = short[:6]
			}
			ident = fmt.Sprintf("%s_%d.%s;1", short, counter, ext)
		}
		used[ident] = true
		result[name] = []byte(ident)
	}
	return result
}

func utf16be(value string) []byte {
	units := utf16.Encode([]rune(value))
	b := make([]byte, 2*len(units))
	for i, unit := range units {
		binary.BigEndian.PutUint16(b[2*i:], unit)
	}
	return b
}

func isoText(value string, size int, joliet bool) []byte {
	if joliet {
		raw := utf16be(value)
		if len(raw) > size-size%2 {
			raw = raw[:size-size%2]
		}
		for len(raw)+2 <= size {
			raw = append(raw, 0, ' ')
		}
		return append(raw, make([]byte, size-len(raw))...)
	}
	raw := []byte(value)
	if len(raw) > size {
		raw = raw[:size]
	}
	return append(raw, bytes.Repeat([]byte{' '}, size-len(raw))...)
}

func isoDescriptor(kind byte, label string, joliet bool, total, pathSize, lPath, mPath int, root, stamp17 []byte) []byte {
	d := make([]byte, isoSector)
	d[0] = kind
	copy(d[1:6], "CD001")
	d[6] = 1
	copy(d[8:40], isoText("", 32, joliet))
	copy(d[40:72], isoText(label, 32, joliet))
	copy(d[80:88], both32(total))
	if joliet {
		copy(d[88:91], "%/E")
	}
	copy(d[120:124], both16(1))
	copy(d[124:128], both16(1))
	copy(d[128:132], both16(isoSector))
	copy(d[132:140], both32(pathSize))
	binary.LittleEndian.PutUint32(d[140:144], uint32(lPath))
	binary.BigEndian.PutUint32(d[148:152], uint32(mPath))
	copy(d[156:190], root)
	for _, field := range [][2]int{{190, 128}, {318, 128}, {446, 128}, {574, 128}, {702, 37}, {739, 37}, {776, 37}} {
		copy(d[field[0]:field[0]+field[1]], isoText("", field[1], joliet))
	}
	copy(d[813:830], stamp17)
	copy(d[830:847], stamp17)
	copy(d[847:864], append(bytes.Repeat([]byte{'0'}, 16), 0))
	copy(d[864:881], append(bytes.Repeat([]byte{'0'}, 16), 0))
	d[881] = 1
	return d
}

var volumeLabel = regexp.MustCompile(`^[A-Za-z0-9_]{1,16}$`)

// buildISO makes the image of a disc that holds files in its root.
func buildISO(label string, files map[string][]byte, at time.Time) ([]byte, error) {
	if !volumeLabel.MatchString(label) {
		return nil, fmt.Errorf("volume label must be 1-16 letters, digits or underscores")
	}
	t := at.UTC()
	stamp7 := []byte{byte(t.Year() - 1900), byte(t.Month()), byte(t.Day()), byte(t.Hour()), byte(t.Minute()), byte(t.Second()), 0}
	stamp17 := append([]byte(t.Format("20060102150405")+"00"), 0)

	names := make([]string, 0, len(files))
	for name := range files {
		if len([]rune(name)) > 64 {
			return nil, fmt.Errorf("joliet names are at most 64 characters")
		}
		names = append(names, name)
	}
	sort.Strings(names)
	primaryIDs := primaryNames(names)
	jolietIDs := map[string][]byte{}
	for _, name := range names {
		jolietIDs[name] = utf16be(name)
	}
	entries := func(ids map[string][]byte, extents map[string]int) []isoEntry {
		var result []isoEntry
		for _, name := range names {
			result = append(result, isoEntry{ids[name], extents[name], len(files[name])})
		}
		sortEntries(result)
		return result
	}

	// 16 system sectors, the primary, Joliet and terminator descriptors, then
	// one sector for each of the four path tables.
	const pathL, pathM, jolietL, jolietM = 19, 20, 21, 22
	const primaryDir = 23
	jolietDir := primaryDir + sectors(directoryLength(entries(primaryIDs, nil)))
	extent := jolietDir + sectors(directoryLength(entries(jolietIDs, nil)))
	extents := map[string]int{}
	for _, name := range names {
		extents[name] = extent
		extent += sectors(len(files[name]))
	}
	total := extent

	primary := isoDirectory(primaryDir, entries(primaryIDs, extents), stamp7)
	joliet := isoDirectory(jolietDir, entries(jolietIDs, extents), stamp7)
	image := make([]byte, 16*isoSector, total*isoSector)
	image = append(image, isoDescriptor(1, strings.ToUpper(label), false, total, 10, pathL, pathM,
		isoRecord(primaryDir, len(primary), 2, []byte{0}, stamp7), stamp17)...)
	image = append(image, isoDescriptor(2, label, true, total, 10, jolietL, jolietM,
		isoRecord(jolietDir, len(joliet), 2, []byte{0}, stamp7), stamp17)...)
	terminator := make([]byte, isoSector)
	copy(terminator, "\xffCD001\x01")
	image = append(image, terminator...)
	for _, table := range [][]byte{pathTable(primaryDir, false), pathTable(primaryDir, true),
		pathTable(jolietDir, false), pathTable(jolietDir, true)} {
		image = append(image, append(table, make([]byte, isoSector-len(table))...)...)
	}
	image = append(image, primary...)
	image = append(image, joliet...)
	for _, name := range names {
		data := files[name]
		image = append(image, data...)
		image = append(image, make([]byte, sectors(len(data))*isoSector-len(data))...)
	}
	if len(image) != total*isoSector {
		return nil, fmt.Errorf("ISO image is %d bytes, expected %d", len(image), total*isoSector)
	}
	return image, nil
}

func writeISO(path, label string, files map[string][]byte) (string, error) {
	image, err := buildISO(label, files, time.Now())
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	return path, os.WriteFile(path, image, 0o644)
}
