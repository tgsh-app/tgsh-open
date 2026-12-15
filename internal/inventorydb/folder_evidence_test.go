package inventorydb

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
)

// Freeze the pre-O1 reader's fields and decoding operation. This intentionally
// does not use the evolving Snapshot type as the legacy decoding target.
type preEvidenceSnapshot struct {
	ObservedAt time.Time                   `json:"observed_at"`
	Complete   bool                        `json:"complete"`
	DialogScan *folderinventory.DialogScan `json:"dialog_scan,omitempty"`
	Folders    []folderinventory.Folder    `json:"folders"`
}

func TestFolderEvidenceLegacyJSONReader(t *testing.T) {
	snapshot := historyFolderSnapshot()
	base, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var extended map[string]json.RawMessage
	if err := json.Unmarshal(base, &extended); err != nil {
		t.Fatal(err)
	}
	extended["folder_evidence"] = json.RawMessage(`{"version":1,"facts":[]}`)
	payload, err := json.Marshal(extended)
	if err != nil {
		t.Fatal(err)
	}
	var oldBase, oldExtended preEvidenceSnapshot
	if err := json.Unmarshal(base, &oldBase); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(payload, &oldExtended); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(oldBase, oldExtended) {
		t.Fatal("pre-O1 reader changed its snapshot after an additive JSON field")
	}
}

func evidenceTestSnapshot(owner string, at time.Time) folderinventory.Snapshot {
	dialogs := map[inventory.Key]folderinventory.Dialog{}
	for _, kind := range []string{"user", "chat", "channel"} {
		key := inventory.Key{PeerType: kind, PeerID: "7"}
		category := map[string]string{"user": "non_contact", "chat": "group", "channel": "broadcast"}[kind]
		dialogs[key] = folderinventory.Dialog{
			Member: folderinventory.Member{Key: key, Kind: "unknown", Title: new("Synthetic title"), Username: new("synthetic_handle")},
			Facts: folderinventory.Fact{Key: key, ListedAt: at, ObservedAt: at, Category: &category, Archived: new(kind == "channel"), Muted: new(false),
				UnreadCount: new(1), UnreadMark: new(false), Mention: new(false), Conflicts: []string{}},
		}
	}
	key := inventory.Key{PeerType: "chat", PeerID: "7"}
	scan := &folderinventory.DialogScan{Main: folderinventory.ScanStatus{Status: inventory.Complete}, Archive: folderinventory.ScanStatus{Status: inventory.Complete}}
	snapshot := folderinventory.Evaluate([]folderinventory.Folder{
		{ID: 2, Kind: "ordinary", Rules: folderinventory.Rules{Pinned: []folderinventory.RulePeer{{Key: key}}}},
		{ID: 3, Kind: "ordinary", Rules: folderinventory.Rules{Include: []folderinventory.RulePeer{{Key: key}}}},
	}, scan, dialogs, at)
	snapshot.Evidence = folderinventory.RetainEvidence(owner, at.Add(-time.Second), at.Add(-time.Millisecond), snapshot, dialogs)
	return snapshot
}

