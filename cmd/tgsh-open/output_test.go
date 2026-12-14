package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/inventorydb"
	"github.com/tgsh-app/tgsh-open/internal/outputview"
)

func outputInventory(t *testing.T, status string, n int) string {
	t.Helper()
	o := inventory.Observation{Format: "inventory", Version: json.Number("1"), Source: "gotd",
		OwnerUserID: "9007199254740993", StartedAt: "2026-01-01T00:00:00Z", FinishedAt: "2026-01-01T00:00:01Z",
		Folders: inventory.Folders{
			Main:    inventory.Folder{Status: status, Count: json.Number(fmt.Sprint(n)), Dialogs: []inventory.Dialog{}},
			Archive: inventory.Folder{Status: "complete", Count: json.Number("0"), Dialogs: []inventory.Dialog{}},
		}}
	if status == "partial" {
		o.Folders.Main.Reason = "limit"
	}
	for i := range n {
		title := "SENSITIVE_TITLE Пример 世界 " + strings.Repeat("я", 300)
		username := "SENSITIVE_USERNAME"
		o.Folders.Main.Dialogs = append(o.Folders.Main.Dialogs, inventory.Dialog{
			Key:  inventory.Key{PeerType: "channel", PeerID: fmt.Sprint(9007199254740993 + int64(i))},
			Kind: "broadcast", Title: &title, Username: &username,
		})
	}
	data, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "SENSITIVE_PATH.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func runOutput(t *testing.T, args ...string) []byte {
	t.Helper()
	var out, diagnostics, logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	code, err := run(t.Context(), args, &out, &diagnostics)
	if code != 0 || err != nil || diagnostics.Len() != 0 || logs.Len() != 0 {
		t.Fatalf("%q = (%d, %v), diagnostics %q, logs %q", args, code, err, &diagnostics, &logs)
	}
	return out.Bytes()
}

func TestOutputInventoryDefaultAndProjection(t *testing.T) {
	path := outputInventory(t, "complete", 3)
	o, err := inventory.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var baseline bytes.Buffer
	if err := inventory.WriteJSON(&baseline, o); err != nil {
		t.Fatal(err)
	}
	if got := runOutput(t, "list", path); !bytes.Equal(got, baseline.Bytes()) {
		t.Fatal("default list changed")
	}
	for _, mode := range []string{"count", "keys", "compact"} {
		args := []string{"list", "--output", mode}
		if mode != "count" {
			args = append(args, "--limit", "1")
		}
		if mode == "compact" {
			args = append(args, "--snippet-chars", "12")
		}
		data := runOutput(t, append(args, path)...)
		var result outputview.Result[inventoryOutputRow]
		if err := json.Unmarshal(data, &result); err != nil || result.Total != 3 || result.SourceStatus != "complete" || result.Scope.OwnerUserID != o.OwnerUserID {
			t.Fatalf("%s: %s, %v", mode, data, err)
		}
		if mode == "count" {
			if result.Returned != 0 || result.HasMore || len(result.Items) != 0 || bytes.Contains(data, []byte("peer_id")) {
				t.Fatal(string(data))
			}
		} else if result.Returned != 1 || !result.HasMore || result.Items[0].PeerID != "9007199254740993" || result.Items[0].PeerType != "channel" {
			t.Fatal(string(data))
		}
		if mode == "compact" {
			if result.Items[0].Title == nil || !result.Items[0].Title.Truncated {
				t.Fatal(string(data))
			}
		} else {
			for _, forbidden := range []string{"SENSITIVE", "title", "username", "reason", "path"} {
				if bytes.Contains(data, []byte(forbidden)) {
					t.Fatalf("%s leaked %s", mode, forbidden)
				}
			}
		}
	}
	search := runOutput(t, "search", "--title", "世界", "--output", "keys", "--limit", "2", path)
	var result outputview.Result[inventoryOutputRow]
	if err := json.Unmarshal(search, &result); err != nil || result.Total != 3 || result.Returned != 2 {
		t.Fatalf("search: %s, %v", search, err)
	}
	empty := runOutput(t, "search", "--id", "1", "--output", "keys", path)
	if err := json.Unmarshal(empty, &result); err != nil || result.Total != 0 || result.Items == nil || result.HasMore {
		t.Fatalf("empty: %s, %v", empty, err)
	}
}

