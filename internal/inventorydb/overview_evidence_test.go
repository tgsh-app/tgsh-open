package inventorydb

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
)

func assertEvidenceOverviewSchema(t *testing.T, value any) {
	t.Helper()
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	// Register all relative references locally. No network loader is needed.
	for _, name := range []string{"folder-evidence-v2/overview.schema.json", "folder-evidence-v2/schema.json", "account-overview-v1/schema.json"} {
		data, err := os.ReadFile("../../docs/contracts/" + name)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if err := compiler.AddResource("https://schemas.invalid/"+name, doc); err != nil {
			t.Fatal(err)
		}
	}
	schema, err := compiler.Compile("https://schemas.invalid/folder-evidence-v2/overview.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(doc); err != nil {
		t.Fatalf("v2 schema: %v\n%s", err, encoded)
	}
}

func overviewEvidenceRead(t *testing.T, path, profile, cutoff string) OverviewV2 {
	t.Helper()
	var got OverviewV2
	err := readSnapshots(t.Context(), path, func(tx *sql.Tx, version int32) error {
		var err error
		got, err = readOverviewV2Tx(t.Context(), tx, version, profile, cutoff, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
		if err != nil {
			return err
		}
		base, err := readOverviewTx(t.Context(), tx, version, profile, cutoff, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(got.Base, base) {
			return fmt.Errorf("v2 changed v1 base")
		}
		if _, err := tx.ExecContext(t.Context(), "UPDATE profiles SET owner_user_id = owner_user_id"); err == nil {
			return fmt.Errorf("v2 connection can write")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	assertEvidenceOverviewSchema(t, got)
	return got
}

func TestOverviewEvidenceC1Examples(t *testing.T) {
	for _, name := range []string{"101", "202"} {
		data, err := os.ReadFile("../../docs/contracts/folder-evidence-v2/examples/" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var sample OverviewV2
		if err := json.Unmarshal(data, &sample); err != nil {
			t.Fatal(err)
		}
		assertEvidenceOverviewSchema(t, sample)
		if sample.Evidence.OwnerUserID != sample.Base.OwnerUserID {
			t.Fatal("example owner mismatch")
		}
		for _, result := range sample.Evidence.Folders {
			var rules OverviewRules
			found := false
			for _, item := range sample.Base.Folders.Items {
				if item.FolderID == result.FolderID {
					rules, found = item.Rules, true
				}
			}
			if !found {
				t.Fatal("evidence rule ID absent in base")
			}
			rule := folderinventory.DecisionRule{Known: result.RuleKnown, Flags: rules.Flags}
			convert := func(keys []inventory.Key) []string {
				out := []string{}
				for _, key := range keys {
					out = append(out, key.PeerType+"/"+key.PeerID)
				}
				return out
			}
			rule.Pinned, rule.Include, rule.Exclude = convert(rules.Pinned), convert(rules.Include), convert(rules.Exclude)
			facts := map[string]*folderinventory.EvidenceFact{}
			for j := range sample.Evidence.Facts {
				facts[sample.Evidence.Facts[j].Key] = &sample.Evidence.Facts[j]
			}
			keys := append(append([]string{}, rule.Pinned...), rule.Include...)
			for key := range facts {
				keys = append(keys, key)
			}
			slices.Sort(keys)
			keys = slices.Compact(keys)
			members := []string{}
			unknown := []folderinventory.EvidenceUnknown{}
			for _, key := range keys {
				d := folderinventory.Decide(rule, sample.Evidence.Scope, key, facts[key])
				if d.Outcome == "member" {
					members = append(members, key)
				}
				if d.Outcome == "unknown" {
					unknown = append(unknown, folderinventory.EvidenceUnknown{Key: key, Reasons: d.Reasons})
				}
			}
			if !reflect.DeepEqual(members, result.Members) || !reflect.DeepEqual(unknown, result.Unknown) {
				t.Fatalf("example %s folder %d: members=%v unknown=%v", name, result.FolderID, members, unknown)
			}
		}
	}
}

func TestOverviewEvidenceIsolationFutureAndFixedClock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	at := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)
	first := evidenceTestSnapshot("101", at)
	later := evidenceTestSnapshot("101", at.Add(time.Hour))
	later.Evidence.Facts[0].UnreadCount = new(99)
	foreign := evidenceTestSnapshot("202", at)
	foreign.Evidence.Facts[0].UnreadCount = new(77)
	for _, entry := range []struct {
		profile, owner string
		snapshot       folderinventory.Snapshot
	}{
		{"A", "101", first}, {"A", "101", later}, {"B", "202", foreign},
	} {
		if _, err := SaveFolders(t.Context(), path, entry.profile, entry.owner, entry.snapshot); err != nil {
			t.Fatal(err)
		}
	}
	// An independent later inventory has different state for the same key.
	independent := snapshot(t, "a-complete")
	independent.StartedAt = at.Add(15 * time.Minute).Format(time.RFC3339Nano)
	independent.FinishedAt = at.Add(15*time.Minute + time.Second).Format(time.RFC3339Nano)
	independent.Folders.Main.Dialogs[0] = inventory.Dialog{Key: inventory.Key{PeerType: "chat", PeerID: "7"}, Kind: "group", Muted: new(true), Unread: new(json.Number("99"))}
	importStatus(t, path, "A", "", save(t, independent), "published")
	before := readBytes(t, path)
	cutoff := at.Add(30 * time.Minute).Format(time.RFC3339Nano)
	got := overviewEvidenceRead(t, path, "A", cutoff)
	if got.Base.Folders.ObservedAt != at.Format(time.RFC3339Nano) || got.Base.Inventory.Selected.FinishedAt == got.Base.Folders.ObservedAt ||
		got.Evidence.OwnerUserID != "101" || *got.Evidence.ScopeAt != at.Format(time.RFC3339Nano) || len(got.Evidence.Facts) != 3 || len(got.Evidence.History) != 0 {
		t.Fatalf("selection: %+v", got)
	}
	keys := map[string]bool{}
	for _, fact := range got.Evidence.Facts {
		keys[fact.Key] = true
		if *fact.UnreadCount != 1 {
			t.Fatalf("borrowed state: %+v", fact)
		}
	}
	if len(keys) != 3 || !keys["user/7"] || !keys["chat/7"] || !keys["channel/7"] {
		t.Fatal("typed keys merged")
	}
	again := overviewEvidenceRead(t, path, "A", cutoff)
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(again)
	if !bytes.Equal(a, b) {
		t.Fatal("fixed-clock request is not repeatable")
	}
	for _, text := range []string{"title", "username", "Synthetic", "synthetic_handle", "profile", path, `"unread_count":99`, `"unread_count":77`} {
		if bytes.Contains(a, []byte(text)) {
			t.Fatalf("unexpected data %q", text)
		}
	}
	if !bytes.Equal(before, readBytes(t, path)) {
		t.Fatal("v2 read changed database bytes")
	}
	// A cutoff before both blocks cannot borrow a later observation.
	if _, err := ReadOverviewV2(t.Context(), path, "A", "2000-01-01T00:00:00Z"); err == nil {
		t.Fatal("future fallback")
	}
}

func TestOverviewEvidenceMissingObservationAndLegacy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	importStatus(t, path, "A", "101", sample("a-complete"), "published")
	got := overviewEvidenceRead(t, path, "A", "2026-12-10T12:00:00Z")
	if got.Base.Folders != nil || got.Evidence.Scope != "unavailable" || got.Evidence.ScopeAt != nil || got.Evidence.Link != "unknown" || len(got.Evidence.Facts) != 0 || len(got.Evidence.Folders) != 0 {
		t.Fatalf("missing observation: %+v", got)
	}
	for _, version := range []int32{4, 5} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "legacy.sqlite")
			legacy := historyFolderSnapshot()
			if version == 4 {
				legacy = makeFolderHistoryLegacy(t, path, version, true, true)
			} else if _, err := SaveFolders(t.Context(), path, "example", "101", legacy); err != nil {
				t.Fatal(err)
			}
			before := readBytes(t, path)
			got := overviewEvidenceRead(t, path, "example", legacy.ObservedAt.Format(time.RFC3339Nano))
			if len(got.Evidence.Facts) != 0 || got.Evidence.Scope != "unavailable" || got.Evidence.Folders[0].Complete || !slices.Contains(got.Evidence.Folders[0].Reasons, "not_retained") || len(got.Base.Folders.Items[0].Members) == 0 {
				t.Fatalf("legacy precision: %+v", got)
			}
			if !bytes.Equal(before, readBytes(t, path)) {
				t.Fatal("legacy v2 read migrated database")
			}
		})
	}
}

