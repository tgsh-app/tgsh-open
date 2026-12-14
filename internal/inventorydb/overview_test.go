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
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
)

func overviewTestRead(t *testing.T, path, profile, cutoff string) Overview {
	t.Helper()
	var got Overview
	err := readSnapshots(t.Context(), path, func(tx *sql.Tx, version int32) error {
		var err error
		got, err = readOverviewTx(t.Context(), tx, version, profile, cutoff, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
		if err != nil {
			return err
		}
		var active int
		if err := tx.QueryRowContext(t.Context(), "SELECT 1").Scan(&active); err != nil {
			return err
		}
		// Both blocks ran on a read-only connection; the reader still owns tx.
		if _, err := tx.ExecContext(t.Context(), "UPDATE profiles SET owner_user_id = owner_user_id"); err == nil {
			return fmt.Errorf("overview transaction allowed a write")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	assertOverviewSchema(t, got)
	return got
}

func assertOverviewSchema(t *testing.T, got Overview) {
	t.Helper()
	data, err := os.ReadFile("../../docs/contracts/account-overview-v1/schema.json")
	if err != nil {
		t.Fatal(err)
	}
	schemaDoc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	if err := compiler.AddResource("urn:account-overview:v1", schemaDoc); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile("urn:account-overview:v1")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(doc); err != nil {
		t.Fatalf("overview violates local C1 schema: %v\n%s", err, encoded)
	}
}

func overviewTestFolders(partial bool) folderinventory.Snapshot {
	user := inventory.Key{PeerType: "user", PeerID: "800"}
	missing := inventory.Key{PeerType: "user", PeerID: "999999"}
	folders := []folderinventory.Folder{
		{ID: 2, Title: "Fictional same title", Kind: "ordinary", Rules: folderinventory.Rules{
			Pinned: []folderinventory.RulePeer{{Key: user}}, Include: []folderinventory.RulePeer{{Key: user}}}},
		{ID: 3, Title: "Fictional same title", Kind: "ordinary", Rules: folderinventory.Rules{Include: []folderinventory.RulePeer{{Key: user}}}},
		{ID: 4, Title: "Fictional same title", Kind: "shared", Rules: folderinventory.Rules{Include: []folderinventory.RulePeer{{Key: user}}}},
	}
	if partial {
		folders[0].Rules.Include = append(folders[0].Rules.Include, folderinventory.RulePeer{Key: missing})
	}
	scan := &folderinventory.DialogScan{Main: folderinventory.ScanStatus{Status: inventory.Complete}, Archive: folderinventory.ScanStatus{Status: inventory.Complete}}
	return folderinventory.Evaluate(folders, scan, map[inventory.Key]folderinventory.Dialog{
		user: {Member: folderinventory.Member{Key: user, Kind: "dm", Title: new("Fictional private title"), Username: new("fictional_handle")}},
	}, time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC))
}

func overviewSummary(t *testing.T, view Overview, opts OverviewOptions) OverviewSummary {
	t.Helper()
	got, err := SummarizeOverview(view, opts)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestOverviewIndependentTimesIsolationAndSetCounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	full, partial := snapshot(t, "a-complete"), snapshot(t, "a-partial")
	importStatus(t, path, "A", "101", save(t, full), "published")
	importStatus(t, path, "A", "", save(t, partial), "partial")
	other := snapshot(t, "b-complete")
	other.Folders.Main.Dialogs[0].PeerID = "888888"
	importStatus(t, path, "B", "202", save(t, other), "published")
	folders := overviewTestFolders(true)
	if _, err := SaveFolders(t.Context(), path, "A", "101", folders); err != nil {
		t.Fatal(err)
	}
	otherFolders := overviewTestFolders(false)
	otherFolders.Folders[0].ID = 91
	if _, err := SaveFolders(t.Context(), path, "B", "202", otherFolders); err != nil {
		t.Fatal(err)
	}
	before := readBytes(t, path)
	showBefore := view(t, path, "A")
	compareBefore := summaryPair(t, path, SnapshotSelector{Profile: "A"}, SnapshotSelector{Profile: "B"})
	got := overviewTestRead(t, path, "A", partial.FinishedAt)
	if got.Inventory.Selected.FinishedAt != full.FinishedAt || got.Inventory.LastAttempt.FinishedAt != partial.FinishedAt ||
		got.Folders.ObservedAt != "2026-12-10T09:30:00Z" || got.Folders.Complete || got.OwnerUserID != "101" || got.Truncated {
		t.Fatalf("selection = %+v", got)
	}
	if len(got.Inventory.Dialogs) != 3 || len(got.Folders.Items) != 3 || len(got.Folders.Items[0].Members) != 1 ||
		got.Folders.Items[0].Members[0].Evidence != "pinned" || len(got.Folders.Items[0].Unresolved) != 1 {
		t.Fatalf("folder projection = %+v", got.Folders)
	}
	s := overviewSummary(t, got, OverviewOptions{Limit: 20})
	c := s.Counts
	if *c.InventoryUnique != 3 || *c.Main != 2 || *c.Archive != 1 || c.ObservedUnique != 3 ||
		*c.FolderUnique != 1 || *c.Overlapping != 1 || *c.OutsideFolders != 0 || *c.UnknownFolders != 2 ||
		*c.OutsideExplicit != 2 || *c.UnknownExplicit != 0 || s.Matched != 4 || s.Truncated {
		t.Fatalf("set counts or uncertainty = %+v", s)
	}
	for _, r := range s.Details {
		if r.Key.PeerID == "800" && !reflect.DeepEqual(r.FolderIDs, []int{2, 3, 4}) {
			t.Fatalf("overlap = %+v", r)
		}
		if r.Key.PeerID == "999999" && (r.Inventory != "absent" || !slices.Contains(r.Problems, "unresolved") || r.Kind != nil) {
			t.Fatalf("unresolved = %+v", r)
		}
	}
	encoded, _ := json.Marshal(got)
	for _, forbidden := range []string{"Fictional", "fictional_handle", "title", "username", "profile", path, "888888", `"folder_id":91`} {
		if bytes.Contains(encoded, []byte(forbidden)) {
			t.Fatalf("full file disclosed %q: %s", forbidden, encoded)
		}
	}
	if again := overviewTestRead(t, path, "A", partial.FinishedAt); !reflect.DeepEqual(got, again) {
		t.Fatal("nondeterministic projection")
	}
	if !reflect.DeepEqual(showBefore, view(t, path, "A")) || !reflect.DeepEqual(compareBefore, summaryPair(t, path, SnapshotSelector{Profile: "A"}, SnapshotSelector{Profile: "B"})) || !bytes.Equal(before, readBytes(t, path)) {
		t.Fatal("overview changed existing readers or database bytes")
	}
	// Later complete folder membership establishes outside only at its own time.
	folders = overviewTestFolders(false)
	folders.ObservedAt = folders.ObservedAt.Add(2 * time.Hour)
	if _, err := SaveFolders(t.Context(), path, "A", "101", folders); err != nil {
		t.Fatal(err)
	}
	later := overviewTestRead(t, path, "A", "2026-12-10T12:00:00Z")
	s = overviewSummary(t, later, OverviewOptions{Limit: 20})
	if *s.Counts.OutsideFolders != 2 || *s.Counts.UnknownFolders != 0 || s.Matched != 3 {
		t.Fatalf("complete outside = %+v", s)
	}
}

func TestOverviewMissingBlocksEmptyAndLegacy(t *testing.T) {
	for _, version := range []int32{dialogSchemaVersion, folderSchemaVersion, schemaVersion} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "legacy.sqlite")
			legacy := makeFolderHistoryLegacy(t, path, version, version > dialogSchemaVersion, true)
			before := readBytes(t, path)
			if version == dialogSchemaVersion {
				if _, err := ReadOverview(t.Context(), path, "example", ""); err == nil {
					t.Fatal("no blocks emitted a document")
				}
			} else {
				got := overviewTestRead(t, path, "example", legacy.ObservedAt.UTC().Format(time.RFC3339Nano))
				if got.Inventory != nil || got.Folders == nil || !got.Folders.Complete {
					t.Fatalf("folder-only legacy = %+v", got)
				}
				s := overviewSummary(t, got, OverviewOptions{Limit: 10})
				if s.Counts.InventoryUnique != nil || *s.Counts.FolderUnique != 2 || s.Counts.OutsideFolders != nil {
					t.Fatalf("legacy unknown = %+v", s)
				}
			}
			if !bytes.Equal(before, readBytes(t, path)) {
				t.Fatal("legacy overview migrated storage")
			}
		})
	}
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	importStatus(t, path, "A", "101", sample("a-complete"), "published")
	got := overviewTestRead(t, path, "A", "2026-12-10T12:00:00Z")
	s := overviewSummary(t, got, OverviewOptions{Limit: 20})
	if got.Folders != nil || *s.Counts.OutsideFolders != 0 || *s.Counts.UnknownFolders != 3 || *s.Counts.UnknownExplicit != 3 {
		t.Fatalf("missing folders confused with empty: %+v", s)
	}
	empty := folderinventory.Snapshot{ObservedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC), Complete: true, Folders: []folderinventory.Folder{}}
	if _, err := SaveFolders(t.Context(), path, "A", "101", empty); err != nil {
		t.Fatal(err)
	}
	got = overviewTestRead(t, path, "A", "2026-12-10T12:00:00Z")
	s = overviewSummary(t, got, OverviewOptions{Limit: 20})
	if got.Folders.Items == nil || *s.Counts.FolderUnique != 0 || *s.Counts.OutsideFolders != 3 || *s.Counts.UnknownFolders != 0 {
		t.Fatalf("complete empty folders = %+v", s)
	}
}

