package inventorydb

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
)

func TestCompareProfilesWithExplicitPartial(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	importStatus(t, path, "A", "101", sample("a-complete"), "published")
	importStatus(t, path, "B", "202", sample("b-complete"), "published")

	// Retain conflicting placements in a partial attempt. They still count as
	// a single observed typed peer in an account comparison.
	partial := snapshot(t, "a-partial")
	partial.Folders.Archive.Dialogs = []inventory.Dialog{partial.Folders.Main.Dialogs[0]}
	partial.Folders.Archive.Count = "1"
	file := save(t, partial)
	importStatus(t, path, "A", "", file, "partial")
	importStatus(t, path, "A", "", file, "replay")
	before := readBytes(t, path)

	a, b := SnapshotSelector{Profile: "A"}, SnapshotSelector{Profile: "B"}
	got, err := CompareProfiles(ctx, path, a, b)
	shared := inventory.Key{PeerType: "channel", PeerID: "1000123456"}
	onlyA := []inventory.Key{{PeerType: "chat", PeerID: "733"}, {PeerType: "user", PeerID: "800"}}
	onlyB := []inventory.Key{{PeerType: "chat", PeerID: "744"}, {PeerType: "user", PeerID: "733"}}
	if err != nil || got.First.Profile != "A" || got.First.OwnerUserID != "101" ||
		got.Second.Profile != "B" || got.Second.OwnerUserID != "202" ||
		got.First.FinishedAt != snapshot(t, "a-complete").FinishedAt || !got.First.Complete ||
		got.First.Source != "gotd" || got.Second.Source != "gotd" ||
		!reflect.DeepEqual(got.Common, []inventory.Key{shared}) ||
		!reflect.DeepEqual(got.OnlyFirst, onlyA) || !reflect.DeepEqual(got.OnlySecond, onlyB) {
		t.Fatalf("default compare = %+v, %v", got, err)
	}

	a.FinishedAt = partial.FinishedAt
	got, err = CompareProfiles(ctx, path, a, b)
	if err != nil || got.First.Complete || got.First.Archive.Reason != inventory.ReadError ||
		!reflect.DeepEqual(got.First.PlacementConflicts, []inventory.Key{shared}) ||
		!reflect.DeepEqual(got.Common, []inventory.Key{shared}) ||
		!reflect.DeepEqual(got.OnlyFirst, onlyA[:1]) || len(got.OnlySecond) != 0 ||
		!reflect.DeepEqual(got.UnknownInFirst, onlyB) || len(got.UnknownInSecond) != 0 {
		t.Fatalf("explicit partial compared first = %+v, %v", got, err)
	}
	got, err = CompareProfiles(ctx, path, b, a)
	if err != nil || len(got.OnlyFirst) != 0 || !reflect.DeepEqual(got.OnlySecond, onlyA[:1]) ||
		!reflect.DeepEqual(got.UnknownInSecond, onlyB) || len(got.UnknownInFirst) != 0 {
		t.Fatalf("explicit partial compared second = %+v, %v", got, err)
	}
	if _, err := CompareProfiles(ctx, path, a, SnapshotSelector{Profile: "A"}); err == nil || !strings.Contains(err.Error(), "different profiles") {
		t.Fatalf("same profile comparison = %v", err)
	}
	crossed := SnapshotSelector{Profile: "B", FinishedAt: a.FinishedAt}
	if _, err := CompareProfiles(ctx, path, a, crossed); err == nil || !strings.Contains(err.Error(), "has no snapshot") {
		t.Fatalf("selector used another profile's timestamp = %v", err)
	}
	if !bytes.Equal(before, readBytes(t, path)) {
		t.Fatal("comparison changed the database")
	}
}

