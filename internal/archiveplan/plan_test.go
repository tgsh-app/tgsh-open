package archiveplan

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
)

// Project the C2 vectors onto history. Skip file decisions, access checks
// and scope selection, which are outside this calculation.
func TestHistoryC2(t *testing.T) {
	var vectors struct {
		Scope    Scope
		Defaults json.RawMessage
		Cases    []struct {
			ID     string
			Input  json.RawMessage
			Expect struct {
				History, Decision, Reason string
				Days                      int
				GapDays                   *int   `json:"gap_days"`
				FirstGap                  string `json:"first_gap"`
				Hours                     *int
				Prior                     *bool `json:"prior_equivalent"`
				Actions                   []Action
			}
		}
	}
	data, err := os.ReadFile("../../docs/contracts/archive-plan-v1/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &vectors); err != nil || len(vectors.Cases) == 0 {
		t.Fatal(err)
	}
	for _, tc := range vectors.Cases {
		var in struct {
			Request
			History, Access, Attachment string
			ScopeMatch                  string   `json:"evidence_scope"`
			Receipt                     bool     `json:"identical_receipt"`
			Ranges                      [][2]int `json:"proven_ranges"`
		}
		for _, raw := range []json.RawMessage{vectors.Defaults, tc.Input} {
			if err := json.Unmarshal(raw, &in); err != nil {
				t.Fatal(err)
			}
		}
		if in.Attachment != "verified" || in.ScopeMatch != "same" || (in.Access != "allowed" && in.Access != "deny_execution") {
			continue
		}
		t.Run(tc.ID, func(t *testing.T) {
			in.Scope = vectors.Scope
			in.Types = nil
			dates, err := archivecalendar.ParseForPlan(in.First, in.Last, in.Timezone)
			if err != nil {
				t.Fatal(err)
			}
			b := dates.Bounds()
			facts := Facts{PriorEquivalent: in.Receipt, ExecutionForbidden: in.Access == "deny_execution"}
			add := func(q string, i archivecalendar.Interval) {
				facts.Evidence = append(facts.Evidence, Evidence{ID: fmt.Sprint(len(facts.Evidence)), Method: "history", At: in.AsOf, Window: UTC(i), Quality: q})
			}
			switch in.History {
			case "proven":
				if b.Start < b.End {
					add("proven", b)
				}
			case "proven_empty":
				add("empty", b)
			case "no_rows", "rows":
			case "claimed", "only_own", "interrupted", "pending":
				add(in.History, b)
			case "imported":
				add("unknown", b)
				facts.Evidence[0].Method = "import"
				facts.Evidence[0].Imported = true
			case "proven_then_interrupted":
				add("proven", b)
				add("interrupted", b)
			case "last_day_missing":
				add("proven", archivecalendar.Interval{Start: b.Start, End: dates.Day(dates.Last).Start})
			case "nine_adjacent":
				for d := dates.Last; !d.Before(dates.First); d = d.AddDate(0, 0, -1) {
					add("proven", dates.Day(d))
				}
			case "overlap":
				for _, days := range in.Ranges {
					add("proven", archivecalendar.Interval{Start: dates.Day(dates.First.AddDate(0, 0, days[0]-1)).Start, End: dates.Day(dates.First.AddDate(0, 0, days[1]-1)).End})
				}
			default:
				t.Fatal(in.History)
			}
			p := History(in.Request, dates, facts)
			want := tc.Expect
			var missing []string
			days := 0
			for d := dates.First; !d.After(dates.Last); d = d.AddDate(0, 0, 1) {
				days++
				w := UTC(dates.Day(d))
				for _, gap := range p.Gaps {
					if w.Start.Before(gap.End) && gap.Start.Before(w.End) {
						missing = append(missing, d.Format(archivecalendar.Layout))
						break
					}
				}
			}
			if want.History != "" && p.History != want.History || want.Decision != "" && p.Decision != want.Decision ||
				want.Reason != "" && !slices.Contains(p.Reasons, want.Reason) || want.Prior != nil && p.PriorEquivalent != *want.Prior ||
				want.Days != 0 && days != want.Days || want.GapDays != nil && len(missing) != *want.GapDays ||
				want.FirstGap != "" && (len(missing) == 0 || missing[0] != want.FirstGap) ||
				want.Hours != nil && b.End-b.Start != int64(*want.Hours)*3600 ||
				want.Actions != nil && len(p.Actions) != len(want.Actions) || p.More ||
				in.History == "nine_adjacent" && len(p.Evidence) != 9 {
				t.Fatalf("got %s %+v, missing %v; want %+v", p.Decision, p.Details, missing, want)
			}
		})
	}
}

