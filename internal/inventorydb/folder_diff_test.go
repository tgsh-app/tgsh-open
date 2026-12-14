package inventorydb

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
)

func TestFolderDiffExactReadOnlyAndProfileIsolation(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	a := historyFolderSnapshot()
	b := historyFolderSnapshot()
	b.ObservedAt = a.ObservedAt.Add(time.Nanosecond)
	b.Folders[0].Title = "Example renamed"
	for _, s := range []folderinventory.Snapshot{a, b} {
		if _, err := SaveFolders(ctx, path, "example", "101", s); err != nil {
			t.Fatal(err)
		}
	}
	other := a
	other.Folders = []folderinventory.Folder{}
	if _, err := SaveFolders(ctx, path, "example-other", "202", other); err != nil {
		t.Fatal(err)
	}
	before := readBytes(t, path)
	d, err := DiffFolders(ctx, path, "example", a.ObservedAt.In(time.FixedZone("example", 3600)), b.ObservedAt)
	if err != nil || d.Profile != "example" || d.OwnerUserID != "101" || len(d.Definitions) != 2 ||
		d.From.RulesVersion == nil || *d.From.RulesVersion != folderRulesVersion || !d.To.ObservedAt.Equal(b.ObservedAt) {
		t.Fatalf("exact pair = %+v, %v", d, err)
	}
	for _, m := range d.Membership {
		if len(m.Added)+len(m.Removed) != 0 {
			t.Fatalf("another owner's empty snapshot affected comparison: %+v", m)
		}
	}
	for _, at := range []time.Time{a.ObservedAt, b.ObservedAt} {
		same, err := DiffFolders(ctx, path, "example", at, at)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range same.Definitions {
			if len(f.Changes) != 0 {
				t.Fatalf("same instant yielded differences: %+v", f)
			}
		}
	}
	for _, tc := range []struct {
		profile  string
		from, to time.Time
	}{
		{"example", time.Time{}, b.ObservedAt},
		{"example", a.ObservedAt, time.Time{}},
		{"example", a.ObservedAt.Add(-time.Nanosecond), b.ObservedAt},
		{"example", a.ObservedAt, b.ObservedAt.Add(time.Nanosecond)},
		{"absent", a.ObservedAt, b.ObservedAt},
		{"example-other", a.ObservedAt, b.ObservedAt},
	} {
		if _, err := DiffFolders(ctx, path, tc.profile, tc.from, tc.to); err == nil {
			t.Fatalf("missing exact observation accepted: %+v", tc)
		}
	}
	if !bytes.Equal(before, readBytes(t, path)) {
		t.Fatal("folder diff changed database bytes")
	}
}

func TestFolderDiffLegacyNoMigrationOrInventedRows(t *testing.T) {
	for _, version := range []int32{dialogSchemaVersion, folderSchemaVersion, schemaVersion} {
		for _, hasSnapshot := range []bool{false, true} {
			if version == dialogSchemaVersion && hasSnapshot {
				continue
			}
			t.Run(fmt.Sprintf("v%d/snapshot=%t", version, hasSnapshot), func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "legacy.sqlite")
				s := makeFolderHistoryLegacy(t, path, version, hasSnapshot, true)
				// Simulate retained metadata with unavailable historical members.
				if hasSnapshot {
					s.Folders[0].Members = nil
					payload, err := json.Marshal(s)
					if err != nil {
						t.Fatal(err)
					}
					db, err := sql.Open("sqlite", path)
					if err != nil {
						t.Fatal(err)
					}
					_, err = db.ExecContext(t.Context(), "UPDATE folder_snapshots SET snapshot_json = ?", string(payload))
					db.Close()
					if err != nil {
						t.Fatal(err)
					}
				}
				before := readBytes(t, path)
				d, err := DiffFolders(t.Context(), path, "example", s.ObservedAt, s.ObservedAt)
				if hasSnapshot {
					if err != nil || d.From.RulesVersion != nil || d.Membership[1].From.State != "unavailable" || d.Membership[1].From.Count != nil ||
						len(d.Membership[1].From.Reasons) != 1 || d.Membership[1].From.Reasons[0] != "member_rows_unavailable" {
						t.Fatalf("legacy rows invented or unexplained: %+v, %v", d, err)
					}
				} else if err == nil || !strings.Contains(err.Error(), "folder snapshot") {
					t.Fatalf("missing legacy observation unexplained: %v", err)
				}
				if _, err := DiffFolders(t.Context(), path, "example", s.ObservedAt, s.ObservedAt.Add(time.Nanosecond)); err == nil {
					t.Fatal("legacy exact selection fell back")
				}
				if !bytes.Equal(before, readBytes(t, path)) {
					t.Fatal("legacy diff migrated or changed database")
				}
			})
		}
	}
}

func TestFolderDiffMissingDatabaseDoesNotCreate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent.sqlite")
	at := historyFolderSnapshot().ObservedAt
	if _, err := DiffFolders(t.Context(), path, "example", at, at); err == nil {
		t.Fatal("missing database read succeeded")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("read created database: %v", err)
	}
}
