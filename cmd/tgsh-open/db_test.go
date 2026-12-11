package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tgsh-app/tgsh-open/internal/inventorydb"
)

func TestDBCommands(t *testing.T) {
	db := filepath.Join(t.TempDir(), "inventory.sqlite")
	examples := "../../docs/contracts/inventory-v1/examples"
	runJSON := func(dst any, args ...string) {
		t.Helper()
		var out, diagnostics bytes.Buffer
		code, err := run(t.Context(), append([]string{"db"}, args...), &out, &diagnostics)
		if code != 0 || err != nil || diagnostics.Len() != 0 {
			t.Fatalf("db %q returned (%d, %v), diagnostics %q", args, code, err, diagnostics.String())
		}
		if err := json.Unmarshal(out.Bytes(), dst); err != nil {
			t.Fatalf("db %q: invalid JSON %q: %v", args, out.String(), err)
		}
	}
	var result inventorydb.ImportResult
	runJSON(&result, "import", "--db", db, "--profile", "sample-a", "--bind-owner", "101", filepath.Join(examples, "a-partial.json"))
	if result.Status != "partial" || result.Observation.Complete {
		t.Fatalf("partial import = %+v", result)
	}
	var view inventorydb.View
	runJSON(&view, "show", "--db", db, "--profile", "sample-a")
	if view.LastComplete != nil || view.Dialogs != nil || view.LastAttempt.Archive.Reason != "read_error" {
		t.Fatalf("show after partial = %+v", view)
	}
	runJSON(&result, "import", "--db", db, "--profile", "sample-a", filepath.Join(examples, "a-complete.json"))
	if result.Status != "published" || result.Observation.OwnerUserID != "101" {
		t.Fatalf("complete import = %+v", result)
	}
	runJSON(&view, "show", "--db", db, "--profile", "sample-a")
	if view.Profile != "sample-a" || view.OwnerUserID != "101" || view.LastComplete == nil ||
		view.LastComplete.Main.Count != 2 || view.LastComplete.Archive.Count != 1 || len(view.Dialogs) != 3 ||
		view.Dialogs[2].Folder != "archive" || view.Dialogs[2].PeerType != "user" || view.Dialogs[2].PeerID != "800" {
		t.Fatalf("show after complete = %+v", view)
	}
}

func TestDBCommandErrorsBeforeOpening(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "inventory.sqlite")
	invalid := filepath.Join(dir, "invalid.json")
	if err := os.WriteFile(invalid, []byte(`{"version":2}`), 0600); err != nil {
		t.Fatal(err)
	}
	valid := "../../docs/contracts/inventory-v1/examples/a-complete.json"
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"show", "--db", db, "--profile", "sample-a"}, ""},
		{[]string{"show", "--db", db, "--profile", " "}, "--db and --profile"},
		{[]string{"import", "--profile", "sample-a", valid}, "--db and --profile"},
		{[]string{"import", "--db", db, "--profile", "sample-a", "--bind-owner=", valid}, "--bind-owner must"},
		{[]string{"import", "--db", db, "--profile", "sample-a", ""}, "requires one inventory file"},
		{[]string{"import", "--db", db, "--profile", "sample-a", "--bind-owner", "101", invalid}, "invalid.json"},
		{[]string{"import", "--db", dir, "--profile", "sample-a", "--bind-owner", "101", invalid}, "invalid.json"},
	} {
		var out, diagnostics bytes.Buffer
		code, err := run(t.Context(), append([]string{"db"}, tt.args...), &out, &diagnostics)
		match := err != nil && strings.Contains(err.Error(), tt.want)
		if tt.want == "" {
			match = errors.Is(err, fs.ErrNotExist)
		}
		if code != 1 || !match || out.Len() != 0 || diagnostics.Len() != 0 {
			t.Errorf("db %q returned (%d, %v), stdout %q, diagnostics %q", tt.args, code, err, out.String(), diagnostics.String())
		}
		if _, err := os.Stat(db); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("command created the database: %v", err)
		}
	}
}
