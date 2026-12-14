package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

func TestArchiveCoverageSummaryOffline(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.sqlite")
	input := filepath.Join(dir, "export.json")
	if err := os.WriteFile(input, []byte(`{"channel":"NAME_SENTINEL","channel_id":9007199254740993,"messages":[
		{"id":42,"date":1767225600,"text":"BODY_SENTINEL"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := archivedb.Import(t.Context(), path, "gotd", input); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, owner := range [][]string{nil, {"--account", "ACCOUNT_SENTINEL", "--owner", "9007199254740995"}} {
		var out, diagnostics bytes.Buffer
		args := []string{"archive", "coverage", "--summary", "--db", path, "--peer-type", "channel", "--peer-id", "9007199254740993",
			"--from", "2026-01-01", "--to", "2026-01-01", "--timezone", "UTC"}
		code, err := run(t.Context(), append(args, owner...), &out, &diagnostics)
		var r archivedb.ArchiveSummary
		if code != 0 || err != nil || diagnostics.Len() != 0 || json.Unmarshal(out.Bytes(), &r) != nil ||
			r.Peer.ID != "9007199254740993" || r.Local.Counts.Messages != 1 || r.Local.Counts.Observations != 1 ||
			strings.Contains(out.String(), "SENTINEL") || r.Coverage.Days[0].Status != "need_check" {
			t.Fatalf("summary CLI: code %d, err %v, output %s", code, err, &out)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("summary CLI changed database: %v", err)
	}
}

func TestArchiveCoverageSummaryFlags(t *testing.T) {
	for _, fixture := range []struct {
		args []string
		want string
	}{
		{[]string{"--peer-type", "channel", "--peer-id", "725"}, "require --summary"},
		{[]string{"--summary", "--channel", "725"}, "requires --peer-type channel --peer-id ID"},
		{[]string{"--summary", "--peer-type", "channel", "--peer-id", "725", "--channel", ""}, "--channel and --dialog are not accepted"},
		{[]string{"--summary", "--peer-type", "channel", "--peer-id", "725", "--dialog", "user:101:725"}, "--channel and --dialog are not accepted"},
		{[]string{"--summary", "--peer-type", "chat", "--peer-id", "725"}, "requires --peer-type channel --peer-id ID"},
		{[]string{"--summary", "--peer-type", "user", "--peer-id", "725"}, "requires --peer-type channel --peer-id ID"},
		{[]string{"--summary", "--peer-id", "725"}, "requires --peer-type channel --peer-id ID"},
		{[]string{"--summary", "--peer-type", "channel"}, "--peer-id must be a positive decimal ID"},
		{[]string{"--summary", "--peer-type", "channel", "--peer-id", "0725"}, "--peer-id must be a positive decimal ID"},
		{[]string{"--summary", "--peer-type", "channel", "--peer-id", "7.25e2"}, "--peer-id must be a positive decimal ID"},
		{[]string{"--summary", "--peer-type", "channel", "--peer-id", "-725"}, "--peer-id must be a positive decimal ID"},
		{[]string{"--summary", "--peer-type", "channel", "--peer-id", "9223372036854775808"}, "--peer-id must be a positive decimal ID"},
		{[]string{"--summary", "--peer-type", "channel", "--peer-id", "725", "--account", "sample"}, "requires --account and positive --owner together"},
		{[]string{"--summary", "--peer-type", "channel", "--peer-id", "725", "--owner", "101"}, "requires --account and positive --owner together"},
		{[]string{"--summary", "--peer-type", "channel", "--peer-id", "725", "--owner", "0", "--account", "sample"}, "--owner must be a positive decimal ID"},
		{[]string{"--summary", "--peer-type", "channel", "--peer-id", "725", "--from", "2026-01-02"}, "--to must be on or after --from"},
		{[]string{"--summary", "--peer-type", "channel", "--peer-id", "725", "--timezone", "Local"}, "--timezone must name an IANA time zone"},
	} {
		var out, diagnostics bytes.Buffer
		base := []string{"archive", "coverage", "--db", "unused.sqlite", "--from", "2026-01-01", "--to", "2026-01-01", "--timezone", "UTC"}
		code, err := run(t.Context(), append(base, fixture.args...), &out, &diagnostics)
		if code != 1 || err == nil || !strings.Contains(err.Error(), fixture.want) || out.Len() != 0 {
			t.Fatalf("flags %v: code %d, err %v, output %s", fixture.args, code, err, &out)
		}
	}
	var out, diagnostics bytes.Buffer
	code, err := run(t.Context(), []string{"archive", "coverage", "--help"}, &out, &diagnostics)
	if code != 0 || err != nil || !strings.Contains(out.String(), "--summary") || !strings.Contains(out.String(), "--peer-type channel --peer-id ID") {
		t.Fatalf("summary help: code %d, err %v, output %s", code, err, &out)
	}
}
