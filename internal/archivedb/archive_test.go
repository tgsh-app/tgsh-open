package archivedb

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeFixture(t *testing.T, name, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestImportOrdersAndReplay(t *testing.T) {
	dir := t.TempDir()
	gotdExport := writeFixture(t, filepath.Join(dir, "gotd", "export.json"), `{
		"channel":"synthetic_news", "channel_id":741, "from":"2026-01-01", "to":"2026-01-02", "timezone":"UTC",
		"messages":[
			{"id":11,"date":1767225604,"text":"","media":"document","file":"absent.bin"},
			{"id":9,"date":1767225603,"text":"Preview","media":"webpage"},
			{"id":4,"date":1767225601,"text":"Hello мир!","media":"photo","file":"image.jpg","size":5},
			{"id":5,"date":1767225602,"text":"Report","media":"document","file":"report.pdf","size":9,"original_name":"../../report.pdf"}
		]
	}`)
	desktopExport := writeFixture(t, filepath.Join(dir, "desktop", "result.json"), `{
		"name":"Fictional Channel", "type":"public_channel", "id":741, "messages":[
			{"id":3,"type":"service","action":"create_channel","text":null},
			{"id":4,"type":"message","date":"2026-01-01T10:00:01","date_unixtime":"1767225601",
			 "text":["Hello ",{"type":"bold","text":"мир"},"!"],"text_entities":[],
			 "photo":"(File not included. Change data exporting settings to download.)",
			 "photo_file_size":5,"width":640,"height":480},
			{"id":5,"type":"message","date_unixtime":"1767225603","text":"Edited report",
			 "file":"files/report.pdf","file_size":9,"file_name":"report.pdf","mime_type":"application/pdf","thumbnail":"../../ignored.jpg"},
			{"id":7,"type":"message","date_unixtime":"1767225602","text":[],"photo":"photos/not-here.jpg","photo_file_size":14},
			{"id":11,"type":"message","date_unixtime":"1767225604","text":"","file":"files/empty.bin","file_size":0}
		]
	}`)
	writeFixture(t, filepath.Join(dir, "gotd", "image.jpg"), "PHOTO")
	writeFixture(t, filepath.Join(dir, "gotd", "report.pdf"), "%PDF fake")
	writeFixture(t, filepath.Join(dir, "desktop", "files", "report.pdf"), "%PDF fake")
	writeFixture(t, filepath.Join(dir, "desktop", "files", "empty.bin"), "")
	gotdResult := ImportResult{ChannelID: 741, Source: gotd, Messages: 4, StoredFiles: 2, MissingFiles: 1}
	desktopResult := ImportResult{ChannelID: 741, Source: desktop, Messages: 4, SkippedService: 1, StoredFiles: 2, OmittedFiles: 1, MissingFiles: 1}
	inputs := map[string]string{gotd: gotdExport, desktop: desktopExport}
	results := map[string]ImportResult{gotd: gotdResult, desktop: desktopResult}

	var firstView View
	for i, order := range [][]string{{gotd, desktop}, {desktop, gotd}} {
		t.Run(order[0]+"-first", func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "archive #1.sqlite")
			for range 2 {
				for _, source := range order {
					result, err := Import(t.Context(), path, source, inputs[source])
					if err != nil || result != results[source] {
						t.Fatalf("import %s = %+v, %v", source, result, err)
					}
				}
			}
			view, err := Show(t.Context(), path, 741)
			if err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				firstView = view
			} else if !reflect.DeepEqual(view, firstView) {
				t.Fatal("show differs across import orders")
			}
			if len(view.ChannelSources) != 2 || view.ChannelSources[0].Timezone != "UTC" ||
				view.ChannelSources[1].Name != "Fictional Channel" || len(view.Messages) != 5 {
				t.Fatalf("unexpected archive view: %+v", view)
			}
			expected := []struct {
				id, date     int64
				text         string
				observations int
			}{
				{4, 1767225601, "Hello мир!", 2},
				{5, 1767225602, "Report", 2},
				{7, 1767225602, "", 1},
				{9, 1767225603, "Preview", 1},
				{11, 1767225604, "", 2},
			}
			for j, want := range expected {
				msg := view.Messages[j]
				if msg.ID != want.id || msg.Date != want.date || msg.Text != want.text ||
					len(msg.Observations) != want.observations {
					t.Fatalf("message %d = %+v", j, msg)
				}
			}
			photo, report, unavailable, preview, empty := view.Messages[0], view.Messages[1], view.Messages[2], view.Messages[3], view.Messages[4]
			gotdPhoto, desktopPhoto := photo.Observations[0], photo.Observations[1]
			if gotdPhoto.Source != gotd || desktopPhoto.Source != desktop || desktopPhoto.Text != "Hello мир!" ||
				photo.Attachment.Status != stored || *photo.Attachment.Size != 5 ||
				desktopPhoto.Attachment.Status != omitted || *desktopPhoto.Attachment.Size != 5 || *desktopPhoto.Attachment.Width != 640 {
				t.Fatalf("photo observations = %+v %+v", gotdPhoto, desktopPhoto)
			}
			if report.Observations[1].Text != "Edited report" || report.Observations[1].Date != 1767225603 ||
				report.Observations[1].Attachment.MIMEType != "application/pdf" ||
				report.Attachment.SHA256 != report.Observations[1].Attachment.SHA256 || *report.Attachment.Size != 9 {
				t.Fatalf("report = %+v", report)
			}
			if unavailable.Attachment.Status != missing || unavailable.Attachment.SHA256 != "" ||
				*unavailable.Attachment.Size != 14 || preview.Media != "webpage" || preview.Attachment != nil ||
				empty.Attachment.Status != stored || *empty.Attachment.Size != 0 || empty.Observations[0].Attachment.Status != missing {
				t.Fatalf("unexpected attachment availability: %+v %+v %+v", unavailable, preview, empty)
			}
			for _, entry := range []struct {
				message Message
				content string
			}{{photo, "PHOTO"}, {report, "%PDF fake"}, {empty, ""}} {
				var output bytes.Buffer
				err := Extract(t.Context(), path, 741, entry.message.ID, &output)
				if err != nil || output.String() != entry.content ||
					entry.message.Attachment.SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(entry.content))) {
					t.Fatalf("extract %d = %q, %v", entry.message.ID, output.String(), err)
				}
			}
			db, err := openDB(path, "ro", false)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var count int
			if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM blobs").Scan(&count); err != nil || count != 3 {
				t.Fatalf("distinct blobs = %d, %v", count, err)
			}
		})
	}
}