func TestOverviewFolderCutoffFullPrecisionAndLatestPartial(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	first := overviewTestFolders(false)
	first.ObservedAt = time.Date(2026, 12, 10, 9, 30, 0, 1, time.UTC)
	if _, err := SaveFolders(t.Context(), path, "A", "101", first); err != nil {
		t.Fatal(err)
	}
	last := overviewTestFolders(true)
	last.ObservedAt = first.ObservedAt.Add(time.Nanosecond)
	if _, err := SaveFolders(t.Context(), path, "A", "101", last); err != nil {
		t.Fatal(err)
	}
	for _, spec := range []struct {
		cutoff, observed string
		complete         bool
	}{
		{"2026-12-10T09:30:00.00000000100Z", "2026-12-10T09:30:00.000000001Z", true},
		{"2026-12-10T09:30:00.0000000015Z", "2026-12-10T09:30:00.000000001Z", true},
		{"2026-12-10T09:30:00.000000002Z", "2026-12-10T09:30:00.000000002Z", false},
	} {
		got := overviewTestRead(t, path, "A", spec.cutoff)
		if got.Inventory != nil || got.Folders.ObservedAt != spec.observed || got.Folders.Complete != spec.complete {
			t.Fatalf("folder cutoff %s = %+v", spec.cutoff, got)
		}
	}
	for _, cutoff := range []string{"2026-12-10T09:30:00.0000000009Z", "2028-01-01T00:00:00Z", "2026-12-10T09:30:00+00:00"} {
		err := readSnapshots(t.Context(), path, func(tx *sql.Tx, version int32) error {
			_, err := readOverviewTx(t.Context(), tx, version, "A", cutoff, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
			return err
		})
		if err == nil {
			t.Fatalf("invalid/unavailable cutoff accepted: %s", cutoff)
		}
	}
	if _, err := ReadOverview(t.Context(), path, "absent", ""); err == nil {
		t.Fatal("unknown profile accepted")
	}
}

func TestOverviewAmbiguousIDsUnsupportedRulesAndExclusions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	importStatus(t, path, "A", "101", sample("a-complete"), "published")
	f := overviewTestFolders(false)
	f.Folders[1].ID = f.Folders[0].ID
	f.Folders = append(f.Folders, folderinventory.Folder{ID: 0, Kind: "unsupported", Status: inventory.Partial})
	if _, err := SaveFolders(t.Context(), path, "A", "101", f); err != nil {
		t.Fatal(err)
	}
	got := overviewTestRead(t, path, "A", "2026-12-10T12:00:00Z")
	if got.Folders.UnmappedCount != 3 || len(got.Folders.Items) != 1 || got.Folders.Items[0].FolderID != 4 || got.Folders.Items[0].Position != 2 || got.Folders.Complete {
		t.Fatalf("ambiguous mapping = %+v", got.Folders)
	}
	if _, err := SummarizeOverview(got, OverviewOptions{Folder: 2, Limit: 5}); err == nil {
		t.Fatal("ambiguous folder selected")
	}
	s := overviewSummary(t, got, OverviewOptions{Limit: 20})
	if *s.Counts.UnknownFolders != 2 || *s.Counts.UnknownExplicit != 2 || *s.Counts.OutsideFolders != 0 {
		t.Fatalf("unmapped folders proved absence: %+v", s)
	}
	// An unsupported reference is a reason, never an invented missing key.
	f = overviewTestFolders(false)
	f.Folders = f.Folders[:1]
	f.Folders[0].Rules.Exclude = []folderinventory.RulePeer{{Constructor: "unsupported"}}
	f.Folders[0].Members = nil
	f = folderinventory.Evaluate(f.Folders, f.DialogScan, nil, f.ObservedAt.Add(time.Hour))
	if _, err := SaveFolders(t.Context(), path, "A", "101", f); err != nil {
		t.Fatal(err)
	}
	got = overviewTestRead(t, path, "A", "2026-12-10T12:00:00Z")
	if got.Folders.Complete || !slices.Contains(got.Folders.Items[0].Reasons, "unsupported_rule_peer") || len(got.Folders.Items[0].Unresolved) != 0 {
		t.Fatalf("unsupported ref = %+v", got.Folders)
	}
	// Known exclusions win over pinned/include and do not become unresolved.
	f = overviewTestFolders(false)
	f.Folders = f.Folders[:1]
	f.Folders[0].Rules.Exclude = slices.Clone(f.Folders[0].Rules.Include)
	f.Folders[0].Members = nil
	f = folderinventory.Evaluate(f.Folders, f.DialogScan, nil, f.ObservedAt.Add(2*time.Hour))
	if _, err := SaveFolders(t.Context(), path, "A", "101", f); err != nil {
		t.Fatal(err)
	}
	got = overviewTestRead(t, path, "A", "2026-12-10T12:00:00Z")
	if len(got.Folders.Items[0].Members) != 0 || len(got.Folders.Items[0].Unresolved) != 0 {
		t.Fatalf("exclusion precedence = %+v", got.Folders)
	}
}

