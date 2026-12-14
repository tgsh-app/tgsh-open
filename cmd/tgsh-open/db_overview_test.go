package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
	"github.com/tgsh-app/tgsh-open/internal/inventorydb"
)

func TestDBOverviewOfflineFullAndSummary(t *testing.T) {
	// Unusable session configuration and executable lookup cannot affect reads.
	t.Setenv("TG_PROXY", "invalid://fictional")
	t.Setenv("APP_ID", "invalid")
	t.Setenv("PATH", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	inventoryAtCLIFixture(t, path, "a-complete", "2001-01-01T09:00:00Z", "2001-01-01T09:00:10Z", "101")
	inventoryAtCLIFixture(t, path, "a-partial", "2001-01-01T10:00:00Z", "2001-01-01T10:00:10Z", "")
	key := inventory.Key{PeerType: "user", PeerID: "800"}
	snapshot := folderinventory.Evaluate([]folderinventory.Folder{
		{ID: 2, Title: "Fictional same title", Kind: "ordinary", Rules: folderinventory.Rules{Pinned: []folderinventory.RulePeer{{Key: key}}}},
		{ID: 3, Title: "Fictional same title", Kind: "ordinary", Rules: folderinventory.Rules{Include: []folderinventory.RulePeer{{Key: key}}}},
	}, nil, map[inventory.Key]folderinventory.Dialog{key: {Member: folderinventory.Member{Key: key, Kind: "dm"}}}, time.Date(2001, 1, 1, 9, 30, 0, 0, time.UTC))
	if _, err := inventorydb.SaveFolders(t.Context(), path, "demo", "101", snapshot); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ordinary, err := inventorydb.Show(t.Context(), path, "demo")
	if err != nil {
		t.Fatal(err)
	}
	base := []string{"db", "overview", "--db", path, "--profile", "demo", "--as-of", "2001-01-01T10:00:10Z"}
	for _, spec := range []struct {
		flags []string
		check func(*testing.T, []byte)
	}{
		{[]string{"--output", "full"}, func(t *testing.T, data []byte) {
			var got inventorydb.Overview
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if got.Format != "account-overview" || got.Version != 1 || got.Inventory.Selected.FinishedAt != "2001-01-01T09:00:10Z" ||
				got.Inventory.LastAttempt.Complete || len(got.Inventory.Dialogs) != 3 || len(got.Folders.Items) != 2 || got.Truncated {
				t.Fatalf("full = %+v", got)
			}
			for _, forbidden := range []string{"title", "username", "Fictional", "profile", path, "demo"} {
				if bytes.Contains(data, []byte(forbidden)) {
					t.Fatalf("full disclosed %q", forbidden)
				}
			}
		}},
		{[]string{"--output", "compact", "--folder", "2", "--limit", "1"}, func(t *testing.T, data []byte) {
			var got inventorydb.OverviewSummary
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if got.Format != "account-overview-summary" || got.Filters.Folder != 2 || got.Matched != 1 || got.Returned != 1 || *got.Counts.InventoryUnique != 3 || *got.Counts.Overlapping != 1 {
				t.Fatalf("compact = %+v", got)
			}
		}},
		{[]string{"--output", "count"}, func(t *testing.T, data []byte) {
			var got inventorydb.OverviewSummary
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if got.Returned != 0 || !got.Truncated || got.Matched != 3 || *got.Counts.OutsideFolders != 2 || *got.Counts.UnknownFolders != 0 {
				t.Fatalf("count = %+v", got)
			}
		}},
		{nil, func(t *testing.T, data []byte) {
			for _, want := range []string{"Account 101", "last attempt 2001-01-01T10:00:10Z (complete=false)", "main 2; archive 1", "truncated=false", "--peer-type TYPE", "--folder ID", "--output full"} {
				if !bytes.Contains(data, []byte(want)) {
					t.Fatalf("text missing %q: %s", want, data)
				}
			}
		}},
	} {
		var out, diagnostics bytes.Buffer
		code, err := run(t.Context(), append(append([]string{}, base...), spec.flags...), &out, &diagnostics)
		if code != 0 || err != nil || diagnostics.Len() != 0 {
			t.Fatalf("%v: code %d, err %v, diagnostics %q", spec.flags, code, err, diagnostics.String())
		}
		spec.check(t, out.Bytes())
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("overview modified the database")
	}
	var out, diagnostics bytes.Buffer
	code, err := run(t.Context(), []string{"db", "show", "--db", path, "--profile", "demo"}, &out, &diagnostics)
	var got inventorydb.View
	if code != 0 || err != nil || json.Unmarshal(out.Bytes(), &got) != nil || !reflect.DeepEqual(got, ordinary) {
		t.Fatal("existing db show changed")
	}
}

func TestDBOverviewRejectsFilteredFullAndInvalidRequests(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.sqlite")
	base := []string{"db", "overview", "--db", path, "--profile", "demo"}
	for _, flags := range [][]string{
		{"--output", "full", "--limit", "0"}, {"--output", "full", "--kind", "dm"},
		{"--output", "full", "--folder", "2"}, {"--output", "full", "--placement", "main"},
		{"--output", "full", "--problem", "unresolved"}, {"--output", "full", "--peer-type", "user", "--peer-id", "8"},
		{"--output", "count", "--limit", "1"}, {"--limit", "-1"}, {"--limit", "1001"},
		{"--folder", "0"}, {"--folder", "Fictional"}, {"--kind", "invalid"}, {"--placement", "invalid"}, {"--problem", "invalid"},
		{"--peer-type", "user"}, {"--peer-id", "8"}, {"--peer-type", "user", "--peer-id", "08"},
		{"--peer-type=", "--peer-id="},
		{"--output", "invalid"}, {"--as-of="}, {"--as-of", "2001-01-01T00:00:00Z", "--as-of", "2001-01-01T00:00:00Z"},
		{"--at", "2001-01-01T00:00:00Z"}, {"--snippet-chars", "20"}, {"extra"},
	} {
		var out, diagnostics bytes.Buffer
		code, err := run(t.Context(), append(append([]string{}, base...), flags...), &out, &diagnostics)
		if code != 1 || err == nil || out.Len() != 0 || diagnostics.Len() != 0 {
			t.Fatalf("%v: %d, %v, %q", flags, code, err, out.String())
		}
		if strings.Contains(err.Error(), "no such file") {
			t.Fatalf("request reached database before validation: %v", flags)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("missing database was created: %v", err)
	}
}

func TestDBOverviewHelpAndFolderOnly(t *testing.T) {
	for _, args := range [][]string{{"db", "overview", "--help"}, {"help", "db", "overview"}, {"db", "--help"}} {
		var out, diagnostics bytes.Buffer
		code, err := run(t.Context(), args, &out, &diagnostics)
		if code != 0 || err != nil || !strings.Contains(out.String(), "db overview") {
			t.Fatalf("help %v: %d, %v, %q", args, code, err, out.String())
		}
	}
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	f := folderinventory.Snapshot{ObservedAt: time.Date(2001, 1, 1, 9, 0, 0, 0, time.UTC), Complete: true, Folders: []folderinventory.Folder{}}
	if _, err := inventorydb.SaveFolders(t.Context(), path, "demo", "101", f); err != nil {
		t.Fatal(err)
	}
	base := []string{"db", "overview", "--db", path, "--profile", "demo", "--output", "full"}
	var out, diagnostics bytes.Buffer
	code, err := run(t.Context(), base, &out, &diagnostics)
	var got inventorydb.Overview
	if code != 0 || err != nil || json.Unmarshal(out.Bytes(), &got) != nil || got.Inventory != nil || got.Folders == nil || !got.Folders.Complete || got.Folders.Items == nil {
		t.Fatalf("folder-only: %d, %v, %s", code, err, out.String())
	}
	for _, extra := range [][]string{{"--as-of", "2000-01-01T00:00:00Z"}, {"--as-of", "2001-01-01T09:00:00+00:00"}, {"--profile", "absent"}} {
		out.Reset()
		code, err := run(t.Context(), append(append([]string{}, base...), extra...), &out, &diagnostics)
		if code != 1 || err == nil || out.Len() != 0 {
			t.Fatalf("no data %v: %d, %v, %s", extra, code, err, out.String())
		}
	}
}
