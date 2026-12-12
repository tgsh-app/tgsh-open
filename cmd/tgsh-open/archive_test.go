package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

func TestArchiveLiveHelp(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--help"}, "return 2 for an otherwise successful incomplete run"},
		{[]string{"archive", "help"}, "return 2 for an otherwise successful incomplete run"},
		{[]string{"archive", "fetch", "--help"}, "archive fetch --db FILE"},
		{[]string{"archive", "backfill", "--help"}, "archive backfill --db FILE"},
		{[]string{"archive", "update", "--help"}, "archive update --db FILE"},
		{[]string{"archive", "update", "--help"}, "--peer-type channel|chat --peer-id ID"},
		{[]string{"archive", "update-folder", "--help"}, "archive update-folder --db FILE"},
		{[]string{"archive", "update-folder", "--help"}, "Private user dialogs are unsupported"},
	} {
		var out, diagnostics bytes.Buffer
		code, err := run(t.Context(), tc.args, &out, &diagnostics)
		if code != 0 || err != nil || diagnostics.Len() != 0 || !strings.Contains(out.String(), tc.want) {
			t.Fatalf("help %v: code %d, error %v, output %q, diagnostics %q", tc.args, code, err, out.String(), diagnostics.String())
		}
	}
}

func TestArchiveBackfillTargetFlags(t *testing.T) {
	for _, tc := range []struct {
		args          []string
		errorContains string
	}{
		{[]string{"--channel", "@sample", "--message", "42"}, "requires --db, --account, --expect-owner"},
		{[]string{"--expect-owner", "101", "--channel-id", "725", "--channel", "@sample", "--message", "2147483648"},
			"positive 32-bit Telegram message ID"},
		{[]string{"--expect-owner", "101", "--channel-id", "725", "--channel", "@sample", "--message", "42", "--from", "2026-01-01"},
			"flag provided but not defined"},
	} {
		var out, diagnostics bytes.Buffer
		args := append([]string{"archive", "backfill", "--db", "archive.sqlite", "--account", "example"}, tc.args...)
		code, err := run(t.Context(), args, &out, &diagnostics)
		if code != 1 || err == nil || !strings.Contains(err.Error(), tc.errorContains) || out.Len() != 0 {
			t.Fatalf("archive backfill %v: code %d, error %v, output %q", tc.args, code, err, out.String())
		}
	}
}

func TestArchiveFetchTypedFlags(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--peer-type", "secret", "--peer-id", "725"}, "--peer-type must be channel, chat or user"},
		{[]string{"--peer-type", "user", "--peer-id", "725"}, "requires --db, --account and --expect-owner"},
		{[]string{"--peer-type", "chat", "--peer-id", "-725"}, "positive decimal inventory ID"},
		{[]string{"--peer-type", "chat"}, "positive decimal --peer-id"},
		{[]string{"--peer-type", "chat", "--peer-id", "725"}, "requires --db, --account and --expect-owner"},
		{[]string{"--channel", "", "--peer-type", "channel", "--peer-id", "725"}, "--channel cannot be combined"},
	} {
		var out, diagnostics bytes.Buffer
		args := append([]string{"archive", "fetch", "--db", "archive.sqlite", "--account", "sample"}, tc.args...)
		code, err := run(t.Context(), args, &out, &diagnostics)
		if code != 1 || err == nil || !strings.Contains(err.Error(), tc.want) || out.Len() != 0 {
			t.Fatalf("archive fetch %v: code %d, error %v, output %q", tc.args, code, err, out.String())
		}
	}
}

func TestArchiveUpdateTypedFlags(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--peer-type", "user", "--peer-id", "725"}, "--peer-type must be channel or chat"},
		{[]string{"--peer-type", "chat", "--peer-id", "-725"}, "positive decimal inventory ID"},
		{[]string{"--peer-type", "chat"}, "positive decimal --peer-id"},
		{[]string{"--peer-id", "725"}, "--peer-type channel|chat"},
		{[]string{"--peer-type", "channel", "--peer-id", "725"}, "requires --db, --account and --expect-owner"},
		{[]string{"--channel", "", "--peer-type", "channel", "--peer-id", "725"}, "--channel cannot be combined"},
		{[]string{"--channel", "@sample", "--peer-id", "725"}, "--channel cannot be combined"},
	} {
		var out, diagnostics bytes.Buffer
		args := append([]string{"archive", "update", "--db", "archive.sqlite", "--account", "sample"}, tc.args...)
		code, err := run(t.Context(), args, &out, &diagnostics)
		if code != 1 || err == nil || !strings.Contains(err.Error(), tc.want) || out.Len() != 0 {
			t.Fatalf("archive update %v: code %d, error %v, output %q", tc.args, code, err, out.String())
		}
	}
}

