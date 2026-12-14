package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
	"github.com/tgsh-app/tgsh-open/internal/inventorydb"
)

func TestFoldersExplainHistoryOffline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	keys := []inventory.Key{{PeerType: "user", PeerID: "7"}, {PeerType: "chat", PeerID: "7"},
		{PeerType: "channel", PeerID: "42"}, {PeerType: "channel", PeerID: "43"}, {PeerType: "user", PeerID: "8"}}
	folder := folderinventory.Folder{ID: 2, Kind: "ordinary", Rules: folderinventory.Rules{Groups: true,
		Pinned: []folderinventory.RulePeer{{Key: keys[0]}}}}
	dialogs := make(map[inventory.Key]folderinventory.Dialog)
	for _, key := range keys {
		folder.Rules.Include = append(folder.Rules.Include, folderinventory.RulePeer{Key: key})
		dialogs[key] = folderinventory.Dialog{Member: folderinventory.Member{Key: key}}
	}
	scan := &folderinventory.DialogScan{Main: folderinventory.ScanStatus{Status: inventory.Complete}, Archive: folderinventory.ScanStatus{Status: inventory.Complete}}
	at := time.Date(2026, 12, 1, 10, 0, 0, 123, time.UTC)
	full := folderinventory.Evaluate([]folderinventory.Folder{folder}, scan, dialogs, at)
	delete(dialogs, keys[4])
	scan = &folderinventory.DialogScan{Main: scan.Main, Archive: folderinventory.ScanStatus{Status: inventory.Partial, Reason: "read_error"}}
	partial := folderinventory.Evaluate([]folderinventory.Folder{folder}, scan, dialogs, at.Add(time.Nanosecond))
	for _, snapshot := range []folderinventory.Snapshot{full, partial} {
		if _, err := inventorydb.SaveFolders(t.Context(), path, "example", "101", snapshot); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := inventorydb.SaveFolders(t.Context(), path, "other", "202", folderinventory.Snapshot{ObservedAt: partial.ObservedAt, Complete: true,
		Folders: []folderinventory.Folder{{ID: 2, Kind: "shared", Status: inventory.Complete, Members: []folderinventory.Member{}}}}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TG_PROXY", "invalid")
	for _, tc := range []struct {
		profile, owner, outcome string
		at                      string
		count                   int
	}{
		{"example", "101", "unknown", "", 4},
		{"example", "101", "member", at.In(time.FixedZone("example", 3600)).Format(time.RFC3339Nano), 5},
		{"other", "202", "not_matched", "", 0},
	} {
		args := []string{"folders", "explain", "--db", path, "--profile", tc.profile, "--folder", "2", "--peer-type", "user", "--peer-id", "8"}
		if tc.at != "" {
			args = append(args, "--at", tc.at)
		}
		var out, diagnostics bytes.Buffer
		code, err := run(t.Context(), args, &out, &diagnostics)
		var got struct {
			Profile     string `json:"profile"`
			OwnerUserID string `json:"owner_user_id"`
			folderinventory.Explanation
		}
		if code != 0 || err != nil || diagnostics.Len() != 0 || json.Unmarshal(out.Bytes(), &got) != nil {
			t.Fatalf("explain = %d, %v, %s, %s", code, err, &out, &diagnostics)
		}
		if got.Profile != tc.profile || got.OwnerUserID != tc.owner || got.MemberCount != tc.count || got.Peer.Outcome != tc.outcome {
			t.Fatalf("explanation = %s", &out)
		}
		if tc.outcome == "unknown" && (len(got.Unresolved) != 1 || got.Unresolved[0] != keys[4] || !slices.Contains(got.Peer.Reasons, "incomplete_dialog_scan")) {
			t.Fatalf("partial explanation = %s", &out)
		}
	}
	base := []string{"folders", "explain", "--db", path, "--profile", "example", "--folder", "2"}
	var folderOut, folderDiagnostics bytes.Buffer
	if code, err := run(t.Context(), base, &folderOut, &folderDiagnostics); code != 0 || err != nil || folderDiagnostics.Len() != 0 {
		t.Fatalf("folder explanation = %d, %v, %s", code, err, &folderOut)
	}
	var folderOnly map[string]json.RawMessage
	if err := json.Unmarshal(folderOut.Bytes(), &folderOnly); err != nil || folderOnly["peer"] != nil || string(folderOnly["member_count"]) != "4" {
		t.Fatalf("optional peer result = %s, %v", &folderOut, err)
	}
	for _, extra := range [][]string{
		{"--folder", "0"}, {"--folder", "9"}, {"--profile", "absent"}, {"extra"},
		{"--peer-type", "user"}, {"--peer-id", "7"}, {"--peer-type", "", "--peer-id", ""},
		{"--peer-type", "unknown", "--peer-id", "7"}, {"--peer-type", "user", "--peer-id", "07"},
		{"--peer-type", "channel", "--peer-id", "-42"}, {"--peer-type", "user", "--peer-id", "9223372036854775808"},
		{"--at", ""}, {"--at", "invalid"}, {"--at", "0001-01-01T00:00:00Z"},
		{"--at", "2026-12-01T10:00:00.0000001239Z"}, {"--at", at.Add(time.Second).Format(time.RFC3339Nano)},
		{"--account", "example"},
	} {
		var out, diagnostics bytes.Buffer
		if code, err := run(t.Context(), append(slices.Clone(base), extra...), &out, &diagnostics); code != 1 || err == nil || out.Len() != 0 || diagnostics.Len() != 0 {
			t.Fatalf("invalid %q = %d, %v, %s", extra, code, err, &out)
		}
	}
	for _, args := range [][]string{{"folders", "explain", "--help"}, {"help", "folders", "explain"}, {"folders", "--help"}} {
		var out, diagnostics bytes.Buffer
		if code, err := run(t.Context(), args, &out, &diagnostics); code != 0 || err != nil || !strings.Contains(out.String(), "folders explain --db") {
			t.Fatalf("help = %d, %v, %s", code, err, &out)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("explanation changed database bytes: %v", err)
	}
}

func TestFoldersExplainLegacyReadOnly(t *testing.T) {
	for _, version := range []int{2, 3, 4} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "inventory.sqlite")
			snapshot := folderinventory.Snapshot{ObservedAt: time.Date(2026, 12, 1, 0, 0, 0, 123, time.UTC), Complete: false,
				Folders: []folderinventory.Folder{{ID: 2, Kind: "ordinary", Status: inventory.Partial, Rules: folderinventory.Rules{Contacts: true},
					Reasons: []string{"unknown_category"}, Members: []folderinventory.Member{}}}}
			makeCLILegacyFolders(t, path, version, snapshot)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, exact := range []bool{false, true} {
				args := []string{"folders", "explain", "--db", path, "--profile", "example", "--folder", "2", "--peer-type", "user", "--peer-id", "7"}
				if exact {
					args = append(args, "--at", snapshot.ObservedAt.Format(time.RFC3339Nano))
				}
				var out, diagnostics bytes.Buffer
				code, err := run(t.Context(), args, &out, &diagnostics)
				if version == 2 {
					if code != 1 || err == nil || out.Len() != 0 {
						t.Fatalf("invented legacy snapshot = %d, %v, %s", code, err, &out)
					}
				} else {
					var got folderinventory.Explanation
					if code != 0 || err != nil || json.Unmarshal(out.Bytes(), &got) != nil || !got.ObservedAt.Equal(snapshot.ObservedAt) || got.Peer.Outcome != "unknown" || !slices.Contains(got.UnavailableInputs, "contact_status_not_retained") {
						t.Fatalf("legacy explanation = %d, %v, %s", code, err, &out)
					}
				}
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("legacy read migrated or modified the database: %v", err)
			}
		})
	}
}

func TestFoldersExplainMissingDatabaseDoesNotCreate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent.sqlite")
	var out, diagnostics bytes.Buffer
	code, err := run(t.Context(), []string{"folders", "explain", "--db", path, "--profile", "example", "--folder", "2"}, &out, &diagnostics)
	if code != 1 || err == nil || out.Len() != 0 {
		t.Fatalf("missing database = %d, %v, %s", code, err, &out)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("missing database was created: %v", err)
	}
}
