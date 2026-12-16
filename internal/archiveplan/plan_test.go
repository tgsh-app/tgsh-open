package archiveplan

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
)

// Refusals and scope selection belong to the SQLite and CLI adapters.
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
		if in.Access != "allowed" && in.Access != "deny_execution" {
			continue
		}
		t.Run(tc.ID, func(t *testing.T) {
			in.Scope = vectors.Scope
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
			document := &Catalog{ExpectedKnown: true, Items: map[string]FileCheck{}}
			switch in.Attachment {
			case "unknown_total":
				document.ExpectedKnown = false
			case "video_unsupported":
				in.Types = append(in.Types, "video")
				document.Items["item"] = FileCheck{State: "verified"}
			case "verified", "missing", "damaged", "unavailable", "unverified":
				document.Items["item"] = FileCheck{State: in.Attachment, Fetchable: true}
			default:
				t.Fatal(in.Attachment)
			}
			facts.Catalogs = map[string]*Catalog{"document": document}
			if in.ScopeMatch != "same" {
				facts = Facts{}
			}
			p := History(in.Request, dates, facts)
			if p.Details == nil || len(p.Files) != len(in.Types) {
				t.Fatal(p)
			}
			if in.Attachment == "verified" {
				historyOnly := in.Request
				historyOnly.Types = nil
				old := History(historyOnly, dates, facts)
				if old.Decision != p.Decision || old.History != p.History || old.PriorEquivalent != p.PriorEquivalent ||
					!slices.Equal(old.Covered, p.Covered) || !slices.Equal(old.Gaps, p.Gaps) ||
					old.Files == nil || len(old.Files) != 0 || old.Request.Types == nil || len(old.Request.Types) != 0 {
					t.Fatalf("history-only plan %s %+v", old.Decision, old.Details)
				}
			}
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

func TestPlanFileExamplesC2(t *testing.T) {
	for _, name := range []string{"satisfied", "gaps", "missing-file"} {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile("../../docs/contracts/archive-plan-v1/" + name + ".json")
			if err != nil {
				t.Fatal(err)
			}
			var want Plan
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatal(err)
			}
			r := want.Request
			dates, err := archivecalendar.ParseForPlan(r.First, r.Last, r.Timezone)
			if err != nil {
				t.Fatal(err)
			}
			doc := FileCheck{State: "verified"}
			if name == "missing-file" {
				doc = FileCheck{State: "missing", Fetchable: true}
			}
			facts := Facts{Evidence: slices.Clone(want.Evidence), Catalogs: map[string]*Catalog{
				"photo":    {ExpectedKnown: name != "gaps", Items: map[string]FileCheck{"photo": {State: "verified"}}},
				"document": {ExpectedKnown: name != "gaps", Items: map[string]FileCheck{"observation-3/item-4": doc}},
			}}
			got := History(r, dates, facts)
			want.Source = "open"
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %s %+v, want %s %+v", got.Decision, got.Details, want.Decision, want.Details)
			}
		})
	}
}

func TestPlanFilePolicyAndPreservation(t *testing.T) {
	dates, err := archivecalendar.ParseForPlan("2026-01-01", "2026-01-01", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	w := UTC(dates.Bounds())
	req := Request{AsOf: w.End, Mode: "repeat", Types: []string{"document"}}
	c := &Catalog{ExpectedKnown: true, Items: map[string]FileCheck{}}
	facts := Facts{Catalogs: map[string]*Catalog{"document": c}, PriorEquivalent: true}
	for _, state := range []string{"damaged", "missing", "unverified", "unavailable"} {
		c.Items["same"] = FileCheck{State: state, Fetchable: true}
		p := History(req, dates, facts)
		if p.PriorEquivalent || p.Decision == "reused" || slices.Contains(p.Reasons, "prior_equivalent") {
			t.Fatal(state, p)
		}
	}
	facts.Evidence = []Evidence{{ID: "a", At: w.End, Window: w, Quality: "proven"}}
	c.Items["same"] = FileCheck{State: "missing", Fetchable: true}
	c.Items["other"] = FileCheck{State: "damaged", Fetchable: true}
	p := History(req, dates, facts)
	if p.Decision != "work" || len(p.Actions) != 1 || !slices.Equal(p.Actions[0].Files, []string{"other", "same"}) {
		t.Fatal(p)
	}
	facts.ExecutionForbidden = true
	p = History(req, dates, facts)
	if p.Decision != "blocked" || p.History != "complete" || p.PriorEquivalent || len(p.Actions) != 0 || !slices.Contains(p.Reasons, "forbidden") {
		t.Fatal(p)
	}
	c.Items = nil
	if p := History(req, dates, facts); p.Decision != "satisfied" || !p.Files[0].ExpectedKnown {
		t.Fatal(p)
	}
	facts.Catalogs = nil
	if p := History(req, dates, facts); p.Decision != "blocked" || p.PriorEquivalent || p.Files[0].ExpectedKnown {
		t.Fatal(p)
	}
	for _, kinds := range [][]string{{""}, {"photo", "photo"}, {"audio"}} {
		req.Types = kinds
		if p := History(req, dates, facts); p != Refuse("invalid_input") {
			t.Fatal(p)
		}
	}
}
