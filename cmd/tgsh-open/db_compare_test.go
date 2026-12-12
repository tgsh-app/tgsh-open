package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tgsh-app/tgsh-open/internal/inventorydb"
)

func TestDBSnapshotComparisonCommands(t *testing.T) {
	db := filepath.Join(t.TempDir(), "inventory.sqlite")
	examples := "../../docs/contracts/inventory-v1/examples"
	runJSON := func(dst any, args ...string) {
		t.Helper()
		var out, diagnostics bytes.Buffer
		command := append([]string{"db", args[0], "--db", db}, args[1:]...)
		code, err := run(t.Context(), command, &out, &diagnostics)
		if code != 0 || err != nil || diagnostics.Len() != 0 {
			t.Fatalf("db %q returned (%d, %v), diagnostics %q", args, code, err, diagnostics.String())
		}
		if err := json.Unmarshal(out.Bytes(), dst); err != nil {
			t.Fatalf("db %q: invalid JSON %q: %v", args, out.String(), err)
		}
	}
	var imported inventorydb.ImportResult
	runJSON(&imported, "import", "--profile", "sample-a", "--bind-owner", "101", filepath.Join(examples, "a-complete.json"))
	runJSON(&imported, "import", "--profile", "sample-b", "--bind-owner", "202", filepath.Join(examples, "b-complete.json"))
	runJSON(&imported, "import", "--profile", "sample-a", filepath.Join(examples, "a-partial.json"))

	var comparison inventorydb.ProfileComparison
	runJSON(&comparison, "compare", "--first", "sample-a", "--second", "sample-b")
	if !comparison.First.Complete || !comparison.Second.Complete ||
		len(comparison.Common) != 1 || len(comparison.OnlyFirst) != 2 || len(comparison.OnlySecond) != 2 ||
		comparison.First.Source != "gotd" || comparison.First.FinishedAt != "2026-12-10T09:00:10Z" {
		t.Fatalf("compare latest complete = %+v", comparison)
	}
	runJSON(&comparison, "compare", "--first", "sample-a", "--first-at", "2026-12-10T10:00:10Z",
		"--second", "sample-b", "--second-at", "2026-12-10T09:05:10Z")
	if comparison.First.Complete || len(comparison.UnknownInFirst) != 2 || len(comparison.OnlySecond) != 0 {
		t.Fatalf("compare partial = %+v", comparison)
	}

	runJSON(&imported, "import", "--profile", "sample-a", filepath.Join(examples, "a-next.json"))
	var snapshots []inventorydb.Snapshot
	runJSON(&snapshots, "snapshots", "--profile", "sample-a")
	if len(snapshots) != 3 || snapshots[0].Complete || !snapshots[1].Complete || !snapshots[2].Complete {
		t.Fatalf("snapshots = %+v", snapshots)
	}
	var diff inventorydb.SnapshotDiff
	runJSON(&diff, "diff", "--profile", "sample-a", "--from", snapshots[2].FinishedAt, "--to", snapshots[1].FinishedAt)
	if diff.From.Profile != "sample-a" || diff.To.OwnerUserID != "101" ||
		len(diff.Added) != 1 || len(diff.Removed) != 1 || len(diff.Moved) != 2 {
		t.Fatalf("diff = %+v", diff)
	}
	var out, diagnostics bytes.Buffer
	code, err := run(t.Context(), []string{"db", "diff", "--db", db, "--profile", "sample-a",
		"--from", snapshots[1].FinishedAt, "--to", snapshots[0].FinishedAt}, &out, &diagnostics)
	if code != 1 || err == nil || !strings.Contains(err.Error(), "both snapshots must be complete") || out.Len() != 0 {
		t.Fatalf("diff against partial: code=%d err=%v stdout=%q", code, err, out.String())
	}
}