func TestOverviewFiltersAndTruncation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	importStatus(t, path, "A", "101", sample("a-complete"), "published")
	f := overviewTestFolders(true)
	if _, err := SaveFolders(t.Context(), path, "A", "101", f); err != nil {
		t.Fatal(err)
	}
	got := overviewTestRead(t, path, "A", "2026-12-10T12:00:00Z")
	for _, spec := range []struct {
		options OverviewOptions
		matched int
	}{
		{OverviewOptions{Limit: 1}, 4},
		{OverviewOptions{Folder: 2, Limit: 10}, 2},
		{OverviewOptions{Problem: "unresolved", Folder: 2, Limit: 10}, 1},
		{OverviewOptions{Kind: "dm", Placement: "archive", Limit: 10}, 1},
		{OverviewOptions{Kind: "unavailable", Limit: 10}, 1},
		{OverviewOptions{Problem: "unknown-folders", Limit: 10}, 2},
		{OverviewOptions{Peer: &inventory.Key{PeerType: "user", PeerID: "800"}, Limit: 10}, 1},
	} {
		s := overviewSummary(t, got, spec.options)
		if s.Matched != spec.matched || *s.Counts.InventoryUnique != 3 || s.Counts.ObservedUnique != 3 || (s.Returned < s.Matched && !s.Truncated) {
			t.Fatalf("filter %+v = %+v", spec.options, s)
		}
	}
	count := overviewSummary(t, got, OverviewOptions{Limit: 0})
	if count.Returned != 0 || len(count.FolderCounts) != 0 || !count.Truncated || count.Matched != 4 {
		t.Fatalf("count presentation = %+v", count)
	}
	if !strings.Contains(count.Scope, "outside groups: inventory keys") {
		t.Fatal("missing count scope")
	}
}