func TestArchiveCommandsReadPrivateDialogOffline(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.sqlite")
	window := archivedb.Window{From: "2026-01-01", To: "2026-01-01", Timezone: "UTC"}
	attempt, err := archivedb.BeginFetch(t.Context(), path, archivedb.CoverageOptions{DialogID: "user:101:725", Window: window,
		CoverageScope: archivedb.CoverageScope{Account: "sample", OwnerID: 101}})
	if err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(dir, "staged.json")
	if err := os.WriteFile(staged, []byte(`{"channel":"user:725","dialog_id":"user:101:725","from":"2026-01-01","to":"2026-01-01","timezone":"UTC",
		"messages":[{"id":42,"date":1767225600,"text":"fixture","direction":"incoming","media":"document","file":"payload.bin","size":3}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "payload.bin"), []byte{1, 2, 3}, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := attempt.Publish(t.Context(), staged); err != nil {
		t.Fatal(err)
	}
	dates := []string{"--from", window.From, "--to", window.To, "--timezone", window.Timezone}
	for _, tc := range []struct {
		cmd  string
		args []string
		want string
	}{
		{"show", nil, `"participant_id": 725`},
		{"context", []string{"--message", "42"}, `"sender_id": 725`},
		{"search", []string{"--query", "fixture"}, `"source": "gotd"`},
		{"coverage", dates, `"dialog_id": "user:101:725"`},
		{"extract", []string{"--message", "42"}, "\x01\x02\x03"},
	} {
		var out, diagnostics bytes.Buffer
		args := append([]string{"archive", tc.cmd, "--db", path, "--dialog", "user:101:725"}, tc.args...)
		code, err := run(t.Context(), args, &out, &diagnostics)
		if code != 0 || err != nil || !strings.Contains(out.String(), tc.want) || diagnostics.Len() != 0 {
			t.Fatalf("archive %s: code %d, error %v, output %q", tc.cmd, code, err, out.String())
		}
	}
	for _, args := range [][]string{
		{"show", "--dialog", "user:101:0725"},
		{"show", "--dialog", "user:102:725"},
		{"show", "--dialog", "user:101:725", "--channel", "725"},
		{"context", "--dialog", "user:101:725", "--observation", "fixture"},
		{"extract", "--dialog", "user:102:725", "--message", "42"},
	} {
		var out, diagnostics bytes.Buffer
		code, err := run(t.Context(), append([]string{"archive", args[0], "--db", path}, args[1:]...), &out, &diagnostics)
		if code != 1 || err == nil || out.Len() != 0 {
			t.Fatalf("archive %v: code %d, error %v, output %q", args, code, err, out.String())
		}
	}
}

func TestArchiveCommandsReadBasicChatOffline(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.sqlite")
	window := archivedb.Window{From: "2026-01-01", To: "2026-01-01", Timezone: "UTC"}
	attempt, err := archivedb.BeginFetch(t.Context(), path, archivedb.CoverageOptions{ChannelID: -725, Window: window,
		CoverageScope: archivedb.CoverageScope{Account: "sample", OwnerID: 101}})
	if err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(dir, "staged.json")
	if err := os.WriteFile(staged, []byte(`{"channel":"chat:725","channel_id":-725,"from":"2026-01-01","to":"2026-01-01","timezone":"UTC",
		"messages":[{"id":42,"date":1767225600,"text":"fixture","media":"document","file":"payload.bin","size":3}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "payload.bin"), []byte{1, 2, 3}, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := attempt.Publish(t.Context(), staged); err != nil {
		t.Fatal(err)
	}
	dates := []string{"--from", window.From, "--to", window.To, "--timezone", window.Timezone}
	for _, tc := range []struct {
		cmd  string
		args []string
		want string
	}{
		{"show", nil, `"name": "chat:725"`},
		{"context", []string{"--message", "42"}, `"text": "fixture"`},
		{"search", []string{"--query", "fixture"}, `"channel_id": -725`},
		{"coverage", dates, `"owner_id": 101`},
		{"export", dates, `"key": "channel:-725:42:gotd:`},
		{"extract", []string{"--message", "42"}, "\x01\x02\x03"},
	} {
		var out, diagnostics bytes.Buffer
		args := append([]string{"archive", tc.cmd, "--db", path, "--channel", "-725"}, tc.args...)
		code, err := run(t.Context(), args, &out, &diagnostics)
		if code != 0 || err != nil || !strings.Contains(out.String(), tc.want) || diagnostics.Len() != 0 {
			t.Fatalf("archive %s: code %d, error %v, output %q", tc.cmd, code, err, out.String())
		}
	}
}

func TestArchiveCommandsOffline(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.sqlite")
	exportDir := filepath.Join(dir, "export")
	if err := os.Mkdir(exportDir, 0700); err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(exportDir, "result.json")
	if err := os.WriteFile(input, []byte(`{"name":"Sample","type":"public_channel","id":725,"messages":[
		{"id":2,"type":"message","date_unixtime":"123","text":"Example","file":"payload.bin","file_name":"../../ignored","file_size":4}
	]}`), 0600); err != nil {
		t.Fatal(err)
	}
	payload := []byte{0, 1, 2, 255}
	if err := os.WriteFile(filepath.Join(exportDir, "payload.bin"), payload, 0600); err != nil {
		t.Fatal(err)
	}
	runArchive := func(args ...string) []byte {
		t.Helper()
		var out, diagnostics bytes.Buffer
		code, err := run(t.Context(), append([]string{"archive"}, args...), &out, &diagnostics)
		if code != 0 || err != nil || diagnostics.Len() != 0 {
			t.Fatalf("archive %q = (%d, %v), diagnostics %q", args, code, err, diagnostics.String())
		}
		return out.Bytes()
	}
	var result archivedb.ImportResult
	if err := json.Unmarshal(runArchive("import", "--db", path, "--source", "desktop", input), &result); err != nil ||
		result.ChannelID != 725 || result.Messages != 1 || result.StoredFiles != 1 {
		t.Fatalf("archive import result = %+v, %v", result, err)
	}
	runArchive("import", "--db", path, "--source", "desktop", "--account", "sample",
		"--from", "1970-01-01", "--to", "1970-01-01", "--timezone", "UTC", "--confirm-complete", input)
	if err := os.RemoveAll(exportDir); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	coverageArgs := []string{"coverage", "--db", path, "--channel", "725", "--account", "sample",
		"--from", "1970-01-01", "--to", "1970-01-02", "--timezone", "UTC"}
	var coverage archivedb.CoverageReport
	coverageJSON := runArchive(coverageArgs...)
	if err := json.Unmarshal(coverageJSON, &coverage); err != nil || len(coverage.Days) != 2 ||
		coverage.Days[0].Status != "confirmed" || coverage.Days[1].Status != "need_check" ||
		len(coverage.Unattributed) != 1 || bytes.Contains(coverageJSON, []byte("payload.bin")) ||
		bytes.Contains(coverageJSON, []byte("Example")) {
		t.Fatalf("archive coverage = %s, %v", coverageJSON, err)
	}
	coverageJSON = runArchive(append(coverageArgs, "--owner", "101")...)
	if err := json.Unmarshal(coverageJSON, &coverage); err != nil || len(coverage.Days) != 2 ||
		coverage.Days[0].Status != "need_check" || len(coverage.Unattributed) != 1 {
		t.Fatalf("archive coverage for verified owner = %s, %v", coverageJSON, err)
	}
	var view archivedb.View
	out := runArchive("show", "--db", path, "--channel", "725")
	if err := json.Unmarshal(out, &view); err != nil || view.ChannelID != 725 || len(view.Messages) != 1 {
		t.Fatalf("archive show result = %s, %v", out, err)
	}
	if view.Messages[0].Text != "Example" || view.Messages[0].Attachment.Status != "stored" ||
		bytes.Contains(out, []byte("AAEC/w==")) {
		t.Fatalf("unexpected archive show output: %s", out)
	}
	for _, query := range []string{"EXAMPLE", "PAYLOAD.BIN", "IGNORED"} {
		out := runArchive("search", "--db", path, "--query", query, "--kind", "document", "--limit", "1")
		var search archivedb.SearchResult
		if err := json.Unmarshal(out, &search); err != nil || len(search.Matches) != 1 {
			t.Fatalf("archive search result = %s, %v", out, err)
		}
		hit := search.Matches[0]
		if hit.ChannelID != 725 || hit.MessageID != 2 || !hit.Extractable || hit.PostURL != "" ||
			!reflect.DeepEqual(hit.Attachment, view.Messages[0].Attachment) {
			t.Fatalf("unexpected archive search result: %s", out)
		}
		channelID, messageID := strconv.FormatInt(hit.ChannelID, 10), strconv.FormatInt(hit.MessageID, 10)
		out = runArchive("context", "--db", path, "--channel", channelID, "--message", messageID,
			"--before", "1", "--after", "1")
		var thread archivedb.ContextResult
		if err := json.Unmarshal(out, &thread); err != nil || thread.ChannelID != hit.ChannelID ||
			!reflect.DeepEqual(thread.Target, view.Messages[0]) || thread.Before == nil || len(thread.Before) != 0 ||
			thread.After == nil || len(thread.After) != 0 {
			t.Fatalf("archive context result = %s, %v", out, err)
		}
		if out := runArchive("extract", "--db", path, "--channel", channelID, "--message", messageID); !bytes.Equal(out, payload) {
			t.Fatalf("archive extract result = %v", out)
		}
	}
	var empty archivedb.SearchResult
	out = runArchive("search", "--db", path, "--query", "unknown", "--channel", "725")
	if err := json.Unmarshal(out, &empty); err != nil || empty.Matches == nil || len(empty.Matches) != 0 {
		t.Fatalf("archive search result for no hits = %s, %v", out, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("offline commands changed archive bytes: %v", err)
	}
	var stdout, diagnostics bytes.Buffer
	if code, err := run(t.Context(), []string{"archive", "extract", "--db", path, "--channel", "725", "--message", "99"},
		&stdout, &diagnostics); code != 1 || err == nil || stdout.Len() != 0 {
		t.Fatalf("extract absent attachment = (%d, %v), output %q", code, err, stdout.String())
	}
}
