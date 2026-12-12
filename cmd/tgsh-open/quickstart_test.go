package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

func TestQuickstartOfflineAttachment(t *testing.T) {
	sample := filepath.Join("..", "..", "docs", "examples", "archive-export")
	path := filepath.Join(t.TempDir(), "history.sqlite")
	archive := func(command string, args ...string) []byte {
		t.Helper()
		var out, diagnostics bytes.Buffer
		code, err := run(t.Context(), append([]string{"archive", command, "--db", path}, args...), &out, &diagnostics)
		if code != 0 || err != nil || diagnostics.Len() != 0 {
			t.Fatalf("archive %s = (%d, %v), diagnostics %q", command, code, err, &diagnostics)
		}
		return out.Bytes()
	}

	archive("import", "--source", "desktop", filepath.Join(sample, "result.json"))
	var hits archivedb.SearchResult
	if err := json.Unmarshal(archive("search", "--query", "Offline example"), &hits); err != nil {
		t.Fatal(err)
	}
	if len(hits.Matches) != 1 || hits.Matches[0].ChannelID != 725 || hits.Matches[0].MessageID != 2 ||
		!hits.Matches[0].Extractable {
		t.Fatalf("unexpected quickstart search results: %+v", hits)
	}
	want, err := os.ReadFile(filepath.Join(sample, "sample.txt"))
	if err != nil {
		t.Fatal(err)
	}
	got := archive("extract", "--channel", "725", "--message", "2")
	if !bytes.Equal(got, want) {
		t.Fatalf("extracted %q, want %q", got, want)
	}
}