func TestDiffSnapshotsAfterStaleAndPartialImports(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	old, next, partial := snapshot(t, "a-complete"), snapshot(t, "a-next"), snapshot(t, "a-partial")
	importStatus(t, path, "A", "101", sample("a-next"), "published")
	importStatus(t, path, "A", "", sample("a-partial"), "partial")
	importStatus(t, path, "A", "", sample("a-complete"), "stale")
	importStatus(t, path, "A", "", sample("a-complete"), "replay")
	importStatus(t, path, "A", "", sample("a-next"), "replay")
	if got := view(t, path, "A"); got.LastAttempt.FinishedAt != partial.FinishedAt ||
		got.LastComplete == nil || got.LastComplete.FinishedAt != next.FinishedAt {
		t.Fatalf("latest attempt and latest complete = %+v", got)
	}
	snapshots, err := ListSnapshots(ctx, path, "A")
	if err != nil || len(snapshots) != 3 || snapshots[0].FinishedAt != partial.FinishedAt ||
		snapshots[1].FinishedAt != next.FinishedAt || snapshots[2].FinishedAt != old.FinishedAt {
		t.Fatalf("history = %+v, %v", snapshots, err)
	}
	for _, s := range snapshots {
		if !s.MembershipAvailable || s.Profile != "A" || s.OwnerUserID != "101" || s.Source != "gotd" {
			t.Fatalf("snapshot metadata = %+v", s)
		}
	}
	got, err := DiffSnapshots(ctx, path, "A", old.FinishedAt, next.FinishedAt)
	wantAdded := []inventory.Key{{PeerType: "user", PeerID: "733"}}
	wantRemoved := []inventory.Key{{PeerType: "chat", PeerID: "733"}}
	wantMoved := []Move{
		{Key: inventory.Key{PeerType: "channel", PeerID: "1000123456"}, FromFolder: "main", ToFolder: "archive"},
		{Key: inventory.Key{PeerType: "user", PeerID: "800"}, FromFolder: "archive", ToFolder: "main"},
	}
	if err != nil || !got.From.Complete || !got.To.Complete ||
		!reflect.DeepEqual(got.Added, wantAdded) || !reflect.DeepEqual(got.Removed, wantRemoved) || !reflect.DeepEqual(got.Moved, wantMoved) {
		t.Fatalf("diff = %+v, %v", got, err)
	}
	for _, tt := range []struct{ from, to, want string }{
		{next.FinishedAt, partial.FinishedAt, "both snapshots must be complete"},
		{next.FinishedAt, old.FinishedAt, "--from must finish before --to"},
		{old.FinishedAt, old.FinishedAt, "--from must finish before --to"},
	} {
		if _, err := DiffSnapshots(ctx, path, "A", tt.from, tt.to); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("diff from %s to %s = %v", tt.from, tt.to, err)
		}
	}
}

func TestSnapshotMembershipMigrations(t *testing.T) {
	ctx := t.Context()
	old, next, partial := snapshot(t, "a-complete"), snapshot(t, "a-next"), snapshot(t, "a-partial")
	for _, version := range []int32{dialogSchemaVersion, folderSchemaVersion} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "legacy.sqlite")
			folders := makeLegacySnapshotDB(t, path, version)
			legacyView := view(t, path, "A")
			a, b := SnapshotSelector{Profile: "A"}, SnapshotSelector{Profile: "B"}
			checkHistory := func(restored bool) {
				t.Helper()
				history, err := ListSnapshots(ctx, path, "A")
				if err != nil || len(history) != 3 ||
					history[0].FinishedAt != partial.FinishedAt || history[0].MembershipAvailable != restored ||
					history[1].FinishedAt != next.FinishedAt || !history[1].MembershipAvailable ||
					history[2].FinishedAt != old.FinishedAt || history[2].MembershipAvailable != restored {
					t.Fatalf("legacy history (restored=%t) = %+v, %v", restored, history, err)
				}
			}
			before := readBytes(t, path)
			checkHistory(false)
			compare, err := CompareProfiles(ctx, path, a, b)
			if err != nil || len(compare.Common) != 0 || len(compare.OnlyFirst) != 3 || len(compare.OnlySecond) != 0 ||
				!compare.Second.Complete || !compare.Second.MembershipAvailable || compare.Second.OwnerUserID != "202" {
				t.Fatalf("legacy compare against an empty complete list = %+v, %v", compare, err)
			}
			if _, err := DiffSnapshots(ctx, path, "A", old.FinishedAt, next.FinishedAt); err == nil || !strings.Contains(err.Error(), "only a summary") {
				t.Fatalf("diff used legacy historical membership = %v", err)
			}
			if _, err := Import(ctx, path, "A", "", sample("b-complete")); err == nil || !strings.Contains(err.Error(), "bound to owner") {
				t.Fatalf("wrong owner import = %v", err)
			}
			if _, err := Import(ctx, path, "alias", "101", sample("a-complete")); err == nil || !strings.Contains(err.Error(), "already bound") {
				t.Fatalf("alias import = %v", err)
			}
			if !bytes.Equal(before, readBytes(t, path)) {
				t.Fatal("read-only operations and rejected imports changed the legacy database")
			}

			if version == dialogSchemaVersion {
				if _, err := SaveFolders(ctx, path, "A", "101", folders); err != nil {
					t.Fatal(err)
				}
			} else {
				importStatus(t, path, "A", "", sample("a-next"), "replay")
			}
			if err := readSnapshots(ctx, path, func(_ *sql.Tx, version int32) error {
				if version != folderHistorySchemaVersion {
					return fmt.Errorf("schema version = %d, want %d", version, folderHistorySchemaVersion)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			checkHistory(false)
			if migrated, err := CompareProfiles(ctx, path, a, b); err != nil || !reflect.DeepEqual(migrated, compare) {
				t.Fatalf("migration changed latest complete membership = %+v, %v", migrated, err)
			}
			if got, err := ShowFolders(ctx, path, "A"); err != nil || !reflect.DeepEqual(got.Snapshot, folders) {
				t.Fatalf("folder snapshot after migration = %+v, %v", got, err)
			}

			old.Folders.Main.Dialogs[0].Title = nil
			if _, err := Import(ctx, path, "A", "", save(t, old)); err == nil || !strings.Contains(err.Error(), "conflicting inventory") {
				t.Fatalf("different bytes restored historical membership = %v", err)
			}
			checkHistory(false)
			importStatus(t, path, "A", "", sample("a-complete"), "replay")
			importStatus(t, path, "A", "", sample("a-complete"), "replay")
			importStatus(t, path, "A", "", sample("a-partial"), "replay")
			checkHistory(true)
			got, err := DiffSnapshots(ctx, path, "A", old.FinishedAt, next.FinishedAt)
			if err != nil || len(got.Added) != 1 || len(got.Removed) != 1 || len(got.Moved) != 2 {
				t.Fatalf("diff after verified replay = %+v, %v", got, err)
			}
			if got := view(t, path, "A"); !reflect.DeepEqual(got, legacyView) {
				t.Fatalf("migration and historical replays changed db show = %+v, want %+v", got, legacyView)
			}
			// A later publication must leave the membership copied during migration intact.
			later := snapshot(t, "a-next")
			later.FinishedAt = "2026-12-10T09:30:11Z"
			later.Folders.Main.Count, later.Folders.Main.Dialogs = "0", []inventory.Dialog{}
			importStatus(t, path, "A", "", save(t, later), "published")
			if after, err := DiffSnapshots(ctx, path, "A", old.FinishedAt, next.FinishedAt); err != nil || !reflect.DeepEqual(after, got) {
				t.Fatalf("later publication changed historical diff = %+v, %v", after, err)
			}
		})
	}
}