func TestFolderEvidenceStorageReplayAndOldReader(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	snapshot := evidenceTestSnapshot("101", at)
	publicBefore, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SaveFolders(ctx, path, "example", "101", snapshot); err != nil {
		t.Fatal(err)
	}
	before := readBytes(t, path)
	got, err := ShowFoldersAt(ctx, path, "example", at)
	if err != nil || !reflect.DeepEqual(got.Snapshot, snapshot) {
		t.Fatalf("new reader: %+v, %v", got, err)
	}
	// Read the actual saved JSON with the pre-O1 schema range, query and DTO.
	if err := readSnapshots(ctx, path, func(tx *sql.Tx, version int32) error {
		if version != 5 {
			return fmt.Errorf("O1 changed SQLite schema: %d", version)
		}
		var payload []byte
		if err := tx.QueryRowContext(ctx, "SELECT snapshot_json FROM folder_snapshot_history WHERE profile = ? ORDER BY observed_key DESC LIMIT 1", "example").Scan(&payload); err != nil {
			return err
		}
		var old preEvidenceSnapshot
		if err := json.Unmarshal(payload, &old); err != nil {
			return err
		}
		projected, err := json.Marshal(old)
		if err != nil {
			return err
		}
		if !bytes.Equal(projected, publicBefore) || !bytes.Contains(payload, []byte(`"folder_evidence"`)) {
			return fmt.Errorf("old reader lost or changed its v1 snapshot")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	publicAfter, err := json.Marshal(got.Snapshot)
	if err != nil || !bytes.Equal(publicBefore, publicAfter) || bytes.Contains(publicAfter, []byte("folder_evidence")) {
		t.Fatalf("public v1 changed: %s, %v", publicAfter, err)
	}
	evidenceJSON, err := json.Marshal(got.Evidence)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"title", "username", "message", "phone", "access_hash", "synthetic_handle", "Synthetic title"} {
		if bytes.Contains(evidenceJSON, []byte(forbidden)) {
			t.Fatalf("evidence retained display or access data: %s", evidenceJSON)
		}
	}
	if len(got.Evidence.Facts) != 3 || len(got.Folders[0].Members) != 1 || len(got.Folders[1].Members) != 1 {
		t.Fatalf("facts must cover nonmembers once, shared across folders: %+v", got)
	}
	replay := snapshot
	replay.Evidence = snapshot.Evidence.Canonical()
	slices.Reverse(replay.Evidence.Facts)
	if _, err := SaveFolders(ctx, path, "example", "101", replay); err != nil {
		t.Fatalf("equivalent fact order was not idempotent: %v", err)
	}
	conflict := snapshot
	conflict.Evidence = snapshot.Evidence.Canonical()
	conflict.Evidence.Facts[0].UnreadCount = new(0)
	for _, candidate := range []folderinventory.Snapshot{conflict, {ObservedAt: at, Complete: snapshot.Complete, DialogScan: snapshot.DialogScan, Folders: snapshot.Folders}} {
		if _, err := SaveFolders(ctx, path, "example", "101", candidate); err == nil || !strings.Contains(err.Error(), "conflicting") {
			t.Fatalf("same time changed/erased facts: %v", err)
		}
	}
	if _, err := SaveFolders(ctx, path, "example", "202", snapshot); err == nil {
		t.Fatal("foreign evidence owner accepted")
	}
	if !bytes.Equal(before, readBytes(t, path)) {
		t.Fatal("reads, replay or rejected saves changed SQLite bytes")
	}
	history, err := ListFolderSnapshots(ctx, path, "example")
	if err != nil || len(history.Snapshots) != 1 {
		t.Fatalf("replay inserted another observation: %+v, %v", history, err)
	}
	plain := snapshot
	plain.Evidence = nil
	oldProjection, err := projectOverviewFolders(plain)
	if err != nil {
		t.Fatal(err)
	}
	overview := overviewTestRead(t, path, "example", at.Format(time.RFC3339Nano))
	if !reflect.DeepEqual(overview.Folders, oldProjection) {
		t.Fatal("O1 changed the C1 folder projection")
	}
}

func TestFolderEvidenceLegacyV4V5ReadsDoNotWrite(t *testing.T) {
	for _, version := range []int32{4, 5} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "legacy.sqlite")
			legacy := historyFolderSnapshot()
			if version == 4 {
				legacy = makeFolderHistoryLegacy(t, path, version, true, true)
			} else {
				// The pre-O1 v5 payload has exactly the old Snapshot fields.
				if _, err := SaveFolders(t.Context(), path, "example", "101", legacy); err != nil {
					t.Fatal(err)
				}
			}
			before := readBytes(t, path)
			for _, exact := range []bool{false, true} {
				var view FolderView
				var err error
				if exact {
					view, err = ShowFoldersAt(t.Context(), path, "example", legacy.ObservedAt)
				} else {
					view, err = ShowFolders(t.Context(), path, "example")
				}
				if err != nil || view.Evidence != nil || !reflect.DeepEqual(view.Snapshot, legacy) {
					t.Fatalf("invented legacy facts: %+v, %v", view, err)
				}
			}
			if _, err := ListFolderSnapshots(t.Context(), path, "example"); err != nil {
				t.Fatal(err)
			}
			if _, err := ShowCompleteFoldersBefore(t.Context(), path, "example", legacy.ObservedAt.Add(time.Nanosecond)); err != nil {
				t.Fatal(err)
			}
			if owner, err := FolderOwner(t.Context(), path, "example"); err != nil || owner != "101" {
				t.Fatalf("legacy owner: %s, %v", owner, err)
			}
			overviewTestRead(t, path, "example", legacy.ObservedAt.Format(time.RFC3339Nano))
			if err := readSnapshots(t.Context(), path, func(tx *sql.Tx, actual int32) error {
				if actual != version {
					return fmt.Errorf("read migrated schema %d to %d", version, actual)
				}
				if _, err := tx.ExecContext(t.Context(), "UPDATE profiles SET owner_user_id = owner_user_id"); err == nil {
					return fmt.Errorf("reader connection can write")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, readBytes(t, path)) {
				t.Fatal("legacy read wrote database bytes")
			}
		})
	}
}

