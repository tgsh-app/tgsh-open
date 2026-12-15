package folderinventory

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open"
)

func TestEvidenceC1DecisionCases(t *testing.T) {
	data, err := os.ReadFile("../../docs/contracts/folder-evidence-v2/decision-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		Defaults map[string]json.RawMessage `json:"defaults"`
		Cases    []struct {
			Name    string                     `json:"case"`
			Flags   []string                   `json:"flags"`
			Input   map[string]json.RawMessage `json:"input"`
			Outcome string                     `json:"outcome"`
			Reasons []string                   `json:"reasons"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors.Cases) != 35 {
		t.Fatalf("review new C1 rows: %d", len(vectors.Cases))
	}
	for _, v := range vectors.Cases {
		t.Run(v.Name, func(t *testing.T) {
			input := map[string]json.RawMessage{}
			for k, value := range vectors.Defaults {
				input[k] = value
			}
			for k, value := range v.Input {
				input[k] = value
			}
			encoded, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			var state struct {
				EvidenceFact
				Scope   string `json:"scope"`
				Listed  bool   `json:"listed"`
				Pinned  bool   `json:"pinned"`
				Include bool   `json:"include"`
				Exclude bool   `json:"exclude"`
			}
			if err := json.Unmarshal(encoded, &state); err != nil {
				t.Fatal(err)
			}
			key := "chat/7"
			rule := DecisionRule{Known: true, Flags: v.Flags}
			if state.Pinned {
				rule.Pinned = []string{key}
			}
			if state.Include {
				rule.Include = []string{key}
			}
			if state.Exclude {
				rule.Exclude = []string{key}
			}
			fact := &state.EvidenceFact
			fact.Key, fact.ListedAt = key, new("2026-01-01T10:00:00Z")
			if !state.Listed {
				fact = nil
			}
			got := Decide(rule, state.Scope, key, fact)
			if got.Outcome != v.Outcome || !reflect.DeepEqual(got.Reasons, uniqueStrings(slices.Clone(v.Reasons))) {
				t.Fatalf("got %+v; want %s %v", got, v.Outcome, v.Reasons)
			}
		})
	}
}

func decisionSnapshot(scope string) Snapshot {
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	s := Snapshot{ObservedAt: at, Complete: true, Folders: []Folder{{ID: 2, Kind: "ordinary", Status: inventory.Complete, Rules: Rules{Groups: true}}}}
	if scope != "unavailable" {
		s.DialogScan = &DialogScan{Main: ScanStatus{Status: inventory.Complete}, Archive: ScanStatus{Status: inventory.Complete}}
		if scope == "partial" {
			s.DialogScan.Archive = ScanStatus{Status: inventory.Partial, Reason: inventory.ReadError}
		}
	}
	dialogs := map[inventory.Key]Dialog{}
	if scope != "unavailable" {
		for _, typ := range []string{"user", "chat", "channel"} {
			key := inventory.Key{PeerType: typ, PeerID: "7"}
			category := map[string]string{"user": "direct", "chat": "group", "channel": "broadcast"}[typ]
			dialogs[key] = Dialog{Facts: Fact{ListedAt: at, ObservedAt: at, Category: &category, Archived: new(false), UnreadCount: new(0), Conflicts: []string{}}}
		}
	}
	if scope != "unavailable" {
		s.Folders[0].Members = []Member{{Key: inventory.Key{PeerType: "chat", PeerID: "7"}, Kind: "group", Evidence: "category"}}
	}
	s.Evidence = RetainEvidence("101", at.Add(-time.Second), at.Add(-time.Millisecond), s, dialogs)
	return s
}

func TestEvidenceC1ScopeCompletenessAndTypedKeys(t *testing.T) {
	for _, scope := range []string{"complete", "partial", "unavailable"} {
		t.Run(scope, func(t *testing.T) {
			s := decisionSnapshot(scope)
			before, _ := json.Marshal(s.Evidence)
			doc, err := ExportEvidence("101", &s)
			if err != nil {
				t.Fatal(err)
			}
			if doc.Scope != scope || doc.Folders[0].Complete != (scope == "complete") {
				t.Fatalf("scope: %+v", doc)
			}
			if scope != "unavailable" && !reflect.DeepEqual(doc.Folders[0].Members, []string{"chat/7"}) {
				t.Fatalf("typed keys merged: %+v", doc)
			}
			s.Folders[0].Rules = Rules{Include: []RulePeer{{Key: inventory.Key{PeerType: "chat", PeerID: "7"}}}}
			doc, err = ExportEvidence("101", &s)
			if err != nil || doc.Folders[0].Complete != (scope != "unavailable") {
				t.Fatalf("explicit-only partial: %+v, %v", doc, err)
			}
			again, err := ExportEvidence("101", &s)
			if err != nil || !reflect.DeepEqual(doc, again) {
				t.Fatal("repeat changed evidence")
			}
			after, _ := json.Marshal(s.Evidence)
			if string(before) != string(after) {
				t.Fatal("export mutated evidence")
			}
		})
	}
	s := decisionSnapshot("complete")
	s.Evidence.Facts = []Fact{}
	s.Folders[0].Members = []Member{}
	doc, err := ExportEvidence("101", &s)
	if err != nil || !doc.Folders[0].Complete || len(doc.Facts) != 0 {
		t.Fatalf("complete empty: %+v, %v", doc, err)
	}
	missing, err := ExportEvidence("101", nil)
	if err != nil || missing.Scope != "unavailable" || missing.ScopeAt != nil || len(missing.Folders) != 0 || missing.Link != "unknown" {
		t.Fatalf("missing observation: %+v, %v", missing, err)
	}
}

func TestEvidenceC1LegacyMissingAndExplicitConflict(t *testing.T) {
	s := decisionSnapshot("complete")
	key := inventory.Key{PeerType: "chat", PeerID: "7"}
	s.Folders[0].Members = []Member{{Key: key, Kind: "group", Evidence: "category"}}
	s.Evidence = nil
	explanation, err := ExplainEvidence("101", s, 2, &key)
	if err != nil {
		t.Fatal(err)
	}
	d := explanation.Details[0]
	if !d.ReportedMember || d.Outcome != "unknown" || d.Listing != "not_retained" || !slices.Contains(d.Reasons, "not_retained") || len(explanation.Evidence.Facts) != 0 {
		t.Fatalf("legacy result became invented facts: %+v", explanation)
	}
	s = decisionSnapshot("complete")
	s.Folders[0].Members = []Member{}
	s.Folders[0].Rules = Rules{Pinned: []RulePeer{{Key: key}}, Include: []RulePeer{{Key: key}}, Exclude: []RulePeer{{Key: key}}}
	doc, err := ExportEvidence("101", &s)
	if err != nil || doc.Folders[0].Complete || !slices.Contains(doc.Folders[0].Reasons, "conflict") || len(doc.Folders[0].Members) != 0 || len(doc.Folders[0].Unknown) != 0 {
		t.Fatalf("reference conflict: %+v, %v", doc, err)
	}
	s.Folders[0].Rules = Rules{Include: []RulePeer{{Key: inventory.Key{PeerType: "user", PeerID: "8"}}}}
	doc, err = ExportEvidence("101", &s)
	if err != nil || len(doc.Folders[0].Unknown) != 1 || doc.Folders[0].Unknown[0].Reasons[0] != "explicit_outside_scope" {
		t.Fatalf("unseen explicit: %+v, %v", doc, err)
	}
}

func TestEvidenceC1ExactMissingFieldsAndMissingMetadata(t *testing.T) {
	s := decisionSnapshot("complete")
	key := inventory.Key{PeerType: "chat", PeerID: "7"}
	s.Folders[0].Rules.ExcludeRead = true
	e, err := ExplainEvidence("101", s, 2, &key)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(e.Details[0].Missing, []string{"mention", "unread_mark"}) {
		t.Fatalf("zero became absent: %+v", e.Details)
	}
	for i := range s.Evidence.Facts {
		if s.Evidence.Facts[i].Key == key {
			s.Evidence.Facts[i].Category = nil
		}
	}
	s.Folders[0].Rules.ExcludeRead = false
	e, err = ExplainEvidence("101", s, 2, &key)
	if err != nil || e.Details[0].Outcome != "unknown" || !slices.Contains(e.Details[0].Reasons, "missing_category") {
		t.Fatalf("typed group key invented metadata: %+v, %v", e, err)
	}
	absent := inventory.Key{PeerType: "chat", PeerID: "8"}
	e, err = ExplainEvidence("101", s, 2, &absent)
	if err != nil || e.Details[0].Listing != "absent" || e.Details[0].Fact != nil || !slices.Contains(e.Details[0].Reasons, "not_listed") {
		t.Fatalf("absent key became empty card: %+v, %v", e, err)
	}
}

func TestEvidenceC1RejectsBindingsAndAmbiguousRules(t *testing.T) {
	s := decisionSnapshot("complete")
	if _, err := ExportEvidence("202", &s); err == nil {
		t.Fatal("foreign owner")
	}
	s.Evidence.Facts[0].ObservedAt = s.ObservedAt.Add(time.Nanosecond)
	if _, err := ExportEvidence("101", &s); err == nil {
		t.Fatal("future fact")
	}
	s = decisionSnapshot("complete")
	s.Folders = append(s.Folders, s.Folders[0])
	if _, err := ExportEvidence("101", &s); err == nil {
		t.Fatal("duplicate folder ID")
	}
	s = decisionSnapshot("complete")
	s.Folders[0].Rules.Exclude = []RulePeer{{Constructor: "unsupported"}}
	doc, err := ExportEvidence("101", &s)
	if err != nil || doc.Folders[0].RuleKnown || doc.Folders[0].Complete || !slices.Contains(doc.Folders[0].Reasons, "unmapped_reference") {
		t.Fatalf("unmapped reference: %+v, %v", doc, err)
	}
}

func TestEvidenceC1MissingListingTimeAndUnknownRule(t *testing.T) {
	fact := &EvidenceFact{Key: "chat/7", ObservedAt: new("2026-01-01T10:00:00Z"), Category: new("group")}
	for _, rule := range []DecisionRule{
		{Known: true, Flags: []string{"groups"}},
		{Known: true, Pinned: []string{"chat/7"}},
	} {
		d := Decide(rule, "complete", "chat/7", fact)
		if d.Outcome != "unknown" || !reflect.DeepEqual(d.Reasons, []string{"missing_time"}) {
			t.Fatalf("missing listing time: %+v", d)
		}
	}
	fact.ListedAt = fact.ObservedAt
	d := Decide(DecisionRule{Known: false, Flags: []string{}}, "complete", "chat/7", fact)
	if d.Outcome != "unknown" || !reflect.DeepEqual(d.Reasons, []string{"unknown_rule"}) {
		t.Fatalf("unknown rule became empty rule: %+v", d)
	}
}

func TestEvidenceC1ReferencesWithoutState(t *testing.T) {
	key := "user/7"
	fact := &EvidenceFact{Key: key, ListedAt: new("2026-01-01T10:00:00Z"), Origin: "key_only"}
	for _, rule := range []DecisionRule{{Known: true, Pinned: []string{key}}, {Known: true, Include: []string{key}}} {
		d := Decide(rule, "complete", key, fact)
		if d.Outcome != "member" || len(d.Missing) != 0 {
			t.Fatalf("explicit member required a state card: %+v", d)
		}
	}
	d := Decide(DecisionRule{Known: true, Exclude: []string{key}}, "unavailable", key, nil)
	if d.Outcome != "excluded" || !reflect.DeepEqual(d.Reasons, []string{"exclude"}) {
		t.Fatalf("known exclusion depended on missing list: %+v", d)
	}
}
