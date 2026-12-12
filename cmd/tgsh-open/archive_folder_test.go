package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/archivefetch"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
	"github.com/tgsh-app/tgsh-open/internal/inventorydb"
)

func TestArchiveUpdateFolderCommandOffline(t *testing.T) {
	dir := t.TempDir()
	inventoryPath := filepath.Join(dir, "inventory.sqlite")
	archivePath := filepath.Join(dir, "archive.sqlite")
	snapshot := folderinventory.Snapshot{
		ObservedAt: time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC), Complete: true,
		Folders: []folderinventory.Folder{{ID: 4, Title: "Test folder", Status: inventory.Complete}},
	}
	if _, err := inventorydb.SaveFolders(t.Context(), inventoryPath, "test-profile", "101", snapshot); err != nil {
		t.Fatal(err)
	}
	var out, diagnostics bytes.Buffer
	if code, err := run(t.Context(), []string{"archive", "update-folder", "--help"}, &out, &diagnostics); code != 0 ||
		err != nil || !strings.Contains(out.String(), "update-folder --db FILE --inventory-db FILE") {
		t.Fatalf("help = (%d, %v), output %q", code, err, out.String())
	}
	out.Reset()
	args := []string{"archive", "update-folder", "--inventory-db", inventoryPath, "--db", archivePath,
		"--profile", "test-profile", "--folder", "4", "--account", "sample",
		"--from", "2026-01-01", "--to", "2026-01-02", "--timezone", "UTC", "--expect-owner", "102"}
	if code, err := run(t.Context(), args, &out, &diagnostics); code != 1 || err == nil ||
		!strings.Contains(err.Error(), "differs from --expect-owner") {
		t.Fatalf("owner conflict = (%d, %v), output %q", code, err, out.String())
	}
	var report archivefetch.FolderUpdateResult
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.OwnerVerified || report.OwnerUserID != "101" ||
		report.Folder.ID != 4 || report.Results == nil || len(report.Results) != 0 || report.Summary.Status != "failed" {
		t.Fatalf("report = %s, %v", out.String(), err)
	}
	out.Reset()
	args[len(args)-1] = "101"
	args = append(args, "--plan", "--config", filepath.Join(dir, "absent.yaml"), "--proxy", "invalid proxy")
	if code, err := run(t.Context(), args, &out, &diagnostics); code != 0 || err != nil {
		t.Fatalf("plan = (%d, %v), output %q", code, err, out.String())
	}
	report = archivefetch.FolderUpdateResult{}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.OwnerVerified || report.OwnerUserID != "101" ||
		report.Mode != "plan" || report.Change != nil || report.Summary.Status != "no_supported_sources" ||
		!report.Summary.SnapshotComplete || !report.Snapshot.ObservedAt.Equal(snapshot.ObservedAt) {
		t.Fatalf("plan report = %s, %v", out.String(), err)
	}
	if _, err := os.Stat(archivePath); !os.IsNotExist(err) || diagnostics.Len() != 0 {
		t.Fatalf("archive stat = %v, diagnostics = %q", err, diagnostics.String())
	}
}
