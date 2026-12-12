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

func TestArchivePDFCommands(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.sqlite")
	input := filepath.Join(dir, "export.json")
	if err := os.WriteFile(input, []byte(`{"name":"Sample","type":"public_channel","id":725,"messages":[
		{"id":42,"type":"message","date_unixtime":"123","text":"Attachment","file":"report.pdf","file_size":7}
	]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "report.pdf"), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	archive := func(args ...string) []byte {
		t.Helper()
		var out, diagnostics bytes.Buffer
		code, err := run(t.Context(), append([]string{"archive"}, args...), &out, &diagnostics)
		if code != 0 || err != nil || diagnostics.Len() != 0 {
			t.Fatalf("archive %q = (%d, %v), diagnostics %q", args, code, err, diagnostics.String())
		}
		return out.Bytes()
	}
	help := string(archive("search-pdf", "--help"))
	if !strings.Contains(help, "archive index-pdf --db FILE") ||
		!strings.Contains(help, "archive search-pdf --db FILE --query TEXT [--channel ID | --dialog user:OWNER:PEER]") {
		t.Fatalf("PDF help = %q", help)
	}
	archive("import", "--db", path, "--source", "desktop", input)
	var index archivedb.PDFIndexResult
	output := archive("index-pdf", "--db", path)
	if err := json.Unmarshal(output, &index); err != nil || len(index.Files) != 1 || index.Files[0].Status != "invalid_pdf" {
		t.Fatalf("index-pdf = %s, %v", output, err)
	}
	var hits archivedb.PDFSearchResult
	output = archive("search-pdf", "--db", path, "--query", "attachment", "--channel", "725", "--limit", "1")
	if err := json.Unmarshal(output, &hits); err != nil || hits.Matches == nil || len(hits.Matches) != 0 {
		t.Fatalf("search-pdf = %s, %v", output, err)
	}
	var out, diagnostics bytes.Buffer
	code, err := run(t.Context(), []string{"archive", "search-pdf", "--db", path, "--query", "attachment",
		"--channel", "725", "--dialog", "user:301:725"}, &out, &diagnostics)
	if code != 1 || err == nil || !strings.Contains(err.Error(), "one archive ID") || out.Len() != 0 {
		t.Fatalf("mixed PDF search filters = (%d, %v), output %q", code, err, out.String())
	}
}
