package homeci

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"
)

type freshnessTest struct {
	t       *testing.T
	record  Record
	backend *fakeBackend
	ctl     *Controller
	now     float64
}

func newFreshnessTest(t *testing.T) *freshnessTest {
	f := &freshnessTest{t: t, now: isoDay(2026, 50, 2), backend: newFakeBackend(0)}
	digest, err := recipeDigest("ubuntu-x64", nil)
	must(t, err)
	f.record = Record{"built_at": f.now, "name": "base", "sha256": "a", "recipe_sha256": digest}
	f.backend.bases["base"] = true
	ctl, err := NewController(t.TempDir(), nil, map[string]Backend{"hyperv": f.backend}, nil, nil, nil)
	must(t, err)
	ctl.Clock, ctl.Schedule.Zone = func() float64 { return f.now }, time.UTC
	f.ctl = ctl
	savedBases, savedUpstream := hostBases, upstreamOf
	hostBases = func() []string { return []string{"ubuntu-x64"} }
	t.Cleanup(func() { hostBases, upstreamOf = savedBases, savedUpstream })
	return f
}

func (f *freshnessTest) inspect(online bool) ImageStatus {
	f.t.Helper()
	must(f.t, saveJSON(f.ctl.BasesFile, map[string]Record{"ubuntu-x64": f.record}))
	rows, err := inspect(f.ctl, online)
	must(f.t, err)
	return rows[0]
}

func upstreamAnswer(source Record, err error) func(string) (Record, error) {
	return func(string) (Record, error) { return source, err }
}

func TestCurrent(t *testing.T) {
	f := newFreshnessTest(t)
	upstreamOf = upstreamAnswer(Record{"sha256": "a"}, nil)
	row := f.inspect(true)
	if row.Due || !reflect.DeepEqual(row.Notes, []string{"Current (source and recipe)"}) {
		t.Fatalf("row %+v", row)
	}
}

func TestChangedSourceIsDue(t *testing.T) {
	f := newFreshnessTest(t)
	upstreamOf = upstreamAnswer(Record{"sha256": "b"}, nil)
	row := f.inspect(true)
	if !row.Due || !slices.Contains(row.Notes, "Update available") {
		t.Fatalf("row %+v", row)
	}
}

func TestRotationDueWithoutNetwork(t *testing.T) {
	f := newFreshnessTest(t)
	f.now = isoDay(2027, 5, 1)
	upstreamOf = func(string) (Record, error) { t.Fatal("asked upstream"); return nil, nil }
	if row := f.inspect(false); !row.Due {
		t.Fatalf("row %+v", row)
	}
}

func TestISOYearBoundaryAndMissedWeek(t *testing.T) {
	f := newFreshnessTest(t)
	if Bases["ubuntu-x64"].RefreshSlot != 0 {
		t.Fatal("ubuntu-x64 moved slot")
	}
	january, utc := isoDay(2027, 1, 1), Schedule{Zone: time.UTC}
	if year, week := utc.since("ubuntu-x64", january).ISOWeek(); year != 2026 || week != 50 {
		t.Fatalf("since %d-W%d", year, week)
	}
	if utc.due("ubuntu-x64", f.record, january) {
		t.Fatal("due in January")
	}
	if !utc.due("ubuntu-x64", f.record, isoDay(2027, 6, 1)) {
		t.Fatal("not due in February")
	}
}

