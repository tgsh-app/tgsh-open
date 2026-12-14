package inventorydb

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
)

func historyFolderSnapshot() folderinventory.Snapshot {
	chat := inventory.Key{PeerType: "chat", PeerID: "42"}
	channel := inventory.Key{PeerType: "channel", PeerID: "42"}
	return folderinventory.Snapshot{
		ObservedAt: time.Date(2026, 12, 1, 10, 0, 0, 123, time.UTC), Complete: true,
		DialogScan: &folderinventory.DialogScan{
			Main: folderinventory.ScanStatus{Status: inventory.Complete}, Archive: folderinventory.ScanStatus{Status: inventory.Complete},
		},
		Folders: []folderinventory.Folder{
			{ID: 8, Title: "Example", Kind: "ordinary", Status: inventory.Complete,
				Rules: folderinventory.Rules{Pinned: []folderinventory.RulePeer{{Key: channel}, {Key: chat}}, Groups: true},
				Members: []folderinventory.Member{
					{Key: chat, Kind: "group", Evidence: "pinned"},
					{Key: channel, Kind: "broadcast", Evidence: "pinned", Archived: new(false)},
				}},
			{ID: 2, Title: "Example empty", Kind: "shared", Status: inventory.Complete, Members: []folderinventory.Member{}},
		},
	}
}

func TestFolderHistorySelectionAndIsolation(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	full := historyFolderSnapshot()
	partial := folderinventory.Snapshot{
		ObservedAt: full.ObservedAt.Add(time.Nanosecond), Complete: false,
		DialogScan: &folderinventory.DialogScan{
			Main:    folderinventory.ScanStatus{Status: inventory.Partial, Reason: "read_error"},
			Archive: folderinventory.ScanStatus{Status: inventory.Partial, Reason: "not_started"},
		},
		Folders: []folderinventory.Folder{{ID: 8, Kind: "ordinary", Status: inventory.Partial,
			Rules: folderinventory.Rules{Groups: true}, Reasons: []string{"incomplete_dialog_scan"}, Members: []folderinventory.Member{}}},
	}
	for _, s := range []folderinventory.Snapshot{full, partial, partial} {
		if _, err := SaveFolders(ctx, path, "example-a", "101", s); err != nil {
			t.Fatal(err)
		}
	}
	other := full
	other.Folders = []folderinventory.Folder{}
	if _, err := SaveFolders(ctx, path, "example-b", "202", other); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveFolders(ctx, path, "example-c", "303", partial); err != nil {
		t.Fatal(err)
	}
	if _, err := ShowCompleteFoldersBefore(ctx, path, "example-c", time.Time{}); err == nil {
		t.Fatal("partial-only profile acquired a complete snapshot")
	}
	before := readBytes(t, path)
	history, err := ListFolderSnapshots(ctx, path, "example-a")
	if err != nil || history.OwnerUserID != "101" || len(history.Snapshots) != 2 {
		t.Fatalf("history = %+v, %v", history, err)
	}
	for i, s := range history.Snapshots {
		if s.Order != int64(i+1) || s.RulesVersion == nil || *s.RulesVersion != folderRulesVersion || s.Complete != (i == 0) {
			t.Fatalf("history entry %d = %+v", i, s)
		}
	}
	if got, err := ShowFolders(ctx, path, "example-a"); err != nil || !reflect.DeepEqual(got.Snapshot, partial) {
		t.Fatalf("latest partial = %+v, %v", got, err)
	}
	// An equivalent offset with nanosecond precision selects the same instant.
	if got, err := ShowFoldersAt(ctx, path, "example-a", full.ObservedAt.In(time.FixedZone("example", 3600))); err != nil || !reflect.DeepEqual(got.Snapshot, full) {
		t.Fatalf("historical order/rules/membership = %+v, %v", got, err)
	}
	if got, err := ShowFoldersAt(ctx, path, "example-b", full.ObservedAt); err != nil || got.OwnerUserID != "202" || len(got.Folders) != 0 {
		t.Fatalf("other owner = %+v, %v", got, err)
	}
	for _, cutoff := range []time.Time{time.Time{}, partial.ObservedAt} {
		if got, err := ShowCompleteFoldersBefore(ctx, path, "example-a", cutoff); err != nil || !reflect.DeepEqual(got.Snapshot, full) {
			t.Fatalf("last complete before %s = %+v, %v", cutoff, got, err)
		}
	}
	if _, err := ShowCompleteFoldersBefore(ctx, path, "example-a", full.ObservedAt); err == nil {
		t.Fatal("strictly previous full snapshot unexpectedly exists")
	}
	for _, at := range []time.Time{time.Time{}, full.ObservedAt.Add(-time.Nanosecond), partial.ObservedAt.Add(time.Nanosecond)} {
		if _, err := ShowFoldersAt(ctx, path, "example-a", at); err == nil {
			t.Fatalf("missing exact observation %s fell back", at)
		}
	}
	if _, err := ListFolderSnapshots(ctx, path, "absent"); err == nil {
		t.Fatal("unknown profile exposed a history")
	}
	conflict := partial
	conflict.Folders = []folderinventory.Folder{}
	for _, tt := range []struct {
		profile, owner string
		snapshot       folderinventory.Snapshot
		want           string
	}{
		{"example-a", "202", partial, "bound to owner"},
		{"alias", "101", partial, "already bound"},
		{"example-a", "101", conflict, "conflicting"},
		{"example-a", "101", full, "newer"},
	} {
		if _, err := SaveFolders(ctx, path, tt.profile, tt.owner, tt.snapshot); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Fatalf("rejected save: want %s, got %v", tt.want, err)
		}
	}
	if !bytes.Equal(before, readBytes(t, path)) {
		t.Fatal("reads or rejected saves changed database bytes")
	}
	// A new complete, positively empty observation is distinct from a missing one.
	empty := folderinventory.Snapshot{ObservedAt: partial.ObservedAt.Add(time.Nanosecond), Complete: true, Folders: []folderinventory.Folder{}}
	if _, err := SaveFolders(ctx, path, "example-a", "101", empty); err != nil {
		t.Fatal(err)
	}
	if got, err := ShowFoldersAt(ctx, path, "example-a", full.ObservedAt); err != nil || !reflect.DeepEqual(got.Snapshot, full) {
		t.Fatalf("later save rewrote history = %+v, %v", got, err)
	}
}

