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

func evidenceCLIFixture(t *testing.T, path string) time.Time {
	t.Helper()
	at := time.Date(2001, 1, 1, 10, 0, 0, 0, time.UTC)
	key := inventory.Key{PeerType: "chat", PeerID: "7"}
	scan := &folderinventory.DialogScan{Main: folderinventory.ScanStatus{Status: inventory.Complete}, Archive: folderinventory.ScanStatus{Status: inventory.Complete}}
	dialogs := map[inventory.Key]folderinventory.Dialog{key: {
		Member: folderinventory.Member{Key: key, Kind: "group"}, Category: folderinventory.Group, Unread: new(true),
		Facts: folderinventory.Fact{ListedAt: at, ObservedAt: at, Category: new("group"), UnreadCount: new(1), UnreadMark: new(false), Mention: new(false)},
	}}
	s := folderinventory.Evaluate([]folderinventory.Folder{{ID: 2, Kind: "ordinary", Rules: folderinventory.Rules{Groups: true, ExcludeRead: true}}}, scan, dialogs, at)
	s.Evidence = folderinventory.RetainEvidence("101", at.Add(-time.Second), at.Add(-time.Millisecond), s, dialogs)
	if _, err := inventorydb.SaveFolders(t.Context(), path, "demo", "101", s); err != nil {
		t.Fatal(err)
	}
	return at
}

func TestEvidenceCLIOfflineExplicitVersionAndOldFormats(t *testing.T) {
	t.Setenv("TG_PROXY", "invalid://fictional")
	t.Setenv("APP_ID", "invalid")
	t.Setenv("PATH", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	at := evidenceCLIFixture(t, path)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	call := func(args ...string) []byte {
		t.Helper()
		var out, diagnostics bytes.Buffer
		code, err := run(t.Context(), args, &out, &diagnostics)
		if code != 0 || err != nil || diagnostics.Len() != 0 {
			t.Fatalf("%v: %d %v %s", args, code, err, diagnostics.String())
		}
		return out.Bytes()
	}
	base := []string{"folders", "explain", "--db", path, "--profile", "demo", "--folder", "2", "--at", at.Format(time.RFC3339Nano), "--peer-type", "chat", "--peer-id", "7"}
	old := call(base...)
	if !bytes.Equal(old, call(append(slicesForEvidence(base), "--format-version", "1")...)) {
		t.Fatal("old explain format changed")
	}
	var e folderinventory.EvidenceExplanation
	modern := call(append(slicesForEvidence(base), "--format-version", "2")...)
	if err := json.Unmarshal(modern, &e); err != nil {
		t.Fatal(err)
	}
	if e.Version != 2 || e.Details[0].Outcome != "member" || !reflect.DeepEqual(e.Details[0].Reasons, []string{"count"}) || len(e.Evidence.Facts) != 1 {
		t.Fatalf("v2 explain: %s", modern)
	}
	if !bytes.Equal(modern, call(append(slicesForEvidence(base), "--format-version", "2")...)) {
		t.Fatal("exact explanation changed on replay")
	}
	base = []string{"db", "overview", "--db", path, "--profile", "demo", "--as-of", at.Format(time.RFC3339Nano), "--output", "full"}
	var v1 inventorydb.Overview
	if err := json.Unmarshal(call(base...), &v1); err != nil {
		t.Fatal(err)
	}
	var v2 inventorydb.OverviewV2
	data := call(append(slicesForEvidence(base), "--format-version", "2")...)
	if err := json.Unmarshal(data, &v2); err != nil {
		t.Fatal(err)
	}
	if v1.Version != 1 || v2.Version != 2 || v2.Base.Version != 1 || v2.Evidence.Link != "same_scan" || !v2.Evidence.Folders[0].Complete {
		t.Fatalf("v2 overview: %s", data)
	}
	v1.GeneratedAt = v2.Base.GeneratedAt
	if !reflect.DeepEqual(v1, v2.Base) {
		t.Fatal("v2 changed full v1 base")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("v2 commands changed database bytes")
	}
}

func slicesForEvidence(in []string) []string { return append([]string{}, in...) }

func TestEvidenceCLIRejectsVersionsAndFilteredV2(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.sqlite")
	for _, args := range [][]string{
		{"db", "overview", "--output", "full", "--format-version", "3"},
		{"db", "overview", "--output", "full", "--format-version", "02"},
		{"db", "overview", "--output", "full", "--format-version", "2", "--format-version", "2"},
		{"db", "overview", "--output", "full", "--format-version", "2", "--limit", "0"},
		{"db", "overview", "--output", "full", "--format-version", "2", "--folder", "2"},
		{"db", "overview", "--output", "full", "--format-version", "2", "--peer-type", "user", "--peer-id", "7"},
		{"db", "overview", "--output", "compact", "--format-version", "2"},
		{"db", "overview", "--format-version", "2"},
		{"folders", "explain", "--folder", "2", "--format-version", "3"},
		{"folders", "explain", "--folder", "2", "--format-version="},
		{"folders", "explain", "--folder", "2", "--format-version", "2", "--format-version", "1"},
		{"folders", "explain", "--folder", "2", "--format-version", "2", "--peer-type", "user", "--peer-id", "07"},
	} {
		var out, diagnostics bytes.Buffer
		args = append(slicesForEvidence(args), "--db", path, "--profile", "demo")
		code, err := run(t.Context(), args, &out, &diagnostics)
		if code != 1 || err == nil || out.Len() != 0 || diagnostics.Len() != 0 || strings.Contains(err.Error(), "no such file") {
			t.Fatalf("invalid request reached storage: %v: %d %v %s", args, code, err, out.String())
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("invalid requests created database")
	}
}

func TestEvidenceCLIMissingExactObservation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	at := evidenceCLIFixture(t, path)
	var out, diagnostics bytes.Buffer
	code, err := run(t.Context(), []string{"folders", "explain", "--db", path, "--profile", "demo", "--folder", "2", "--format-version", "2", "--at", at.Add(-time.Nanosecond).Format(time.RFC3339Nano)}, &out, &diagnostics)
	if code != 1 || err == nil || out.Len() != 0 {
		t.Fatalf("missing observation fell back: %d %v %s", code, err, out.String())
	}
	for _, args := range [][]string{{"folders", "explain", "--help"}, {"db", "overview", "--help"}} {
		out.Reset()
		code, err := run(t.Context(), args, &out, &diagnostics)
		if code != 0 || err != nil || !strings.Contains(out.String(), "--format-version") {
			t.Fatalf("v2 help missing: %d %v %s", code, err, out.String())
		}
	}
}
