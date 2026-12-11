package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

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
	if err := os.RemoveAll(exportDir); err != nil {
		t.Fatal(err)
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
	if out := runArchive("extract", "--db", path, "--channel", "725", "--message", "2"); !bytes.Equal(out, payload) {
		t.Fatalf("archive extract result = %v", out)
	}
	var stdout, diagnostics bytes.Buffer
	if code, err := run(t.Context(), []string{"archive", "extract", "--db", path, "--channel", "725", "--message", "99"},
		&stdout, &diagnostics); code != 1 || err == nil || stdout.Len() != 0 {
		t.Fatalf("extract absent attachment = (%d, %v), output %q", code, err, stdout.String())
	}
}