func TestFolderHistoryLegacyReadsAndWrites(t *testing.T) {
	for _, version := range []int32{dialogSchemaVersion, folderSchemaVersion, schemaVersion} {
		for _, hasSnapshot := range []bool{false, true} {
			if version == dialogSchemaVersion && hasSnapshot {
				continue
			}
			for _, complete := range []bool{false, true} {
				for _, writer := range []string{"folders", "import"} {
					t.Run(fmt.Sprintf("v%d/snapshot=%t/complete=%t/%s", version, hasSnapshot, complete, writer), func(t *testing.T) {
						ctx := t.Context()
						path := filepath.Join(t.TempDir(), "legacy.sqlite")
						legacy := makeFolderHistoryLegacy(t, path, version, hasSnapshot, complete)
						before := readBytes(t, path)
						history, err := ListFolderSnapshots(ctx, path, "example")
						wantCount := 0
						if hasSnapshot {
							wantCount = 1
						}
						if err != nil || history.OwnerUserID != "101" || len(history.Snapshots) != wantCount {
							t.Fatalf("legacy history = %+v, %v", history, err)
						}
						if hasSnapshot {
							info := history.Snapshots[0]
							if info.Order != 1 || info.RulesVersion != nil || info.Complete != complete || !info.ObservedAt.Equal(legacy.ObservedAt) {
								t.Fatalf("legacy metadata = %+v", info)
							}
						}
						for _, exact := range []bool{false, true} {
							var got FolderView
							if exact {
								got, err = ShowFoldersAt(ctx, path, "example", legacy.ObservedAt)
							} else {
								got, err = ShowFolders(ctx, path, "example")
							}
							if hasSnapshot && (err != nil || !reflect.DeepEqual(got.Snapshot, legacy)) || !hasSnapshot && err == nil {
								t.Fatalf("legacy show exact=%t = %+v, %v", exact, got, err)
							}
						}
						_, err = ShowCompleteFoldersBefore(ctx, path, "example", time.Time{})
						if (hasSnapshot && complete) != (err == nil) {
							t.Fatalf("legacy complete selection = %v", err)
						}
						if _, err := Show(ctx, path, "example"); err == nil || !strings.Contains(err.Error(), "no dialog inventory snapshot") {
							t.Fatalf("folders-only legacy acquired dialogs: %v", err)
						}
						if owner, err := FolderOwner(ctx, path, "example"); err != nil || owner != "101" {
							t.Fatalf("legacy owner = %q, %v", owner, err)
						}
						if !bytes.Equal(before, readBytes(t, path)) {
							t.Fatal("legacy reads migrated or changed the database")
						}
						if _, err := SaveFolders(ctx, path, "example", "202", legacy); err == nil {
							t.Fatal("wrong owner accepted")
						}
						if hasSnapshot {
							conflict := legacy
							conflict.Complete = !legacy.Complete
							if _, err := SaveFolders(ctx, path, "example", "101", conflict); err == nil {
								t.Fatal("legacy time conflict accepted")
							}
							stale := legacy
							stale.ObservedAt = legacy.ObservedAt.Add(-time.Nanosecond)
							if _, err := SaveFolders(ctx, path, "example", "101", stale); err == nil {
								t.Fatal("legacy stale result accepted")
							}
						}
						// Simulate failure after schema changes AND a new history row.
						injected := errors.New("synthetic write failure")
						err = writeInventory(ctx, path, false, func(tx *sql.Tx) error {
							payload, err := json.Marshal(legacy)
							if err != nil {
								return err
							}
							_, err = tx.ExecContext(ctx, `INSERT INTO folder_snapshot_history
(profile, observed_key, snapshot_order, complete, rules_version, snapshot_json)
VALUES ('example', '2026-12-02T00:00:00.000000000Z', 2, ?, ?, ?)`, complete, folderRulesVersion, string(payload))
							if err != nil {
								return err
							}
							return injected
						})
						if !errors.Is(err, injected) || !bytes.Equal(before, readBytes(t, path)) {
							t.Fatalf("failed migration/write changed old bytes: %v", err)
						}
						if writer == "folders" {
							// Identical replay also migrates, retaining exactly one old row.
							if _, err := SaveFolders(ctx, path, "example", "101", legacy); err != nil {
								t.Fatal(err)
							}
							if !hasSnapshot {
								wantCount++
							}
						} else {
							if _, err := Import(ctx, path, "example", "", sample("a-complete")); err != nil {
								t.Fatal(err)
							}
							if got := view(t, path, "example"); len(got.Dialogs) != 3 {
								t.Fatalf("import after migration = %+v", got)
							}
						}
						assertFolderHistorySchema(t, path)
						history, err = ListFolderSnapshots(ctx, path, "example")
						if err != nil || len(history.Snapshots) != wantCount {
							t.Fatalf("history after migration = %+v, %v", history, err)
						}
						if hasSnapshot {
							if got, err := ShowFoldersAt(ctx, path, "example", legacy.ObservedAt); err != nil || !reflect.DeepEqual(got.Snapshot, legacy) || history.Snapshots[0].RulesVersion != nil {
								t.Fatalf("legacy payload/version changed = %+v, %v", got, err)
							}
						}
						later := folderinventory.Snapshot{ObservedAt: legacy.ObservedAt.Add(time.Second), Complete: false, Folders: []folderinventory.Folder{}}
						if _, err := SaveFolders(ctx, path, "example", "101", later); err != nil {
							t.Fatal(err)
						}
						if _, err := SaveFolders(ctx, path, "example", "101", later); err != nil {
							t.Fatal(err)
						}
						history, err = ListFolderSnapshots(ctx, path, "example")
						if err != nil || len(history.Snapshots) != wantCount+1 || history.Snapshots[wantCount].Order != int64(wantCount+1) {
							t.Fatalf("duplicate replay or wrong sequence = %+v, %v", history, err)
						}
					})
				}
			}
		}
	}
}