func TestImportRollback(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.sqlite")
	old := writeFixture(t, filepath.Join(dir, "initial.json"), `{"channel":"example","channel_id":741,
		"messages":[{"id":1,"date":123,"text":"First"}]}`)
	if _, err := Import(t.Context(), path, gotd, old); err != nil {
		t.Fatal(err)
	}
	before, err := Show(t.Context(), path, 741)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(dir, "ok.bin"), "test")
	writeFixture(t, filepath.Join(dir, "subdir", "child.bin"), "test")
	large := writeFixture(t, filepath.Join(dir, "large.bin"), "")
	if err := os.Truncate(large, MaxAttachmentBytes+1); err != nil {
		t.Fatal(err)
	}
	outside := writeFixture(t, filepath.Join(t.TempDir(), "outside.bin"), "test")
	readError := "invalid relative attachment path"
	type pathCase struct {
		name, file, want string
		size             int
	}
	cases := []pathCase{
		{"absolute", filepath.ToSlash(outside), readError, 4},
		{"traversal", "../outside.bin", readError, 4},
		{"inner traversal", "subdir/../ok.bin", readError, 4},
		{"drive", "C:/outside.bin", readError, 4},
		{"backslash", `subdir\child.bin`, readError, 4},
		{"nul", "ok\x00.bin", readError, 4},
		{"nonregular", "subdir", "expected a regular file", 4},
		{"oversize", "large.bin", "file exceeds size limit", 4},
		{"mismatch", "ok.bin", "attachment size mismatch", 3},
	}
	if err := os.Symlink(outside, filepath.Join(dir, "escape.bin")); err == nil {
		cases = append(cases, pathCase{"symlink escape", "escape.bin", "read attachment", 4})
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			name, err := json.Marshal(tt.file)
			if err != nil {
				t.Fatal(err)
			}
			bad := writeFixture(t, filepath.Join(dir, "bad.json"), fmt.Sprintf(`{"channel":"other_name","channel_id":741,
				"messages":[
					{"id":2,"date":124,"text":"","media":"photo","file":"ok.bin","size":4},
					{"id":3,"date":124,"text":"","media":"document","file":%s,"size":%d}
				]}`, name, tt.size))
			newPath := filepath.Join(t.TempDir(), "archive.sqlite")
			for _, dbPath := range []string{path, newPath} {
				if _, err := Import(t.Context(), dbPath, gotd, bad); err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Fatalf("invalid path or payload: %v", err)
				}
			}
			if _, err := os.Stat(newPath); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("failed first import published a database: %v", err)
			}
			after, err := Show(t.Context(), path, 741)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("failed import changed the archive: %+v, %v", after, err)
			}
			db, err := openDB(path, "ro", false)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var count int
			if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM blobs").Scan(&count); err != nil || count != 0 {
				t.Fatalf("failed import left blobs: %d, %v", count, err)
			}
		})
	}
}

