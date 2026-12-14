package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/inventorydb"
)

func inventoryAtCLIFixture(t *testing.T, path, fixture, start, finish, owner string) {
	t.Helper()
	o, err := inventory.ReadFile(filepath.Join("../../docs/contracts/inventory-v1/examples", fixture+".json"))
	if err != nil {
		t.Fatal(err)
	}
	o.StartedAt, o.FinishedAt = start, finish
	var data bytes.Buffer
	if err := inventory.WriteJSON(&data, o); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "snapshot.json")
	if err := os.WriteFile(file, data.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := inventorydb.Import(t.Context(), path, "demo", owner, file); err != nil {
		t.Fatal(err)
	}
}

func TestDBInventoryAtCLIAndDefaultRegression(t *testing.T) {
	t.Setenv("TG_PROXY", "invalid://fictional")
	t.Setenv("APP_ID", "invalid")
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	inventoryAtCLIFixture(t, path, "a-complete", "2001-01-01T09:00:00Z", "2001-01-01T09:00:10Z", "101")
	inventoryAtCLIFixture(t, path, "a-partial", "2001-01-01T10:00:00Z", "2001-01-01T10:00:10Z", "")
	inventoryAtCLIFixture(t, path, "a-next", "2001-01-01T11:00:00Z", "2001-01-01T11:00:10Z", "")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	base := []string{"db", "show", "--db", path, "--profile", "demo"}
	for _, flags := range [][]string{
		{"--as-of", "2001-01-01T10:00:10Z"},
		{"--as-of", "2001-01-01T11:00:10Z", "--at", "2001-01-01T10:00:10.000Z"},
		{"--at", "2001-01-01T10:00:10Z"},
	} {
		var out, diagnostics bytes.Buffer
		code, err := run(t.Context(), append(append([]string{}, base...), flags...), &out, &diagnostics)
		if code != 0 || err != nil || diagnostics.Len() != 0 {
			t.Fatalf("slice flags %v: %d, %v, %q", flags, code, err, diagnostics.String())
		}
		var got inventorydb.InventoryAtView
		if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.Format != "account-overview" || got.Version != 1 || got.Folders != nil {
			t.Fatalf("slice JSON: %s, %v", out.String(), err)
		}
		if len(flags) == 2 && flags[0] == "--as-of" {
			if got.Inventory.Selected.FinishedAt != "2001-01-01T09:00:10Z" || got.Inventory.LastAttempt.FinishedAt != "2001-01-01T10:00:10Z" || len(got.Inventory.Dialogs) != 3 {
				t.Fatalf("cutoff selection: %+v", got)
			}
		} else if got.Inventory.Selected.Complete || len(got.Inventory.Dialogs) != 2 || got.Inventory.LastAttempt.FinishedAt != "2001-01-01T11:00:10Z" {
			t.Fatalf("exact selection or latest pointer: %+v", got)
		}
		for _, forbidden := range []string{"demo", path, "title", "username", "profile", "forbidden"} {
			if strings.Contains(out.String(), forbidden) {
				t.Fatalf("slice disclosed %q", forbidden)
			}
		}
	}
	// Default output is still exactly the established View, including details.
	want, err := inventorydb.Show(t.Context(), path, "demo")
	if err != nil {
		t.Fatal(err)
	}
	var out, diagnostics bytes.Buffer
	code, err := run(t.Context(), base, &out, &diagnostics)
	var got inventorydb.View
	if code != 0 || err != nil || json.Unmarshal(out.Bytes(), &got) != nil || !reflect.DeepEqual(got, want) || diagnostics.Len() != 0 {
		t.Fatalf("default show changed: %d, %v, %q", code, err, out.String())
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("slice reads modified the source")
	}
}

