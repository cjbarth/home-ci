package homeci

// Read-only base inventory and refresh policy.

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/cjbarth/home-ci/guest"
)

const daySeconds = 86400

// recipeSources is the code that builds a base: a change to it rebuilds the
// bases that it builds.
//
//go:embed hyperv.go tart.go qemu.go seeds.go iso9660.go
var recipeSources embed.FS

// recipeDigest is the digest of what builds a base: the code, the guest files
// and the setup scripts.
func recipeDigest(baseID string, scripts []Script) (string, error) {
	base := Bases[baseID]
	var files []Script
	for _, name := range []string{base.Backend + ".go", "seeds.go", "iso9660.go"} {
		data, err := recipeSources.ReadFile(name)
		if err != nil {
			return "", err
		}
		files = append(files, Script{name, data})
	}
	for _, name := range GuestFiles[base.OS] {
		data, err := guest.Files.ReadFile(name)
		if err != nil {
			return "", err
		}
		files = append(files, Script{name, data})
	}
	files = append(files, scripts...)
	digest := sha256.New()
	for _, file := range files {
		content := sha256.Sum256(bytes.ReplaceAll(file.Data, []byte("\r\n"), []byte("\n")))
		digest.Write([]byte(file.Name + "\x00"))
		digest.Write(content[:])
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func weekStart(now float64, zone *time.Location) time.Time {
	t := time.Unix(int64(now), 0).In(zone)
	back := (int(t.Weekday()) + 6) % 7
	return time.Date(t.Year(), t.Month(), t.Day()-back, 0, 0, 0, 0, zone)
}

func weekSlot(monday time.Time) int {
	_, week := monday.ISOWeek()
	return week % RefreshSlots
}

// Schedule is when a host rebuilds its images. Each image has its own week of
// every RefreshSlots, shifted by Week on this host. The rebuild is due from the
// start of weekday Night of that week (0 is Monday) and starts in the first
// maintenance hours after it. install picks both at random, so that hosts that
// serve the same image rebuild it at different times.
type Schedule struct {
	Week, Night int
	Zone        *time.Location // nil: the host's time zone
}

var weekdays = []string{"Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"}

func (s Schedule) zone() *time.Location {
	if s.Zone != nil {
		return s.Zone
	}
	return time.Local
}

func (s Schedule) night(monday time.Time) time.Time {
	return time.Date(monday.Year(), monday.Month(), monday.Day()+s.Night, 0, 0, 0, 0, s.zone())
}

func (s Schedule) slot(baseID string) int { return (Bases[baseID].RefreshSlot + s.Week) % RefreshSlots }

// since is the start of the last night assigned to an image's rebuild, a
// night missed while the host was off included.
func (s Schedule) since(baseID string, now float64) time.Time {
	at := time.Unix(int64(now), 0)
	for monday := weekStart(now, s.zone()); ; monday = monday.AddDate(0, 0, -7) {
		if night := s.night(monday); weekSlot(monday) == s.slot(baseID) && !night.After(at) {
			return night
		}
	}
}

// next is the start of the next night assigned to an image's rebuild.
func (s Schedule) next(baseID string, now float64) time.Time {
	at := time.Unix(int64(now), 0)
	for monday := weekStart(now, s.zone()); ; monday = monday.AddDate(0, 0, 7) {
		if night := s.night(monday); weekSlot(monday) == s.slot(baseID) && night.After(at) {
			return night
		}
	}
}

func (s Schedule) due(baseID string, record Record, now float64) bool {
	return num(record, "built_at") < float64(s.since(baseID, now).Unix())
}

// rebuildDate is when an image is next rebuilt on schedule, as the image
// tables show it.
func (s Schedule) rebuildDate(baseID string, record Record, now float64) string {
	if s.due(baseID, record, now) {
		return "due"
	}
	return s.next(baseID, now).Format("Mon Jan 2")
}

// upstream is the digest of an image's current source, as its record keeps it.
func upstream(baseID string) (Record, error) {
	base := Bases[baseID]
	switch base.OS {
	case "linux":
		arch := base.Arch
		if arch == "x64" {
			arch = "amd64"
		}
		return ubuntuSource(arch)
	case "windows":
		_, sha, err := currentWindowsISO(base.Arch)
		if err != nil {
			return nil, err
		}
		return Record{"iso_sha256": sha}, nil
	}
	return macosSource()
}

// upstreamOf is upstream; tests replace it.
var upstreamOf = upstream

// ImageStatus is a row of check-updates.
type ImageStatus struct {
	BaseID      string
	AgeDays     int // -1: unknown
	Notes       []string
	Missing     bool
	Due         bool
	CheckFailed bool
	Rebuild     string // the next scheduled rebuild; empty: none
}

// inspect reads the state of this host's images; online also asks each
// image's source whether it changed.
func inspect(ctl *Controller, online bool) ([]ImageStatus, error) {
	records, err := ctl.BaseRecords()
	if err != nil {
		return nil, err
	}
	now := ctl.Clock()
	var result []ImageStatus
	for _, baseID := range hostBases() {
		record := records[baseID]
		present := false
		if record != nil {
			backend, err := ctl.Backend(baseID)
			if err == nil {
				present, err = backend.BaseOK(record)
			}
			if err != nil {
				result = append(result, ImageStatus{BaseID: baseID, AgeDays: -1, Notes: []string{"Unknown: " + err.Error()},
					CheckFailed: true})
				continue
			}
		}
		if !present {
			result = append(result, ImageStatus{BaseID: baseID, AgeDays: -1, Notes: []string{"Missing"}, Missing: true})
			continue
		}
		age := -1
		if has(record, "built_at") {
			age = max(0, int((now-num(record, "built_at"))/daySeconds))
		}
		var notes []string
		due := ctl.Schedule.due(baseID, record, now)
		if due {
			notes = append(notes, "Scheduled rebuild due")
		}
		if retry := num(record, "refresh_retry_after"); retry > now {
			notes = append(notes, "Automatic retry after "+time.Unix(int64(retry), 0).UTC().Format("2006-01-02 15:04")+" UTC")
		}
		current := ""
		scripts, err := ctl.SetupScripts(baseID)
		if err == nil {
			current, err = recipeDigest(baseID, scripts)
		}
		if err != nil {
			notes = append(notes, "Setup script unreadable: "+err.Error())
		}
		if recipe := str(record, "recipe_sha256"); recipe == "" {
			notes = append(notes, "Recipe not recorded")
		} else if current != "" && recipe != current {
			notes = append(notes, "Configuration changed")
			due = true
		}
		if age < 0 {
			notes = append(notes, "Age unknown")
		}
		failed := false
		if online {
			source, err := upstreamOf(baseID)
			if err != nil {
				notes = append(notes, "Upstream unknown: "+err.Error())
				failed = true
			} else {
				// A record with no digest cannot prove that its source is current.
				recorded, changed := true, false
				for key, value := range source {
					if !has(record, key) {
						recorded = false
					} else if fmt.Sprint(record[key]) != fmt.Sprint(value) {
						changed = true
					}
				}
				switch {
				case !recorded:
					notes = append(notes, "Source not recorded")
				case changed:
					notes = append(notes, "Update available")
					due = true
				default:
					notes = append(notes, "Upstream unchanged")
				}
			}
		} else {
			notes = append(notes, "Upstream not checked")
		}
		if online && len(notes) == 1 && notes[0] == "Upstream unchanged" {
			notes = []string{"Current (source and recipe)"}
		}
		result = append(result, ImageStatus{BaseID: baseID, AgeDays: age, Notes: notes, Due: due, CheckFailed: failed,
			Rebuild: ctl.Schedule.rebuildDate(baseID, record, now)})
	}
	return result, nil
}

func showImages(out io.Writer, rows []ImageStatus) {
	fmt.Fprintf(out, "%-14s %4s  %-10s  Status\n", "Image", "Age", "Rebuild")
	for _, row := range rows {
		age, rebuild := "-", row.Rebuild
		if row.AgeDays >= 0 {
			age = fmt.Sprintf("%dd", row.AgeDays)
		}
		if rebuild == "" {
			rebuild = "-"
		}
		fmt.Fprintln(out, hang(fmt.Sprintf("%-14s %4s  %-10s  %s", row.BaseID, age, rebuild,
			strings.Join(row.Notes, "; ")), 33))
	}
}
