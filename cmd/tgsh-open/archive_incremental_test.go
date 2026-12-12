package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

func TestArchiveExportIncrementalCLI(t *testing.T) {
	path := filepath.Join(t.TempDir(), "archive.sqlite")
	command := func(success bool, args ...string) []byte {
		t.Helper()
		var out, diagnostics bytes.Buffer
		code, err := run(t.Context(), append([]string{"archive"}, args...), &out, &diagnostics)
		if success && (code != 0 || err != nil) || !success && (code != 1 || err == nil || out.Len() != 0) {
			t.Fatalf("archive %q = %d, %v, stdout %q, stderr %q", args, code, err, &out, &diagnostics)
		}
		return out.Bytes()
	}
	sample := filepath.Join("..", "..", "docs", "examples", "archive-export", "result.json")
	command(true, "import", "--db", path, "--source", "desktop", sample)
	help := command(true, "export-incremental", "--help")
	if !bytes.Contains(help, []byte("--cursor TOKEN")) || !bytes.Contains(help, []byte("--bootstrap")) {
		t.Fatalf("incremental help = %s", help)
	}
	base := []string{"export-incremental", "--db", path, "--channel", "725"}
	command(false, base...)
	command(false, append(base, "--owner", "101", "--unattributed")...)
	command(false, append(base, "--unattributed", "--cursor", "")...)
	command(false, append(base, "--unattributed", "--limit", "0")...)
	command(false, append(base, "--unattributed", "--cursor", "invalid")...)
	args := append(base, "--unattributed", "--limit", "1")
	var page archivedb.IncrementalExport
	if out := command(true, args...); json.Unmarshal(out, &page) != nil ||
		len(page.Observations) != 1 || page.Observations[0].MessageID != "2" || page.HasMore || page.NextCursor == "" {
		t.Fatalf("first CLI page = %s", out)
	}
	var empty archivedb.IncrementalExport
	if out := command(true, append(args, "--cursor", page.NextCursor)...); json.Unmarshal(out, &empty) != nil ||
		empty.Observations == nil || len(empty.Observations) != 0 || empty.NextCursor != page.NextCursor || empty.HasMore {
		t.Fatalf("empty CLI page = %s", out)
	}
}