func TestDBInventoryAtCLIWarningsAndNoData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	inventoryAtCLIFixture(t, path, "a-partial", "2001-01-01T10:00:00Z", "2001-01-01T10:00:10Z", "101")
	var out, diagnostics bytes.Buffer
	selector := inventorydb.InventoryAtSelector{Profile: "demo", AsOf: "2001-01-01T10:00:10Z"}
	code, err := runDBInventoryAt(t.Context(), path, selector, &out, &diagnostics)
	var got inventorydb.InventoryAtView
	if code != 0 || err != nil || json.Unmarshal(out.Bytes(), &got) != nil || got.Inventory.LastComplete != nil ||
		!strings.Contains(diagnostics.String(), "Warning: no complete observation") || !strings.Contains(diagnostics.String(), "unknown") {
		t.Fatalf("partial-only warning: %d, %v, %q, %q", code, err, out.String(), diagnostics.String())
	}
	out.Reset()
	diagnostics.Reset()
	selector.AsOf = "2001-01-01T09:00:00Z"
	code, err = runDBInventoryAt(t.Context(), path, selector, &out, &diagnostics)
	if code != 1 || !errors.Is(err, inventorydb.ErrNoInventoryAt) || out.Len() != 0 || diagnostics.Len() != 0 {
		t.Fatalf("no data before first snapshot: %d, %v, %q", code, err, out.String())
	}
}

func TestDBInventoryAtCLIUnavailableKeysWarning(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	inventoryAtCLIFixture(t, path, "a-complete", "2001-01-01T09:00:00Z", "2001-01-01T09:00:10Z", "101")
	// Model a summary-only observation without borrowing the published rows.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(t.Context(), "UPDATE observations SET membership_source = NULL")
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out, diagnostics bytes.Buffer
	code, err := runDBInventoryAt(t.Context(), path, inventorydb.InventoryAtSelector{Profile: "demo", AsOf: "2001-01-01T09:00:10Z"}, &out, &diagnostics)
	var got inventorydb.InventoryAtView
	if code != 0 || err != nil || json.Unmarshal(out.Bytes(), &got) != nil || got.Inventory.Dialogs != nil ||
		!strings.Contains(diagnostics.String(), "historical keys were not retained") {
		t.Fatalf("unavailable keys: %d, %v, %q, %q", code, err, out.String(), diagnostics.String())
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("unavailable-key read changed database bytes")
	}
}

func TestDBInventoryAtCLIRejectsAmbiguousRequests(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	inventoryAtCLIFixture(t, path, "a-complete", "2001-01-01T09:00:00Z", "2001-01-01T09:00:10Z", "101")
	for _, flags := range [][]string{
		{"--as-of="}, {"--at="},
		{"--as-of", "2001-01-01T10:00:00+00:00"},
		{"--at", "2001-01-01T09:30:00Z"},
		{"--as-of", "2001-01-01T10:00:00Z", "--as-of", "2001-01-01T11:00:00Z"},
		{"--at", "2001-01-01T09:00:10Z", "--at", "2001-01-01T09:00:10Z"},
		{"--as-of", "2001-01-01T09:00:00Z", "--at", "2001-01-01T09:00:10Z"},
		{"--as-of", "2001-01-01T10:00:00Z", "--output", "keys"},
		{"--at", "2001-01-01T09:00:10Z", "--limit", "1"},
		{"--at", "2001-01-01T09:00:10Z", "--snippet-chars", "20"},
	} {
		var out, diagnostics bytes.Buffer
		args := append([]string{"db", "show", "--db", path, "--profile", "demo"}, flags...)
		code, err := run(t.Context(), args, &out, &diagnostics)
		if code != 1 || err == nil || out.Len() != 0 || diagnostics.Len() != 0 {
			t.Fatalf("invalid slice %v: %d, %v, %q", flags, code, err, out.String())
		}
	}
	var out, diagnostics bytes.Buffer
	code, err := run(t.Context(), []string{"db", "show", "--help"}, &out, &diagnostics)
	if code != 0 || err != nil || !strings.Contains(out.String(), "--as-of") || !strings.Contains(out.String(), "--at") || !strings.Contains(out.String(), "folders=null") {
		t.Fatalf("slice help: %d, %v, %q", code, err, out.String())
	}
}
