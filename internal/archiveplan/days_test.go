package archiveplan

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
)

func TestReadDays(t *testing.T) {
	r := Request{First: "2026-03-07", Last: "2026-03-10", Timezone: "America/New_York", AsOf: time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)}
	dates, err := archivecalendar.Parse(r.First, r.Last, r.Timezone)
	if err != nil || !dates.UniqueMidnights() {
		t.Fatal(err)
	}
	middle := dates.Day(dates.First.AddDate(0, 0, 1))
	if middle.End-middle.Start != 23*3600 {
		t.Fatal(middle)
	}
	for _, tc := range []struct {
		delta int64
		want  []string
	}{
		{0, []string{"2026-03-08", "2026-03-09"}},
		{1, []string{"2026-03-09"}},
		{-1, []string{"2026-03-08", "2026-03-09"}},
	} {
		proof := Evidence{ID: "first", At: r.AsOf, Quality: "empty", Window: UTC(archivecalendar.Interval{Start: dates.Bounds().Start, End: middle.Start + tc.delta})}
		p := History(r, dates, Facts{Evidence: []Evidence{proof}})
		if got := slices.Sorted(maps.Keys(p.ReadDays(dates))); !slices.Equal(got, tc.want) {
			t.Fatalf("%v: %v", tc, got)
		}
	}
}

func TestAmbiguousOrMissingMidnight(t *testing.T) {
	for day, zone := range map[string]string{"2018-11-04": "America/Sao_Paulo", "2020-11-01": "America/Havana"} {
		d, err := archivecalendar.Parse(day, day, zone)
		if err != nil || d.UniqueMidnights() {
			t.Fatalf("%v %v", day, err)
		}
	}
}

func TestReadDaysRejectsWidenedAction(t *testing.T) {
	r := Request{First: "2026-04-11", Last: "2026-04-12", Timezone: "Asia/Novosibirsk", AsOf: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)}
	dates, err := archivecalendar.Parse(r.First, r.Last, r.Timezone)
	if err != nil {
		t.Fatal(err)
	}
	proof := Evidence{ID: "first", At: r.AsOf, Quality: "proven", Window: UTC(dates.Day(dates.First))}
	p := History(r, dates, Facts{Evidence: []Evidence{proof}})
	p.Actions[0].Windows = []Window{UTC(dates.Bounds())}
	if got := slices.Sorted(maps.Keys(p.ReadDays(dates))); !slices.Equal(got, []string{r.Last}) {
		t.Fatal(got)
	}
	p.More = true
	if len(p.ReadDays(dates)) != 0 {
		t.Fatal("accepted incomplete plan")
	}
}
