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

func TestFolderEvidenceMergeConflictsAreSticky(t *testing.T) {
	a := Fact{Key: inventory.Key{PeerType: "chat", PeerID: "7"}, Category: new("group"), Archived: new(false),
		Muted: new(false), UnreadCount: new(0), UnreadMark: new(false), Mention: new(false), Conflicts: []string{}}
	b := Fact{Key: a.Key, Category: new("broadcast"), Archived: new(true), Muted: new(true),
		UnreadCount: new(1), UnreadMark: new(true), Mention: new(true), Conflicts: []string{}}
	fields := []string{"archived", "category", "mention", "muted", "unread_count", "unread_mark"}
	for _, order := range [][]Fact{{a, b, a}, {b, a, b}, {a, {Key: a.Key}, b}, {{Key: a.Key}, a, b}} {
		got := order[0]
		for _, next := range order[1:] {
			got = MergeFacts(got, next)
		}
		if got.Category != nil || got.Archived != nil || got.Muted != nil || got.UnreadCount != nil || got.UnreadMark != nil || got.Mention != nil ||
			!reflect.DeepEqual(got.Conflicts, fields) {
			t.Fatalf("conflicting pages recovered state: %+v", got)
		}
	}
	if got := MergeFacts(a, Fact{Key: a.Key}); !reflect.DeepEqual(got, a) {
		t.Fatalf("absence contradicted an observed value: %+v", got)
	}
	if len(a.Conflicts) != 0 || !*b.Archived {
		t.Fatal("merge mutated its input")
	}
}

func TestFolderEvidenceMergeFieldTimes(t *testing.T) {
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	key := inventory.Key{PeerType: "chat", PeerID: "7"}
	a := Fact{Key: key, ListedAt: at, ObservedAt: at, Category: new("group"), Conflicts: []string{}}
	b := Fact{Key: key, ListedAt: at.Add(time.Second), ObservedAt: at.Add(time.Second), Muted: new(true), UnreadCount: new(0), Conflicts: []string{}}
	c := Fact{Key: key, ListedAt: at.Add(2 * time.Second), ObservedAt: at.Add(2 * time.Second), UnreadCount: new(1), Conflicts: []string{}}
	first := MergeFacts(a, b)
	if len(first.Overrides) != 2 {
		t.Fatalf("later fields lost their actual observation time: %+v", first)
	}
	forward, reverse := MergeFacts(first, c), MergeFacts(c, MergeFacts(b, a))
	if !reflect.DeepEqual(forward, reverse) || !forward.ObservedAt.Equal(at) || !forward.ListedAt.Equal(at) ||
		len(forward.Overrides) != 1 || forward.Overrides[0].Field != "muted" || !forward.Overrides[0].At.Equal(b.ObservedAt) ||
		forward.UnreadCount != nil || !slices.Contains(forward.Conflicts, "unread_count") {
		t.Fatalf("field time/conflict depends on page order: %+v / %+v", forward, reverse)
	}
	snapshot := Snapshot{ObservedAt: c.ObservedAt, DialogScan: &DialogScan{Main: ScanStatus{Status: inventory.Complete}, Archive: ScanStatus{Status: inventory.Complete}}}
	e := RetainEvidence("101", at.Add(-time.Second), at, snapshot, map[inventory.Key]Dialog{key: {Facts: forward}})
	if err := e.Validate("101", snapshot); err != nil {
		t.Fatal(err)
	}
}

func TestFolderEvidenceRetentionScopesAndTypedKeys(t *testing.T) {
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	for _, scope := range []string{"complete", "partial", "unavailable"} {
		t.Run(scope, func(t *testing.T) {
			snapshot := Snapshot{ObservedAt: at, Folders: []Folder{}}
			dialogs := map[inventory.Key]Dialog{}
			if scope != "unavailable" {
				snapshot.DialogScan = &DialogScan{Main: ScanStatus{Status: inventory.Complete}, Archive: ScanStatus{Status: inventory.Complete}}
				if scope == "partial" {
					snapshot.DialogScan.Archive = ScanStatus{Status: inventory.Partial, Reason: inventory.ReadError}
				}
				for _, kind := range []string{"user", "chat", "channel"} {
					key := inventory.Key{PeerType: kind, PeerID: "7"}
					dialogs[key] = Dialog{Facts: Fact{ListedAt: at, ObservedAt: at, UnreadCount: new(0), UnreadMark: new(false)}}
				}
			}
			e := RetainEvidence("101", at.Add(-time.Second), at.Add(-time.Millisecond), snapshot, dialogs)
			if e.Scope != scope || len(e.Facts) != len(dialogs) || e.Validate("101", snapshot) != nil {
				t.Fatalf("retained scope/keys: %+v", e)
			}
			for _, fact := range e.Facts {
				if fact.UnreadCount == nil || *fact.UnreadCount != 0 || fact.UnreadMark == nil || *fact.UnreadMark || fact.Muted != nil {
					t.Fatalf("false, zero and absence conflated: %+v", fact)
				}
			}
		})
	}
}

