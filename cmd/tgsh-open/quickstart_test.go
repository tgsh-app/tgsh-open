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
	if err := json.Unmarshal(archive("search", "--channel", "725", "--query", "sample.txt", "--kind", "document", "--limit", "1"), &hits); err != nil {
		t.Fatal(err)
	}
	if len(hits.Matches) != 1 || hits.Matches[0].ChannelID != 725 || hits.Matches[0].MessageID != 2 ||
		!hits.Matches[0].Extractable || hits.Matches[0].FilenameMatch == nil || hits.Matches[0].FilenameMatch.Name != "sample.txt" {
		t.Fatalf("unexpected quickstart search results: %+v", hits)
	}
	// Context is a separate request, with no neighbors requested in this fixture.
	var context archivedb.ContextResult
	if err := json.Unmarshal(archive("context", "--channel", "725", "--message", "2", "--before", "0", "--after", "0"), &context); err != nil {
		t.Fatal(err)
	}
	if context.ChannelID != 725 || context.Target.ID != 2 || context.Target.Text != "Offline example" ||
		len(context.Before) != 0 || len(context.After) != 0 || len(context.Target.Observations) != 1 {
		t.Fatalf("unexpected quickstart context: %+v", context)
	}
	want, err := os.ReadFile(filepath.Join(sample, "sample.txt"))
	if err != nil {
		t.Fatal(err)
	}
	got := archive("extract", "--channel", "725", "--message", "2")
	if !bytes.Equal(got, want) {
		t.Fatalf("extracted %q, want %q", got, want)
	}
	var exported archivedb.ArchiveExport
	if err := json.Unmarshal(archive("export", "--channel", "725", "--from", "1970-01-01", "--to", "1970-01-01", "--timezone", "UTC"), &exported); err != nil {
		t.Fatal(err)
	}
	if len(exported.Observations) != 1 || exported.Observations[0].MessageID != "2" || exported.Observations[0].Key == "" {
		t.Fatalf("unexpected exact observation export: %+v", exported)
	}
	key := exported.Observations[0].Key
	if got := archive("extract", "--observation", key); !bytes.Equal(got, want) {
		t.Fatalf("exact observation extracted %q, want %q", got, want)
	}
}

func TestOfflineMissingFileHasNoDataOutput(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.json")
	for _, args := range [][]string{
		{"search", "--title", "example", missing},
		{"archive", "import", "--db", filepath.Join(t.TempDir(), "history.sqlite"), "--source", "desktop", missing},
		{"archive", "extract", "--db", filepath.Join(t.TempDir(), "missing.sqlite"), "--channel", "725", "--message", "2"},
	} {
		var out, diagnostics bytes.Buffer
		code, err := run(t.Context(), args, &out, &diagnostics)
		// main prints the returned error to stderr. Data stdout must stay empty.
		if code != 1 || err == nil || out.Len() != 0 || diagnostics.Len() != 0 {
			t.Fatalf("missing file %v = (%d, %v), stdout %q, diagnostics %q", args, code, err, &out, &diagnostics)
		}
	}
}
