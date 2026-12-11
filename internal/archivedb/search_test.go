package archivedb

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func searchArchive(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.sqlite")
	writeFixture(t, filepath.Join(dir, "report.bin"), "artificial document bytes")
	for _, input := range []struct{ source, content string }{
		{gotd, `{"channel":"@Sample_News","channel_id":725,"messages":[
			{"id":5,"date":1767225599,"text":"Граница до полуночи"},
			{"id":10,"date":1767225600,"text":"Граница начала","media":"photo","file":"photos/Граница.JPG"},
			{"id":42,"date":1767225601,"text":"` + strings.Repeat("样", 200) + `Публичный отчёт [v1] 中文` + strings.Repeat("界", 200) + `",
			 "media":"document","file":"report.bin","original_name":"Отчёт-источник.pdf"},
			{"id":76,"date":1767311999,"text":"Граница закрытия"},
			{"id":130,"date":1767312000,"text":"Граница после","media":"document","original_name":"Только_метаданные.PDF"},
			{"id":220,"date":1767312001,"text":"","media":"document","file":"absent.bin","original_name":"Недоступный.PDF"}
		]}`},
		{desktop, `{"name":"Sample Desk","type":"public_channel","id":725,"messages":[
			{"id":10,"type":"message","date_unixtime":"1767225600","text":"Граница начала"},
			{"id":42,"type":"message","date_unixtime":"1767312000",
			 "text":["Изменённый ",{"type":"bold","text":"ОТЧЁТ [v1] 中文"}],"file_name":"Копия-отчёта.PDF"}
		]}`},
		{desktop, `{"name":"Looks_Like_Username","type":"public_channel","id":726,"messages":[
			{"id":42,"type":"message","date_unixtime":"1767225600","text":"Граница другого канала"},
			{"id":43,"type":"message","date_unixtime":"1767225602","text":"Другое сообщение"}
		]}`},
	} {
		file := writeFixture(t, filepath.Join(dir, "export.json"), input.content)
		if _, err := Import(t.Context(), path, input.source, file); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestSearchObservations(t *testing.T) {
	path := searchArchive(t)
	tests := []struct {
		query, text, file, source, status, preferredStatus string
		id                                                 int64
		extractable                                        bool
	}{
		{query: "[V1] 中文", text: "[v1] 中文", id: 42, preferredStatus: stored, extractable: true},
		{query: "ОТЧЁТ", text: "отчёт", file: "Отчёт-источник.pdf", source: gotd, status: stored, id: 42, preferredStatus: stored, extractable: true},
		{query: "КОПИЯ-ОТЧЁТА.PDF", file: "Копия-отчёта.PDF", source: desktop, status: omitted, id: 42, preferredStatus: stored, extractable: true},
		{query: "только_метаданные.pdf", file: "Только_метаданные.PDF", source: gotd, status: omitted, id: 130, preferredStatus: omitted},
		{query: "недоступный.pdf", file: "Недоступный.PDF", source: gotd, status: missing, id: 220, preferredStatus: missing},
		{query: "граница.jpg", file: "Граница.JPG", source: gotd, status: missing, id: 10, preferredStatus: missing},
	}
	for _, test := range tests {
		t.Run(test.query, func(t *testing.T) {
			result, err := Search(t.Context(), path, SearchOptions{Query: test.query, Limit: DefaultSearchLimit})
			if err != nil || len(result.Matches) != 1 {
				t.Fatalf("search = %+v, %v", result, err)
			}
			hit := result.Matches[0]
			if hit.ChannelID != 725 || hit.MessageID != test.id || hit.Extractable != test.extractable ||
				hit.PostURL != fmt.Sprintf("https://t.me/Sample_News/%d", test.id) ||
				hit.Attachment == nil || hit.Attachment.Status != test.preferredStatus {
				t.Fatalf("unexpected hit: %+v", hit)
			}
			if test.text == "" {
				if hit.TextMatch != nil {
					t.Fatalf("unexpected text match: %+v", hit.TextMatch)
				}
			} else if m := hit.TextMatch; m == nil || m.Source != gotd || !strings.Contains(m.Snippet, test.text) ||
				!utf8.ValidString(m.Snippet) || utf8.RuneCountInString(m.Snippet) > 160 ||
				!strings.HasPrefix(m.Snippet, "…") || !strings.HasSuffix(m.Snippet, "…") {
				t.Fatalf("unexpected snippet: %+v", m)
			}
			if test.file == "" {
				if hit.FilenameMatch != nil {
					t.Fatalf("unexpected filename match: %+v", hit.FilenameMatch)
				}
			} else if m := hit.FilenameMatch; m == nil || m.Source != test.source || m.Name != test.file || m.Status != test.status {
				t.Fatalf("unexpected filename match: %+v", m)
			}
		})
	}
}

func TestSearchFilters(t *testing.T) {
	path := searchArchive(t)
	tests := []struct {
		name string
		opts SearchOptions
		ids  [][2]int64
	}{
		{"utc day", SearchOptions{From: "2026-01-01", To: "2026-01-01"}, [][2]int64{{725, 10}, {725, 76}, {726, 42}}},
		{"local day", SearchOptions{From: "2026-01-01", To: "2026-01-01", Timezone: "Europe/Berlin"}, [][2]int64{{725, 5}, {725, 10}, {726, 42}}},
		{"from only", SearchOptions{From: "2026-01-02"}, [][2]int64{{725, 130}}},
		{"to only", SearchOptions{To: "2025-12-31"}, [][2]int64{{725, 5}}},
		{"channel", SearchOptions{Channel: 726}, [][2]int64{{726, 42}}},
		{"photo", SearchOptions{Kind: "photo"}, [][2]int64{{725, 10}}},
		{"document", SearchOptions{Kind: "document"}, [][2]int64{{725, 130}}},
		{"limit", SearchOptions{Limit: 2}, [][2]int64{{725, 5}, {725, 10}}},
		{"literal wildcard", SearchOptions{Query: "%_.*"}, [][2]int64{}},
		{"observation date", SearchOptions{Query: "копия", From: "2026-01-02", To: "2026-01-02"}, [][2]int64{{725, 42}}},
		{"same observation must match filters", SearchOptions{Query: "копия", To: "2026-01-01"}, [][2]int64{}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if test.opts.Limit == 0 {
				test.opts.Limit = DefaultSearchLimit
			}
			if test.opts.Query == "" {
				test.opts.Query = "гРАНИЦА"
			}
			result, err := Search(t.Context(), path, test.opts)
			if err != nil || result.Matches == nil {
				t.Fatalf("search = %+v, %v", result, err)
			}
			ids := make([][2]int64, 0, len(result.Matches))
			for _, hit := range result.Matches {
				ids = append(ids, [2]int64{hit.ChannelID, hit.MessageID})
				if hit.ChannelID == 726 && hit.PostURL != "" {
					t.Fatalf("Desktop title yielded a link: %q", hit.PostURL)
				}
				if test.name == "observation date" && (hit.Date != 1767225601 ||
					hit.FilenameMatch == nil || hit.FilenameMatch.Date != 1767312000) {
					t.Fatalf("preferred and matched dates = %+v, %+v", hit, hit.FilenameMatch)
				}
			}
			if !reflect.DeepEqual(ids, test.ids) {
				t.Fatalf("hit IDs = %v, want %v", ids, test.ids)
			}
		})
	}
}

func TestContextSparseIDs(t *testing.T) {
	path := searchArchive(t)
	view, err := Show(t.Context(), path, 725)
	if err != nil {
		t.Fatal(err)
	}
	result, err := Context(t.Context(), path, 725, 42, 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	if result.ChannelID != 725 || result.PostURL != "https://t.me/Sample_News/42" ||
		!reflect.DeepEqual(result.Target, view.Messages[2]) ||
		!reflect.DeepEqual(result.Before, view.Messages[:2]) ||
		!reflect.DeepEqual(result.After, view.Messages[3:4]) ||
		result.Before[0].ID != 5 || result.Before[1].ID != 10 || result.After[0].ID != 76 {
		t.Fatalf("context = %+v", result)
	}
	result, err = Context(t.Context(), path, 726, 42, 0, 0)
	if err != nil || result.Target.ID != 42 || result.PostURL != "" ||
		result.Before == nil || len(result.Before) != 0 || result.After == nil || len(result.After) != 0 {
		t.Fatalf("target-only context = %+v, %v", result, err)
	}
}

func TestPostURLAmbiguity(t *testing.T) {
	for _, test := range []struct {
		name, observed string
		channel        int64
		want           string
	}{
		{"case and prefix", "sample_news", 725, "https://t.me/Sample_News/42"},
		{"alias conflict", "other_alias", 725, ""},
		{"username reused across channels", "sample_news", 726, ""},
		{"invalid gotd metadata", "sample_news/extra", 725, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := searchArchive(t)
			file := writeFixture(t, filepath.Join(t.TempDir(), "additional.json"),
				fmt.Sprintf(`{"channel":%q,"channel_id":%d,"messages":[]}`, test.observed, test.channel))
			if _, err := Import(t.Context(), path, gotd, file); err != nil {
				t.Fatal(err)
			}
			context, err := Context(t.Context(), path, 725, 42, 0, 0)
			if err != nil || context.PostURL != test.want {
				t.Fatalf("observed URL = %q, %v, want %q", context.PostURL, err, test.want)
			}
		})
	}
}

func TestLookupErrors(t *testing.T) {
	path := searchArchive(t)
	_, err := Search(t.Context(), path, SearchOptions{Query: "unknown", Channel: 999, Limit: 1})
	if err == nil || err.Error() != "channel is not in the archive" {
		t.Fatalf("absent search channel = %v", err)
	}
	_, err = Context(t.Context(), path, 725, 43, 2, 2)
	if err == nil || err.Error() != "message is not in the archive for this channel" {
		t.Fatalf("absent message = %v", err)
	}
	corrupt := writeFixture(t, filepath.Join(t.TempDir(), "corrupt.sqlite"), strings.Repeat("bad data", 128))
	if _, err := Search(t.Context(), corrupt, SearchOptions{Query: "unknown", Limit: 1}); err == nil {
		t.Fatal("search accepted a corrupt archive")
	}
	if _, err := Context(t.Context(), corrupt, 725, 42, 0, 0); err == nil {
		t.Fatal("context accepted a corrupt archive")
	}
}

func TestLookupMissingBlob(t *testing.T) {
	path := searchArchive(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Bypass the importer's foreign key checks to simulate a damaged archive.
	if _, err := db.ExecContext(t.Context(), "PRAGMA foreign_keys = OFF; DELETE FROM blobs"); err != nil {
		t.Fatal(err)
	}
	_, err = Search(t.Context(), path, SearchOptions{Query: "отчёт", Limit: 1})
	if err == nil || !strings.Contains(err.Error(), "stored attachment bytes are missing") {
		t.Fatalf("search with missing blob = %v", err)
	}
	_, err = Context(t.Context(), path, 725, 42, 0, 0)
	if err == nil || !strings.Contains(err.Error(), "stored attachment bytes are missing") {
		t.Fatalf("context with missing blob = %v", err)
	}
}