func makeLegacySnapshotDB(t *testing.T, path string, version int32) folderinventory.Snapshot {
	t.Helper()
	ctx := t.Context()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	ddl := schema + fmt.Sprintf("PRAGMA application_id = %d; PRAGMA user_version = %d;", applicationID, version)
	if version == folderSchemaVersion {
		ddl += folderSchema
	}
	if _, err := tx.ExecContext(ctx, ddl); err != nil {
		t.Fatal(err)
	}
	empty := snapshot(t, "b-complete")
	empty.FinishedAt = "2026-12-10T09:05:11Z"
	empty.Folders.Main.Count, empty.Folders.Main.Dialogs = "0", []inventory.Dialog{}
	empty.Folders.Archive.Count, empty.Folders.Archive.Dialogs = "0", []inventory.Dialog{}
	for _, entry := range []struct{ profile, file string }{
		{"A", sample("a-complete")}, {"A", sample("a-next")}, {"A", sample("a-partial")},
		{"B", sample("b-complete")}, {"B", save(t, empty)},
	} {
		o, digest, err := inventory.ReadFileWithDigest(entry.file)
		if err != nil {
			t.Fatal(err)
		}
		if err := bindProfile(ctx, tx, entry.profile, o.OwnerUserID, true); err != nil {
			t.Fatal(err)
		}
		summary := o.Summary()
		payload, err := json.Marshal(summary)
		if err != nil {
			t.Fatal(err)
		}
		key := o.FinishedAtSortKey()
		if _, err := tx.ExecContext(ctx, "INSERT INTO observations VALUES (?, ?, ?, ?, ?)",
			entry.profile, key, digest[:], summary.Complete, string(payload)); err != nil {
			t.Fatal(err)
		}
		if summary.Complete {
			if err := publish(ctx, tx, entry.profile, key, o.Folders); err != nil {
				t.Fatal(err)
			}
		}
	}
	folders := folderinventory.Snapshot{
		ObservedAt: time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC), Complete: true, Folders: []folderinventory.Folder{},
	}
	if version == folderSchemaVersion {
		payload, err := json.Marshal(folders)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO folder_snapshots VALUES (?, ?, ?)",
			"A", "2026-12-10T11:00:00.000000000Z", string(payload)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return folders
}