func TestOverviewUnavailableKeysAndPartialInventory(t *testing.T) {
	for _, version := range []int32{dialogSchemaVersion, folderSchemaVersion} {
		path := filepath.Join(t.TempDir(), "legacy.sqlite")
		makeLegacySnapshotDB(t, path, version)
		before := readBytes(t, path)
		got := overviewTestRead(t, path, "A", "2026-12-10T09:00:10Z")
		s := overviewSummary(t, got, OverviewOptions{Limit: 20})
		if got.Inventory.Dialogs != nil || s.Counts.InventoryUnique != nil || s.Counts.OutsideFolders != nil {
			t.Fatalf("unavailable keys treated as zero: %+v", s)
		}
		if !bytes.Equal(before, readBytes(t, path)) {
			t.Fatal("old schema changed")
		}
	}
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	partial := snapshot(t, "a-partial")
	partial.Folders.Archive.Dialogs = []inventory.Dialog{partial.Folders.Main.Dialogs[0]}
	partial.Folders.Archive.Count = "1"
	importStatus(t, path, "A", "101", save(t, partial), "partial")
	got := overviewTestRead(t, path, "A", partial.FinishedAt)
	s := overviewSummary(t, got, OverviewOptions{Placement: "conflict", Limit: 20})
	if got.Inventory.LastComplete != nil || got.Inventory.Selected.Complete || *s.Counts.InventoryUnique != 2 ||
		*s.Counts.Main != 2 || *s.Counts.Archive != 1 || *s.Counts.Conflicts != 1 || s.Matched != 1 || *s.Counts.KindUnavailable != 2 {
		t.Fatalf("partial conflict double counted or borrowed kinds: %+v", s)
	}
}