func TestFolderEvidenceObservationIsolationAndCutoff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	legacy := evidenceTestSnapshot("101", at)
	legacy.Evidence = nil
	current := evidenceTestSnapshot("101", at.Add(time.Second))
	later := evidenceTestSnapshot("101", at.Add(2*time.Second))
	later.Evidence.Facts[0].Muted = new(true)
	other := evidenceTestSnapshot("202", current.ObservedAt)
	other.Evidence.Facts[0].UnreadCount = new(99)
	for _, entry := range []struct {
		profile, owner string
		snapshot       folderinventory.Snapshot
	}{{"example", "101", legacy}, {"example", "101", current}, {"example", "101", later}, {"other", "202", other}} {
		if _, err := SaveFolders(t.Context(), path, entry.profile, entry.owner, entry.snapshot); err != nil {
			t.Fatal(err)
		}
	}
	// An independent inventory with the very same finish clock and typed key
	// must not provide or replace evidence of this folder scan.
	independent := snapshot(t, "a-complete")
	independent.StartedAt = at.Add(500 * time.Millisecond).Format(time.RFC3339Nano)
	independent.FinishedAt = current.ObservedAt.Format(time.RFC3339Nano)
	independent.Folders.Main.Dialogs[0] = inventory.Dialog{Key: inventory.Key{PeerType: "chat", PeerID: "7"}, Kind: "group",
		Muted: new(true), Unread: new(json.Number("99"))}
	if _, err := Import(t.Context(), path, "example", "", save(t, independent)); err != nil {
		t.Fatal(err)
	}
	before := readBytes(t, path)
	for _, want := range []folderinventory.Snapshot{legacy, current, later} {
		got, err := ShowFoldersAt(t.Context(), path, "example", want.ObservedAt)
		if err != nil || !reflect.DeepEqual(got.Evidence, want.Evidence) {
			t.Fatalf("independent observation acquired other facts: %+v, %v", got.Evidence, err)
		}
	}
	got, err := ShowCompleteFoldersBefore(t.Context(), path, "example", later.ObservedAt)
	if err != nil || !reflect.DeepEqual(got.Evidence, current.Evidence) {
		t.Fatalf("selection acquired future facts: %+v, %v", got.Evidence, err)
	}
	if _, err := ShowFoldersAt(t.Context(), path, "example", at.Add(-time.Nanosecond)); err == nil {
		t.Fatal("missing old observation fell back to future state")
	}
	if _, err := ReadOverview(t.Context(), path, "example", at.Add(-time.Nanosecond).Format(time.RFC3339Nano)); err == nil {
		t.Fatal("overview acquired future observation")
	}
	if !bytes.Equal(before, readBytes(t, path)) {
		t.Fatal("historical reads wrote SQLite")
	}
}

func TestFolderEvidenceRejectsMismatchedStoredBinding(t *testing.T) {
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	snapshot := evidenceTestSnapshot("101", at)
	payload, err := marshalFolderSnapshot("101", snapshot)
	if err != nil {
		t.Fatal(err)
	}
	key := at.Format(folderTimeLayout)
	for _, binding := range []struct{ owner, key string }{{"202", key}, {"101", at.Add(-time.Nanosecond).Format(folderTimeLayout)}} {
		if _, err := unmarshalFolderSnapshot(payload, binding.owner, binding.key); err == nil {
			t.Fatal("foreign owner or observation time accepted on read")
		}
	}
	snapshot.Evidence.Version++
	unknownVersion, err := json.Marshal(storedFolderSnapshot{Snapshot: snapshot, Evidence: snapshot.Evidence})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unmarshalFolderSnapshot(unknownVersion, "101", key); err == nil {
		t.Fatal("unknown evidence version silently read as legacy")
	}
	snapshot.Evidence.Version--
	snapshot.Evidence.RuleAt = at.Add(time.Nanosecond)
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	if _, err := SaveFolders(t.Context(), path, "example", "101", snapshot); err == nil {
		t.Fatal("future rule accepted")
	}
	if owner, err := FolderOwner(t.Context(), path, "example"); err != nil || owner != "" {
		t.Fatalf("rejected evidence created/bound a profile: %q, %v", owner, err)
	}
}

func TestFolderEvidenceStoredNullFalseZeroAndFieldTime(t *testing.T) {
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	snapshot := evidenceTestSnapshot("101", at)
	fact := &snapshot.Evidence.Facts[0]
	fact.Category = nil
	fact.Conflicts = []string{"category"}
	fact.UnreadCount = new(0)
	fact.Muted = nil
	fact.ListedAt, fact.ObservedAt = at.Add(-time.Millisecond), at.Add(-time.Millisecond)
	fact.Overrides = []folderinventory.FactTime{{Field: "unread_count", At: at}}
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	if _, err := SaveFolders(t.Context(), path, "example", "101", snapshot); err != nil {
		t.Fatal(err)
	}
	got, err := ShowFolders(t.Context(), path, "example")
	if err != nil || !reflect.DeepEqual(got.Evidence, snapshot.Evidence) {
		t.Fatalf("null/false/zero/conflict/time changed in storage: %+v, %v", got.Evidence, err)
	}
	encoded, err := json.Marshal(got.Evidence.Facts[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"category":null`, `"muted":null`, `"unread_count":0`, `"unread_mark":false`, `"mention":false`} {
		if !bytes.Contains(encoded, []byte(field)) {
			t.Fatalf("explicit absence or observed value omitted: %s", encoded)
		}
	}
}