func TestOverviewEvidenceContradictionsAndUnmappedIDs(t *testing.T) {
	for _, edit := range []func(*folderinventory.Snapshot){
		func(s *folderinventory.Snapshot) { s.Folders[0].Members = nil },
		func(s *folderinventory.Snapshot) { s.Folders[0].ID = s.Folders[1].ID },
		func(s *folderinventory.Snapshot) {
			s.Folders[0].Rules = folderinventory.Rules{Broadcasts: true}
			s.Folders[0].Members[0].Evidence = "category"
		},
	} {
		path := filepath.Join(t.TempDir(), "inventory.sqlite")
		s := evidenceTestSnapshot("101", time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC))
		edit(&s)
		if _, err := SaveFolders(t.Context(), path, "A", "101", s); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadOverviewV2(t.Context(), path, "A", "2026-01-01T12:00:00Z"); err == nil {
			t.Fatal("contradictory/unmapped observation accepted")
		}
		if _, err := ReadOverview(t.Context(), path, "A", "2026-01-01T12:00:00Z"); err != nil {
			t.Fatalf("v1 precision changed: %v", err)
		}
	}
}

func TestOverviewEvidenceSameClockAndPinOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	at := time.Date(2026, 12, 10, 9, 0, 10, 0, time.UTC)
	s := evidenceTestSnapshot("101", at)
	user := inventory.Key{PeerType: "user", PeerID: "7"}
	channel := inventory.Key{PeerType: "channel", PeerID: "7"}
	s.Folders[0].Rules.Pinned = []folderinventory.RulePeer{{Key: user}, {Key: channel}}
	s.Folders[0].Members = []folderinventory.Member{{Key: user, Kind: "dm", Evidence: "pinned"}, {Key: channel, Kind: "broadcast", Evidence: "pinned"}}
	// The scan state and each field override keep their own capture times.
	for i := range s.Evidence.Facts {
		f := &s.Evidence.Facts[i]
		f.ListedAt, f.ObservedAt = at.Add(-time.Millisecond), at.Add(-time.Millisecond)
		f.Overrides = []folderinventory.FactTime{{Field: "unread_count", At: at}}
	}
	if _, err := SaveFolders(t.Context(), path, "A", "101", s); err != nil {
		t.Fatal(err)
	}
	independent := snapshot(t, "a-complete")
	independent.Folders.Main.Dialogs[0] = inventory.Dialog{Key: user, Kind: "bot", Muted: new(true), Unread: new(json.Number("99"))}
	importStatus(t, path, "A", "", save(t, independent), "published")
	got := overviewEvidenceRead(t, path, "A", at.Format(time.RFC3339Nano))
	if got.Base.Folders.ObservedAt != got.Base.Inventory.Selected.FinishedAt {
		t.Fatal("fixture clocks differ")
	}
	if !reflect.DeepEqual(got.Base.Folders.Items[0].Rules.Pinned, []inventory.Key{user, channel}) {
		t.Fatal("pin order changed")
	}
	for _, f := range got.Evidence.Facts {
		if *f.UnreadCount != 1 || f.Origin != "scan" || len(f.Overrides) != 1 || f.Overrides[0].Source != "scan" || *f.Overrides[0].At != at.Format(time.RFC3339Nano) || *f.ObservedAt != at.Add(-time.Millisecond).Format(time.RFC3339Nano) {
			t.Fatalf("field time or independent state substituted: %+v", f)
		}
	}
}