func TestHistoryGapsC2(t *testing.T) {
	var fixture Plan
	raw, err := os.ReadFile("../../docs/contracts/archive-plan-v1/gaps.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	r := fixture.Request
	r.Types = nil
	dates, err := archivecalendar.ParseForPlan(r.First, r.Last, r.Timezone)
	if err != nil {
		t.Fatal(err)
	}
	p := History(r, dates, Facts{Evidence: fixture.Evidence})
	if p.Decision != fixture.Decision || p.History != fixture.History || !slices.Equal(p.Covered, fixture.Covered) ||
		!slices.Equal(p.Gaps, fixture.Gaps) || len(p.Actions) != 1 || p.Actions[0].Kind != "read" ||
		!slices.Equal(p.Actions[0].Windows, fixture.Actions[0].Windows) {
		t.Fatalf("%s %+v", p.Decision, p.Details)
	}
}

func TestHistoryInsideDayAndOpenDay(t *testing.T) {
	dates, err := archivecalendar.ParseForPlan("2026-03-29", "2026-03-31", "Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	day := dates.Day(dates.First)
	a, b := day.Start+60, day.Start+120
	now := time.Unix(day.End+3600, 0).UTC()
	f := Facts{Claims: []archivecalendar.Interval{{Start: a, End: b - 1}}}
	for j, w := range []archivecalendar.Interval{{Start: b, End: day.End}, {Start: day.Start - 100, End: a}} {
		f.Evidence = append(f.Evidence, Evidence{ID: fmt.Sprint(j), Quality: "proven", Window: UTC(w), At: now})
	}
	p := History(Request{AsOf: now}, dates, f)
	if p.Decision != "work" || len(p.Covered) != 2 || p.Covered[0].Start.Unix() != day.Start ||
		len(p.Gaps) != 2 || p.Gaps[0] != UTC(archivecalendar.Interval{Start: a, End: b}) ||
		len(p.Actions) != 2 || p.Actions[0].Kind != "read" || p.Actions[1].Kind != "verify" ||
		!slices.Equal(p.Actions[0].Windows, []Window{UTC(archivecalendar.Interval{Start: b - 1, End: b})}) ||
		!slices.Equal(p.Actions[1].Windows, []Window{UTC(archivecalendar.Interval{Start: a, End: b - 1})}) ||
		!slices.Contains(p.Reasons, "incomplete_day") || !slices.Contains(p.Reasons, "future") {
		t.Fatalf("%s %+v", p.Decision, p.Details)
	}
}

func TestHistoryRefusalAndCalendarCompatibility(t *testing.T) {
	if _, err := archivecalendar.Parse("2011-12-30", "2011-12-30", "Pacific/Apia"); err == nil {
		t.Fatal("live dates must still require positive duration")
	}
	dates, err := archivecalendar.ParseForPlan("2026-01-01", "2026-01-01", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	w := UTC(dates.Bounds())
	req := Request{AsOf: w.End}
	e := Evidence{ID: "private", Method: "history", At: w.End, Quality: "empty", Window: w}
	reversed := e
	reversed.Window = Window{Start: w.End, End: w.Start}
	for _, evidence := range [][]Evidence{{e, e}, {reversed}} {
		p := History(req, dates, Facts{Evidence: evidence})
		data, err := json.Marshal(p)
		if err != nil || string(data) != `{"version":"archive-plan/1","decision":"refused","reason":"unavailable_store"}` {
			t.Fatalf("refusal %s %v", data, err)
		}
	}
}
