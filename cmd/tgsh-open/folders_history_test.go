package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/archivefetch"
	"github.com/tgsh-app/tgsh-open/internal/collector"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
	"github.com/tgsh-app/tgsh-open/internal/inventorydb"
)

func TestFoldersHistoryCLI(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	full := folderinventory.Snapshot{
		ObservedAt: time.Date(2026, 12, 1, 10, 0, 0, 123, time.UTC), Complete: true,
		Folders: []folderinventory.Folder{{ID: 2, Title: "Example", Kind: "ordinary", Status: inventory.Complete, Members: []folderinventory.Member{}}},
	}
	partial := folderinventory.Snapshot{ObservedAt: full.ObservedAt.Add(time.Nanosecond), Complete: false,
		Folders: []folderinventory.Folder{{ID: 2, Kind: "ordinary", Status: inventory.Partial,
			Reasons: []string{"unknown_read_state"}, Members: []folderinventory.Member{}}}}
	for i, s := range []folderinventory.Snapshot{full, partial, partial} {
		var out, diagnostics bytes.Buffer
		code, err := runFoldersWithCollector(ctx, []string{"collect", "--db", path, "--profile", "example", "--account", "example"},
			&out, &diagnostics, func(context.Context, collector.Options, io.Writer) (string, *folderinventory.Snapshot, error) {
				return "101", &s, nil
			})
		wantCode := 0
		if i > 0 {
			wantCode = 2
		}
		if code != wantCode || err != nil {
			t.Fatalf("collect %d = %d, %v", i, code, err)
		}
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Invalid local session settings cannot affect these offline commands.
	t.Setenv("TG_PROXY", "invalid")
	runJSON := func(dst any, args ...string) {
		t.Helper()
		var out, diagnostics bytes.Buffer
		code, err := run(ctx, args, &out, &diagnostics)
		if code != 0 || err != nil || diagnostics.Len() != 0 || json.Unmarshal(out.Bytes(), dst) != nil {
			t.Fatalf("%q = %d, %v, output %s, diagnostics %s", args, code, err, &out, &diagnostics)
		}
	}
	var history inventorydb.FolderSnapshots
	runJSON(&history, "folders", "snapshots", "--db", path, "--profile", "example")
	if len(history.Snapshots) != 2 || history.OwnerUserID != "101" || history.Snapshots[0].Order != 1 || history.Snapshots[1].Complete {
		t.Fatalf("history = %+v", history)
	}
	var view inventorydb.FolderView
	runJSON(&view, "folders", "show", "--db", path, "--profile", "example")
	if !reflect.DeepEqual(view.Snapshot, partial) {
		t.Fatalf("default show = %+v", view)
	}
	view = inventorydb.FolderView{}
	runJSON(&view, "folders", "show", "--db", path, "--profile", "example", "--at", full.ObservedAt.In(time.FixedZone("example", 3600)).Format(time.RFC3339Nano))
	if !reflect.DeepEqual(view.Snapshot, full) {
		t.Fatalf("exact show = %+v", view)
	}
	for _, args := range [][]string{
		{"folders", "show", "--db", path, "--profile", "example", "--at", ""},
		{"folders", "show", "--db", path, "--profile", "example", "--at", "invalid"},
		{"folders", "show", "--db", path, "--profile", "example", "--at", "2026-12-01T10:00:00.0000001239Z"},
		{"folders", "show", "--db", path, "--profile", "example", "--at", "0001-01-01T00:00:00Z"},
		{"folders", "show", "--db", path, "--profile", "example", "--at", full.ObservedAt.Add(time.Second).Format(time.RFC3339Nano)},
		{"folders", "snapshots", "--db", path, "--profile", "absent"},
		{"folders", "snapshots", "--db", path, "--profile", "example", "--at", full.ObservedAt.Format(time.RFC3339Nano)},
		{"folders", "snapshots", "extra"},
	} {
		var out, diagnostics bytes.Buffer
		if code, err := run(ctx, args, &out, &diagnostics); code != 1 || err == nil || out.Len() != 0 || diagnostics.Len() != 0 {
			t.Fatalf("invalid args %q = %d, %v, %s", args, code, err, &out)
		}
	}
	for _, subcommand := range []string{"show", "snapshots"} {
		var out, diagnostics bytes.Buffer
		if code, err := run(ctx, []string{"folders", subcommand, "--help"}, &out, &diagnostics); code != 0 || err != nil || !strings.Contains(out.String(), "offline") {
			t.Fatalf("%s help = %d, %v, %s", subcommand, code, err, &out)
		}
	}
	// Existing consumers must still see the latest partial result, even when
	// a complete historical observation is available.
	var planOut, planDiagnostics bytes.Buffer
	archivePath := filepath.Join(t.TempDir(), "archive.sqlite")
	planArgs := []string{"archive", "update-folder", "--plan", "--db", archivePath, "--inventory-db", path,
		"--profile", "example", "--folder", "2", "--account", "example", "--expect-owner", "101",
		"--from", "2026-12-01", "--to", "2026-12-01", "--timezone", "UTC"}
	if code, err := run(ctx, planArgs, &planOut, &planDiagnostics); code != 0 || err != nil {
		t.Fatalf("partial archive plan = %d, %v, %s", code, err, &planOut)
	}
	var report archivefetch.FolderUpdateResult
	if err := json.Unmarshal(planOut.Bytes(), &report); err != nil || report.Snapshot.Complete ||
		!report.Snapshot.ObservedAt.Equal(partial.ObservedAt) {
		t.Fatalf("archive plan replaced latest partial with historical full = %s, %v", &planOut, err)
	}
	if _, err := os.Stat(archivePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("plan created an archive: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("offline reads changed bytes: %v", err)
	}
}

func TestFoldersCollectWithoutObservationPreservesHistory(t *testing.T) {
	for _, existing := range []bool{false, true} {
		for _, returnsError := range []bool{false, true} {
			t.Run(fmt.Sprintf("existing=%t/error=%t", existing, returnsError), func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "inventory.sqlite")
				var before []byte
				if existing {
					if _, err := inventorydb.SaveFolders(t.Context(), path, "example", "101", folderinventory.Snapshot{
						ObservedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Complete: true, Folders: []folderinventory.Folder{},
					}); err != nil {
						t.Fatal(err)
					}
					var err error
					before, err = os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
				}
				var out, diagnostics bytes.Buffer
				code, err := runFoldersWithCollector(t.Context(), []string{"collect", "--db", path, "--profile", "example", "--account", "example"},
					&out, &diagnostics, func(context.Context, collector.Options, io.Writer) (string, *folderinventory.Snapshot, error) {
						if returnsError {
							return "", nil, errors.New("synthetic collection failure")
						}
						return "101", nil, nil
					})
				if code != 1 || err == nil || out.Len() != 0 {
					t.Fatalf("missing observation = %d, %v, %s", code, err, &out)
				}
				after, err := os.ReadFile(path)
				if existing && (err != nil || !bytes.Equal(before, after)) || !existing && !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("missing observation published data: %v", err)
				}
			})
		}
	}
}