func TestOverviewEvidenceUnknownConflictsAndZero(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	s := evidenceTestSnapshot("101", time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC))
	s.Complete = false
	f := &s.Folders[0]
	f.Rules = folderinventory.Rules{Groups: true, ExcludeRead: true, ExcludeMuted: true, ExcludeArchived: true}
	f.Status, f.Reasons, f.Members = inventory.Partial, []string{"unknown_read_state"}, []folderinventory.Member{}
	for i := range s.Evidence.Facts {
		fact := &s.Evidence.Facts[i]
		if fact.PeerType == "chat" {
			fact.UnreadCount, fact.UnreadMark = new(0), new(false)
			fact.Mention, fact.Muted, fact.Archived = nil, nil, nil
			fact.Conflicts = []string{"mention"}
		}
	}
	if _, err := SaveFolders(t.Context(), path, "A", "101", s); err != nil {
		t.Fatal(err)
	}
	got := overviewEvidenceRead(t, path, "A", s.ObservedAt.Format(time.RFC3339Nano))
	r := got.Evidence.Folders[0]
	if r.Complete || len(r.Members) != 0 || len(r.Unknown) != 1 || r.Unknown[0].Key != "chat/7" || !slices.Contains(r.Reasons, "conflict") || slices.Contains(r.Reasons, "not_retained") {
		t.Fatalf("unknown/conflict: %+v", r)
	}
	for _, reason := range []string{"missing_read", "missing_muted", "missing_archived", "missing_mention", "conflict"} {
		if !slices.Contains(r.Unknown[0].Reasons, reason) {
			t.Fatalf("missing %s: %+v", reason, r.Unknown)
		}
	}
	data, err := json.Marshal(got.Evidence)
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{`"unread_count":0`, `"unread_mark":false`, `"mention":null`} {
		if !bytes.Contains(data, []byte(token)) {
			t.Fatalf("lost observation %s: %s", token, data)
		}
	}
}