func TestOverviewFolderRulesFlagsAndTypedReferences(t *testing.T) {
	chat := inventory.Key{PeerType: "chat", PeerID: "42"}
	channel := inventory.Key{PeerType: "channel", PeerID: "42"}
	f := historyFolderSnapshot()
	f.Folders = f.Folders[:1]
	f.Folders[0].Rules = folderinventory.Rules{
		Pinned:   []folderinventory.RulePeer{{Key: channel}, {Key: chat}, {Key: channel}},
		Include:  []folderinventory.RulePeer{{Key: channel}, {Key: channel}},
		Exclude:  []folderinventory.RulePeer{{Key: chat}},
		Contacts: true, NonContacts: true, Groups: true, Broadcasts: true, Bots: true,
		ExcludeMuted: true, ExcludeRead: true, ExcludeArchived: true,
	}
	// Retained evidence is projected; unavailable evaluator inputs are not guessed.
	f.Folders[0].Status, f.Complete = inventory.Partial, false
	f.Folders[0].Reasons = []string{"unknown_read_state"}
	block, err := projectOverviewFolders(f)
	if err != nil {
		t.Fatal(err)
	}
	i := block.Items[0]
	if len(i.Rules.Flags) != 8 || !reflect.DeepEqual(i.Rules.Pinned, []inventory.Key{channel, chat}) ||
		len(i.Rules.Include) != 1 || len(i.Members) != 1 || i.Members[0].Key != channel || i.Members[0].Evidence != "pinned" || len(i.Unresolved) != 0 || block.Complete {
		t.Fatalf("flags, typed keys or precedence = %+v", block)
	}
	assertOverviewSchema(t, Overview{Format: "account-overview", Version: 1, Source: legacySource, OwnerUserID: "101",
		AsOf: "2027-01-01T00:00:00Z", GeneratedAt: "2027-01-01T00:00:00Z", Folders: block})
}