func TestFoldersHistoryMigratedConsumers(t *testing.T) {
	for _, version := range []int{2, 3, 4} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			path := filepath.Join(dir, "inventory.sqlite")
			legacy := folderinventory.Snapshot{ObservedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Complete: true,
				Folders: []folderinventory.Folder{{ID: 2, Title: "Example", Kind: "ordinary", Status: inventory.Complete, Members: []folderinventory.Member{}}}}
			makeCLILegacyFolders(t, path, version, legacy)
			var out, diagnostics bytes.Buffer
			if code, err := run(ctx, []string{"db", "import", "--db", path, "--profile", "example", "../../docs/contracts/inventory-v1/examples/a-complete.json"}, &out, &diagnostics); code != 0 || err != nil {
				t.Fatalf("import migrated legacy database: %d, %v", code, err)
			}
			if version == 2 {
				if _, err := inventorydb.SaveFolders(ctx, path, "example", "101", legacy); err != nil {
					t.Fatal(err)
				}
			}
			out.Reset()
			if code, err := run(ctx, []string{"folders", "show", "--db", path, "--profile", "example"}, &out, &diagnostics); code != 0 || err != nil {
				t.Fatalf("show migrated legacy database: %d, %v", code, err)
			}
			var view inventorydb.FolderView
			if err := json.Unmarshal(out.Bytes(), &view); err != nil || !reflect.DeepEqual(view.Snapshot, legacy) {
				t.Fatalf("migrated show = %s, %v", &out, err)
			}
			out.Reset()
			archivePath := filepath.Join(dir, "archive.sqlite")
			args := []string{"archive", "update-folder", "--plan", "--db", archivePath, "--inventory-db", path,
				"--profile", "example", "--folder", "2", "--account", "example", "--expect-owner", "101",
				"--from", "2026-12-01", "--to", "2026-12-01", "--timezone", "UTC", "--config", filepath.Join(dir, "missing.yaml")}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if code, err := run(ctx, args, &out, &diagnostics); code != 0 || err != nil {
				t.Fatalf("archive plan after migration: %d, %v, %s", code, err, &out)
			}
			var report archivefetch.FolderUpdateResult
			if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.OwnerUserID != "101" || report.OwnerVerified ||
				!report.Snapshot.ObservedAt.Equal(legacy.ObservedAt) || !report.Snapshot.Complete {
				t.Fatalf("archive plan = %s, %v", &out, err)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("plan changed inventory: %v", err)
			}
			if _, err := os.Stat(archivePath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("plan created archive: %v", err)
			}
		})
	}
}

// Reconstruct each old schema in a disposable copy before exercising migration.
func makeCLILegacyFolders(t *testing.T, path string, version int, snapshot folderinventory.Snapshot) {
	t.Helper()
	if _, err := inventorydb.SaveFolders(t.Context(), path, "example", "101", snapshot); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ddl := `CREATE TABLE folder_snapshots (
profile TEXT PRIMARY KEY NOT NULL REFERENCES profiles(profile), observed_key TEXT NOT NULL, snapshot_json TEXT NOT NULL
) STRICT;
INSERT INTO folder_snapshots SELECT profile, observed_key, snapshot_json FROM folder_snapshot_history;
DROP TABLE folder_snapshot_history;`
	if version < 4 {
		ddl += "DROP TABLE observation_dialogs; ALTER TABLE observations DROP COLUMN membership_source;"
	}
	if version == 2 {
		ddl += "DROP TABLE folder_snapshots;"
	}
	ddl += fmt.Sprintf("PRAGMA user_version = %d;", version)
	if _, err := db.ExecContext(t.Context(), ddl); err != nil {
		t.Fatal(err)
	}
}