func TestMalformedDesktopExport(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.sqlite")
	for _, tt := range []struct {
		name, row, want string
	}{
		{"timestamp", `{"id":2,"type":"message","date_unixtime":"invalid","text":"text"}`, "invalid desktop date_unixtime"},
		{"text segment", `{"id":2,"type":"message","date_unixtime":"123","text":[{"value":"secret"}]}`, "invalid desktop text segment"},
		{"duplicate", `{"id":1,"type":"message","date_unixtime":"123","text":"text"}`, "duplicate message ID"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			input := writeFixture(t, filepath.Join(dir, "export.json"),
				`{"name":"Example","type":"public_channel","id":741,"messages":[
					{"id":1,"type":"message","date_unixtime":"123","text":""},`+tt.row+`]}`)
			_, err := Import(t.Context(), path, desktop, input)
			if err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), "secret") {
				t.Fatalf("malformed export error = %v", err)
			}
			if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("malformed export published a database: %v", err)
			}
		})
	}
	input := writeFixture(t, filepath.Join(dir, "large.json"), "")
	if err := os.Truncate(input, MaxExportBytes+1); err != nil {
		t.Fatal(err)
	}
	_, err := Import(t.Context(), path, desktop, input)
	if err == nil || !strings.Contains(err.Error(), "file exceeds size limit") {
		t.Fatalf("oversize export error = %v", err)
	}
}

func TestRejectOtherSQLiteSchemas(t *testing.T) {
	dir := t.TempDir()
	input := writeFixture(t, filepath.Join(dir, "export.json"), `{"channel":"example","channel_id":741,"messages":[]}`)
	for _, pragmas := range []string{
		"",
		"PRAGMA application_id = 1413957966; PRAGMA user_version = 2;", // TGIN
		fmt.Sprintf("PRAGMA application_id = %d; PRAGMA user_version = 99;", applicationID),
	} {
		path := filepath.Join(t.TempDir(), "other.sqlite")
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("CREATE TABLE unrelated (id INTEGER);" + pragmas); err != nil {
			db.Close()
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Import(t.Context(), path, gotd, input); err == nil {
			t.Fatal("archive accepted a foreign or unsupported SQLite schema")
		}
		if _, err := Show(t.Context(), path, 741); err == nil {
			t.Fatal("show accepted a foreign or unsupported SQLite schema")
		}
		if _, err := Coverage(t.Context(), path, CoverageOptions{ChannelID: 741,
			Window: Window{From: "2026-04-14", To: "2026-04-14", Timezone: "UTC"}}); err == nil {
			t.Fatal("coverage accepted a foreign or unsupported SQLite schema")
		}
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("archive altered a foreign or unsupported SQLite file: %v", err)
		}
	}
}