func TestOutputInventoryPartialAndDatabase(t *testing.T) {
	partial := outputInventory(t, "partial", 1)
	data := runOutput(t, "list", "--output=count", partial)
	var result outputview.Result[inventoryOutputRow]
	if err := json.Unmarshal(data, &result); err != nil || result.Total != 1 || result.SourceStatus != "partial" {
		t.Fatalf("partial: %s, %v", data, err)
	}
	db := filepath.Join(t.TempDir(), "SENSITIVE_DB.sqlite")
	if _, err := inventorydb.Import(t.Context(), db, "SENSITIVE_PROFILE", "9007199254740993", partial); err != nil {
		t.Fatal(err)
	}
	data = runOutput(t, "db", "show", "--db", db, "--profile", "SENSITIVE_PROFILE", "--output", "keys")
	if err := json.Unmarshal(data, &result); err != nil || result.SourceStatus != "unavailable" || result.Total != 0 || bytes.Contains(data, []byte("SENSITIVE")) {
		t.Fatalf("unpublished: %s, %v", data, err)
	}
	complete := outputInventory(t, "complete", 2)
	// A distinct finish instant avoids a conflicting import.
	b, _ := os.ReadFile(complete)
	b = bytes.ReplaceAll(b, []byte("00:00:01Z"), []byte("00:00:02Z"))
	if err := os.WriteFile(complete, b, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := inventorydb.Import(t.Context(), db, "SENSITIVE_PROFILE", "", complete); err != nil {
		t.Fatal(err)
	}
	data = runOutput(t, "db", "show", "--db", db, "--profile", "SENSITIVE_PROFILE", "--output", "count")
	if err := json.Unmarshal(data, &result); err != nil || result.SourceStatus != "complete" || result.Total != 2 || result.Scope.FinishedAt != "2026-01-01T00:00:02Z" {
		t.Fatalf("published: %s, %v", data, err)
	}
	b, err := os.ReadFile(partial)
	if err != nil {
		t.Fatal(err)
	}
	b = bytes.ReplaceAll(b, []byte("00:00:01Z"), []byte("00:00:03Z"))
	if err := os.WriteFile(partial, b, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := inventorydb.Import(t.Context(), db, "SENSITIVE_PROFILE", "", partial); err != nil {
		t.Fatal(err)
	}
	data = runOutput(t, "db", "show", "--db", db, "--profile", "SENSITIVE_PROFILE", "--output", "count")
	if err := json.Unmarshal(data, &result); err != nil || result.Total != 2 || result.SourceStatus != "complete" || result.Scope.FinishedAt != "2026-01-01T00:00:02Z" || result.Scope.LatestAttemptComplete == nil || *result.Scope.LatestAttemptComplete {
		t.Fatalf("latest partial / published complete: %s, %v", data, err)
	}
}

func TestOutputErrorsAreFixed(t *testing.T) {
	path := outputInventory(t, "complete", 1)
	bad := filepath.Join(t.TempDir(), "SENSITIVE_SCHEMA.json")
	if err := os.WriteFile(bad, []byte(`{"SENSITIVE_FIELD":"SENSITIVE_VALUE"}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"list", "--output", "keys", "--limit", "0", path},
		{"list", "--output", "keys", "--limit", "-1", path},
		{"list", "--output", "keys", "--limit", "SENSITIVE_INTEGER", path},
		{"list", "--output", "keys", "--limit", "99999999999999999999999999999", path},
		{"list", "--output", "keys", "--limit", "501", path},
		{"list", "--output", "compact", "--snippet-chars", "1001", path},
		{"list", "--output", "compact", "--snippet-chars", "0", path},
		{"list", "--output", "compact", "--snippet-chars", "-1", path},
		{"list", "--output", "compact", "--snippet-chars", "SENSITIVE_INTEGER", path},
		{"list", "--output", "keys", "--snippet-chars", "80", path},
		{"list", "--output", "count", "--limit", "1", path},
		{"list", "--output", "SENSITIVE_MODE", path},
		{"list", "--output=", path},
		{"list", "--output", "keys", "--SENSITIVE_UNKNOWN", path},
		{"list", "--SENSITIVE_UNKNOWN", "--output", "keys", path},
		{"list", "--SENSITIVE_UNKNOWN", "SENSITIVE_VALUE", "--output", "keys", path},
		{"list", "--output", "keys", bad},
		{"list", "--output", "keys", bad + "SENSITIVE_MISSING"},
		{"search", "--output", "count", "--id", "SENSITIVE_ID", path},
		{"db", "show", "--db", bad, "--profile", "SENSITIVE_PROFILE", "--output", "keys"},
		{"archive", "search", "--output", "keys", "--db", bad, "--query", "SENSITIVE_QUERY"},
		{"archive", "search", "--output", "keys", "--query", "SENSITIVE_QUERY", "--timezone", "SENSITIVE_ZONE", "--db", bad},
		{"archive", "search", "--output", "keys", "--channel", "725", "--dialog", "user:301:725"},
		{"archive", "search-pdf", "--output", "count", "--limit", "50"},
		{"archive", "search-pdf", "--output", "keys", "--db", bad, "--query", "SENSITIVE_QUERY"},
	} {
		var out, diagnostics, logs bytes.Buffer
		previous := log.Writer()
		log.SetOutput(&logs)
		code, err := run(t.Context(), args, &out, &diagnostics)
		log.SetOutput(previous)
		if code != 1 || err == nil || err.Error() != "output request failed; check flags and local source" || out.Len() != 0 || diagnostics.Len() != 0 || logs.Len() != 0 {
			t.Fatalf("%q: (%d, %v), stdout %q, stderr %q, logs %q", args, code, err, &out, &diagnostics, &logs)
		}
	}
	for _, args := range [][]string{
		{"list", "--limit", "1", path}, {"list", "--snippet-chars", "1", path},
		{"messages", "recent", "--output", "keys"},
	} {
		if code, err := run(t.Context(), args, io.Discard, io.Discard); code != 1 || err == nil {
			t.Fatalf("accepted invalid options: %q", args)
		}
	}
}

func TestOutputPersistedMetadataValidation(t *testing.T) {
	path := outputInventory(t, "complete", 1)
	dbPath := filepath.Join(t.TempDir(), "inventory.sqlite")
	if _, err := inventorydb.Import(t.Context(), dbPath, "demo", "9007199254740993", path); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var saved string
	if err := db.QueryRow("SELECT summary_json FROM observations").Scan(&saved); err != nil {
		t.Fatal(err)
	}
	var summary map[string]any
	if err := json.Unmarshal([]byte(saved), &summary); err != nil {
		t.Fatal(err)
	}
	summary["main"].(map[string]any)["status"] = "SENSITIVE_STATUS"
	changed, err := json.Marshal(summary)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE observations SET summary_json = ?", string(changed)); err != nil {
		t.Fatal(err)
	}
	var out, diagnostics bytes.Buffer
	code, err := run(t.Context(), []string{"db", "show", "--db", dbPath, "--profile", "demo", "--output", "count"}, &out, &diagnostics)
	if code != 1 || err == nil || err.Error() != "output request failed; check flags and local source" || out.Len() != 0 || diagnostics.Len() != 0 {
		t.Fatalf("corrupt scope = (%d, %v), stdout %q, stderr %q", code, err, &out, &diagnostics)
	}
}

func TestOutputDetectionPreservesDefaultArguments(t *testing.T) {
	for _, args := range [][]string{
		{"search", "--title", "--output", "file"},
		{"list", "output"}, {"list", "--", "--output"},
		{"list", "file", "--output", "keys"},
	} {
		if outputRequested(args) {
			t.Fatalf("treated positional/value as option: %q", args)
		}
	}
	flags := []string{"list", "--output=keys", "file"}
	if !outputRequested(flags) || !reflect.DeepEqual(flags, []string{"list", "--output=keys", "file"}) {
		t.Fatal("did not detect output or mutated arguments")
	}
}

type outputErrorWriter struct{}

func (outputErrorWriter) Write([]byte) (int, error) {
	return 0, fmt.Errorf("SENSITIVE_WRITER_PATH")
}

func TestOutputWriterErrorIsFixed(t *testing.T) {
	path := outputInventory(t, "complete", 1)
	var diagnostics bytes.Buffer
	code, err := run(t.Context(), []string{"list", "--output", "count", path}, outputErrorWriter{}, &diagnostics)
	if code != 1 || err == nil || err.Error() != "output request failed; check flags and local source" || diagnostics.Len() != 0 {
		t.Fatalf("writer failure = (%d, %v), diagnostics %q", code, err, &diagnostics)
	}
}

func TestOutputArchiveCLIAndDefaultBytes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "SENSITIVE_DB.sqlite")
	input := filepath.Join(dir, "SENSITIVE_EXPORT.json")
	payload := []byte{0, 255, 10, 128}
	if err := os.WriteFile(filepath.Join(dir, "SENSITIVE_FILE.pdf"), payload, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(input, []byte(`{"name":"SENSITIVE_TITLE","type":"public_channel","id":725,"messages":[
		{"id":42,"type":"message","date_unixtime":"123","text":"SENSITIVE_TEXT 中文","file":"SENSITIVE_FILE.pdf"},
		{"id":43,"type":"message","date_unixtime":"124","text":"SENSITIVE_TEXT 中文","file":"SENSITIVE_FILE.pdf"}
	]}`), 0600); err != nil {
		t.Fatal(err)
	}
	runOutput(t, "archive", "import", "--db", path, "--source", "desktop", input)
	// Install synthetic cached text directly. No extractor, Telegram or AI.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE pdf_text_cache (sha256 TEXT PRIMARY KEY, status TEXT NOT NULL, text TEXT NOT NULL);
		INSERT INTO pdf_text_cache SELECT sha256, 'indexed', 'SENSITIVE_PDF_TEXT 中文' FROM blobs`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"search", "search-pdf"} {
		args := []string{"archive", command, "--db", path, "--query", "中文"}
		var expected bytes.Buffer
		if command == "search" {
			baseline, err := archivedb.Search(t.Context(), path, archivedb.SearchOptions{Query: "中文", Limit: 50})
			if err != nil {
				t.Fatal(err)
			}
			if err := inventory.WriteJSON(&expected, baseline); err != nil {
				t.Fatal(err)
			}
		} else {
			baseline, err := archivedb.SearchPDFs(t.Context(), path, archivedb.PDFSearchOptions{Query: "中文", Limit: 50})
			if err != nil {
				t.Fatal(err)
			}
			if err := inventory.WriteJSON(&expected, baseline); err != nil {
				t.Fatal(err)
			}
		}
		if data := runOutput(t, args...); !bytes.Equal(data, expected.Bytes()) {
			t.Fatalf("default %s changed", command)
		}
		for _, mode := range []string{"count", "keys", "compact"} {
			opts := append(append([]string{}, args...), "--output", mode)
			if mode != "count" {
				opts = append(opts, "--limit", "1")
			}
			if mode == "compact" {
				opts = append(opts, "--snippet-chars", "1")
			}
			data := runOutput(t, opts...)
			var result archivedb.SearchOutput
			if err := json.Unmarshal(data, &result); err != nil || result.Total != 2 || result.Items == nil {
				t.Fatalf("%s %s: %s, %v", command, mode, data, err)
			}
			if mode != "compact" && bytes.Contains(data, []byte("SENSITIVE")) {
				t.Fatal(string(data))
			}
			if mode != "count" && (result.Returned != 1 || !result.HasMore) {
				t.Fatal(string(data))
			}
		}
	}
	if data := runOutput(t, "archive", "extract", "--db", path, "--channel", "725", "--message", "42"); !bytes.Equal(data, payload) {
		t.Fatalf("binary extract changed: %x", data)
	}
}