// Construct real old schemas, including a bound profile with no dialog rows.
func makeFolderHistoryLegacy(t *testing.T, path string, version int32, hasSnapshot, complete bool) folderinventory.Snapshot {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ddl := schema
	if version >= folderSchemaVersion {
		ddl += folderSchema
	}
	if version >= schemaVersion {
		ddl += membershipSchema
	}
	ddl += fmt.Sprintf("PRAGMA application_id = %d; PRAGMA user_version = %d;", applicationID, version)
	if _, err := db.ExecContext(t.Context(), ddl+"INSERT INTO profiles VALUES ('example', '101');"); err != nil {
		t.Fatal(err)
	}
	snapshot := historyFolderSnapshot()
	if !complete {
		snapshot.Complete = false
		snapshot.Folders[0].Status = inventory.Partial
		snapshot.Folders[0].Reasons = []string{"unknown_read_state"}
	}
	if hasSnapshot {
		payload, err := json.Marshal(snapshot)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(t.Context(), "INSERT INTO folder_snapshots VALUES (?, ?, ?)",
			"example", snapshot.ObservedAt.UTC().Format(folderTimeLayout), string(payload)); err != nil {
			t.Fatal(err)
		}
	}
	return snapshot
}

func assertFolderHistorySchema(t *testing.T, path string) {
	t.Helper()
	if err := readSnapshots(t.Context(), path, func(tx *sql.Tx, version int32) error {
		if version != folderHistorySchemaVersion {
			return fmt.Errorf("schema = %d, want %d", version, folderHistorySchemaVersion)
		}
		var legacy int
		if err := tx.QueryRowContext(t.Context(), "SELECT count(*) FROM sqlite_schema WHERE name = 'folder_snapshots'").Scan(&legacy); err != nil {
			return err
		}
		if legacy != 0 {
			return errors.New("legacy writable folder table remains")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFolderHistorySaveFailureAndRetry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	ctx := t.Context()
	full := historyFolderSnapshot()
	if _, err := SaveFolders(ctx, path, "example", "101", full); err != nil {
		t.Fatal(err)
	}
	execSQL := func(query string) {
		t.Helper()
		db, err := open(path, true)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	execSQL(`CREATE TRIGGER reject_history BEFORE INSERT ON folder_snapshot_history
BEGIN SELECT RAISE(FAIL, 'synthetic history write failure'); END;`)
	before := readBytes(t, path)
	next := full
	next.ObservedAt = full.ObservedAt.Add(time.Nanosecond)
	if _, err := SaveFolders(ctx, path, "new-owner", "202", next); err == nil {
		t.Fatal("injected insertion failure was ignored")
	}
	if owner, err := FolderOwner(ctx, path, "new-owner"); err != nil || owner != "" {
		t.Fatalf("failed save left a profile binding = %q, %v", owner, err)
	}
	if _, err := SaveFolders(ctx, path, "example", "101", next); err == nil || !bytes.Equal(before, readBytes(t, path)) {
		t.Fatalf("failed save changed the database: %v", err)
	}
	if got, err := ShowFolders(ctx, path, "example"); err != nil || !reflect.DeepEqual(got.Snapshot, full) {
		t.Fatalf("failed save hid the old observation = %+v, %v", got, err)
	}
	execSQL("DROP TRIGGER reject_history")
	if _, err := SaveFolders(ctx, path, "example", "101", next); err != nil {
		t.Fatal(err)
	}
	if history, err := ListFolderSnapshots(ctx, path, "example"); err != nil || len(history.Snapshots) != 2 || history.Snapshots[1].Order != 2 {
		t.Fatalf("retry history = %+v, %v", history, err)
	}
}

func TestFolderHistoryPreservesExistingDialogHistory(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "legacy.sqlite")
	makeLegacySnapshotDB(t, path, folderSchemaVersion)
	// Retain the actual v4 membership schema and its contents, without going
	// through the current writer (which would also migrate the folder history).
	db, err := open(path, true)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := migrateMembership(ctx, tx); err != nil {
		tx.Rollback()
		db.Close()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()
	a, b := SnapshotSelector{Profile: "A"}, SnapshotSelector{Profile: "B"}
	before := readBytes(t, path)
	dialogs := view(t, path, "A")
	comparison, err := CompareProfiles(ctx, path, a, b)
	if err != nil {
		t.Fatal(err)
	}
	history, err := ListSnapshots(ctx, path, "A")
	if err != nil || !bytes.Equal(before, readBytes(t, path)) {
		t.Fatalf("v4 read changed contents = %v", err)
	}
	folders := historyFolderSnapshot()
	folders.ObservedAt = time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	if _, err := SaveFolders(ctx, path, "A", "101", folders); err != nil {
		t.Fatal(err)
	}
	if got := view(t, path, "A"); !reflect.DeepEqual(got, dialogs) {
		t.Fatalf("folder migration changed db show = %+v", got)
	}
	if got, err := CompareProfiles(ctx, path, a, b); err != nil || !reflect.DeepEqual(got, comparison) {
		t.Fatalf("folder migration changed db compare = %+v, %v", got, err)
	}
	if got, err := ListSnapshots(ctx, path, "A"); err != nil || !reflect.DeepEqual(got, history) {
		t.Fatalf("folder migration changed dialog history = %+v, %v", got, err)
	}
}