// Store inputs from all accepted decision vectors without implementing O2's
// decisions. This protects the distinctions that O2 needs (including null).
func TestFolderEvidenceDecisionInputsRoundTrip(t *testing.T) {
	data, err := os.ReadFile("../../docs/contracts/folder-evidence-v2/decision-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		Defaults map[string]json.RawMessage `json:"defaults"`
		Cases    []struct {
			Name  string                     `json:"case"`
			Input map[string]json.RawMessage `json:"input"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	for _, vector := range vectors.Cases {
		t.Run(vector.Name, func(t *testing.T) {
			input := make(map[string]json.RawMessage)
			for field, value := range vectors.Defaults {
				input[field] = value
			}
			for field, value := range vector.Input {
				input[field] = value
			}
			payload, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			var fact Fact
			if err := json.Unmarshal(payload, &fact); err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(fact)
			if err != nil {
				t.Fatal(err)
			}
			var restored map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &restored); err != nil {
				t.Fatal(err)
			}
			for _, field := range []string{"category", "archived", "muted", "unread_count", "unread_mark", "mention", "conflicts"} {
				var want, got any
				if err := json.Unmarshal(input[field], &want); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(restored[field], &got); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("%s: input=%s stored=%s", field, input[field], restored[field])
				}
			}
		})
	}
}

func TestFolderEvidenceValidation(t *testing.T) {
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	key := inventory.Key{PeerType: "user", PeerID: "7"}
	snapshot := Snapshot{ObservedAt: at, DialogScan: &DialogScan{Main: ScanStatus{Status: inventory.Complete}, Archive: ScanStatus{Status: inventory.Complete}},
		Folders: []Folder{{Members: []Member{{Key: key}}}}}
	valid := RetainEvidence("101", at.Add(-time.Second), at, snapshot, map[inventory.Key]Dialog{key: {Facts: Fact{ListedAt: at, ObservedAt: at, Category: new("contact")}}})
	for _, scenario := range []struct {
		name string
		edit func(*Evidence)
	}{
		{"version", func(e *Evidence) { e.Version++ }},
		{"source", func(e *Evidence) { e.Source = "other" }},
		{"owner", func(e *Evidence) { e.OwnerUserID = "202" }},
		{"future scan", func(e *Evidence) { e.ObservedAt = at.Add(time.Nanosecond) }},
		{"future rule", func(e *Evidence) { e.RuleAt = at.Add(time.Nanosecond) }},
		{"before start", func(e *Evidence) { e.RuleAt = e.StartedAt.Add(-time.Nanosecond) }},
		{"missing time", func(e *Evidence) { e.StartedAt = time.Time{} }},
		{"future fact", func(e *Evidence) { e.Facts[0].ObservedAt = at.Add(time.Nanosecond) }},
		{"future listing", func(e *Evidence) { e.Facts[0].ListedAt = at.Add(time.Nanosecond) }},
		{"missing fact time", func(e *Evidence) { e.Facts[0].ObservedAt = time.Time{} }},
		{"future override", func(e *Evidence) { e.Facts[0].Overrides = []FactTime{{Field: "category", At: at.Add(time.Nanosecond)}} }},
		{"unknown override", func(e *Evidence) { e.Facts[0].Overrides = []FactTime{{Field: "future", At: at}} }},
		{"null override", func(e *Evidence) { e.Facts[0].Overrides = []FactTime{{Field: "muted", At: at}} }},
		{"duplicate override", func(e *Evidence) {
			e.Facts[0].Overrides = []FactTime{{Field: "category", At: at}, {Field: "category", At: at}}
		}},
		{"unknown link", func(e *Evidence) { e.Link = "unknown" }},
		{"scope", func(e *Evidence) { e.Scope = "partial" }},
		{"missing facts", func(e *Evidence) { e.Facts = nil }},
		{"missing member", func(e *Evidence) { e.Facts = []Fact{} }},
		{"duplicate key", func(e *Evidence) { e.Facts = append(e.Facts, e.Facts[0]) }},
		{"invalid key", func(e *Evidence) { e.Facts[0].PeerID = "07" }},
		{"unsupported key", func(e *Evidence) { e.Facts[0].PeerType = "native" }},
		{"negative count", func(e *Evidence) { e.Facts[0].UnreadCount = new(-1) }},
		{"unknown category", func(e *Evidence) { e.Facts[0].Category = new("future") }},
		{"wrong category", func(e *Evidence) { e.Facts[0].Category = new("group") }},
		{"unknown conflict", func(e *Evidence) { e.Facts[0].Conflicts = []string{"future"} }},
		{"nonnull conflict", func(e *Evidence) { e.Facts[0].Conflicts = []string{"category"} }},
		{"duplicate conflict", func(e *Evidence) { e.Facts[0].Conflicts = []string{"muted", "muted"} }},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			e := valid.Canonical()
			scenario.edit(e)
			if e.Validate("101", snapshot) == nil {
				t.Fatal("invalid evidence accepted")
			}
		})
	}
	if err := valid.Validate("101", snapshot); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(valid.Facts[0].Conflicts, "muted") {
		t.Fatal("canonical copy mutated its source")
	}
}