func TestAHostsScheduleShiftsTheWeekAndPicksTheNight(t *testing.T) {
	// ubuntu-x64 has slot 0; shifted by 1 it is rebuilt in weeks 46 and 51 of
	// 2026, then in week 1 of 2027 (2026 has 53 weeks), from Wednesday.
	s, at := Schedule{Week: 1, Night: 2, Zone: time.UTC}, func(t float64) time.Time { return time.Unix(int64(t), 0) }
	if got := s.since("ubuntu-x64", isoDay(2026, 51, 5)); !got.Equal(at(isoDay(2026, 51, 3))) {
		t.Fatalf("since on Friday of week 51: %s", got)
	}
	if got := s.since("ubuntu-x64", isoDay(2026, 51, 2)); !got.Equal(at(isoDay(2026, 46, 3))) {
		t.Fatalf("since on Tuesday of week 51: %s", got)
	}
	if got := s.next("ubuntu-x64", isoDay(2026, 51, 2)); !got.Equal(at(isoDay(2026, 51, 3))) {
		t.Fatalf("next on Tuesday of week 51: %s", got)
	}
	built := Record{"built_at": isoDay(2026, 51, 4)}
	if s.due("ubuntu-x64", built, isoDay(2026, 51, 5)) || s.rebuildDate("ubuntu-x64", built, isoDay(2026, 51, 5)) !=
		"Wed Jan 6" {
		t.Fatalf("after the rebuild: next %s", s.rebuildDate("ubuntu-x64", built, isoDay(2026, 51, 5)))
	}
	if !s.due("ubuntu-x64", Record{"built_at": isoDay(2026, 50, 1)}, isoDay(2026, 51, 5)) {
		t.Fatal("not due after its night")
	}
}

func TestTheScheduleSetting(t *testing.T) {
	if s, err := settingsSchedule(Record{}); err != nil || s.Week != 0 || s.Night != 0 {
		t.Fatalf("no setting: %+v %v", s, err)
	}
	if s, err := settingsSchedule(Record{"refresh": map[string]any{"week": 4.0, "night": 6.0}}); err != nil ||
		s.Week != 4 || s.Night != 6 {
		t.Fatalf("set: %+v %v", s, err)
	}
	for _, bad := range []map[string]any{{"week": 5.0}, {"night": 7.0}, {"week": -1.0}, {"week": 1.5}} {
		if _, err := settingsSchedule(Record{"refresh": bad}); err == nil {
			t.Fatalf("%v accepted", bad)
		}
	}
	settings := Record{}
	if !pickSchedule(settings) || pickSchedule(settings) {
		t.Fatal("picked other than once")
	}
	if _, err := settingsSchedule(settings); err != nil {
		t.Fatal(err)
	}
}

func TestOneSlotPerBase(t *testing.T) {
	slots := map[int]bool{}
	for _, base := range Bases {
		slots[base.RefreshSlot] = true
	}
	if len(slots) != RefreshSlots || len(Bases) != RefreshSlots {
		t.Fatalf("slots %v", slots)
	}
}

func TestChangedRecipeIsDue(t *testing.T) {
	f := newFreshnessTest(t)
	f.record["recipe_sha256"] = "old"
	if row := f.inspect(false); !row.Due || !slices.Contains(row.Notes, "Configuration changed") {
		t.Fatalf("row %+v", row)
	}
}

func TestMissingRecipeDoesNotForceRebuild(t *testing.T) {
	f := newFreshnessTest(t)
	delete(f.record, "recipe_sha256")
	if row := f.inspect(false); row.Due || !slices.Contains(row.Notes, "Recipe not recorded") {
		t.Fatalf("row %+v", row)
	}
}

func TestFailedCheckIsNotAnUpdate(t *testing.T) {
	f := newFreshnessTest(t)
	upstreamOf = upstreamAnswer(nil, errors.New("timed out"))
	if row := f.inspect(true); !row.CheckFailed || row.Due {
		t.Fatalf("row %+v", row)
	}
}

func TestMissingVMIsNotARefresh(t *testing.T) {
	f := newFreshnessTest(t)
	clear(f.backend.bases)
	if row := f.inspect(false); !row.Missing || row.Due {
		t.Fatalf("row %+v", row)
	}
}

func TestTheRecipeCoversTheBackendSeedsAndGuestFiles(t *testing.T) {
	for _, baseID := range BaseOrder {
		if _, err := recipeDigest(baseID, nil); err != nil {
			t.Fatalf("%s: %v", baseID, err)
		}
	}
	linux, _ := recipeDigest("ubuntu-x64", nil)
	arm, _ := recipeDigest("ubuntu-arm64", nil)
	if linux == arm {
		t.Fatal("two backends share a recipe")
	}
}
