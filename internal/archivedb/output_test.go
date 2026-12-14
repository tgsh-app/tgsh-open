package archivedb

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/tgsh-app/tgsh-open/internal/outputview"
)

func reducedOptions(mode string, limit int) outputview.Options {
	return outputview.Options{Mode: mode, Limit: limit, SnippetChars: 20}
}

func TestOutputArchiveSearchParityAndExactKeys(t *testing.T) {
	path := searchArchive(t)
	for _, opts := range []SearchOptions{
		{Query: "Граница", Limit: 500},
		{Query: "отчёт", Limit: 500},
		{Query: "[v1] 中文", Limit: 500, Channel: 725},
		{Query: "Граница", Limit: 500, From: "2026-01-01", To: "2026-01-01", Timezone: "Asia/Tokyo"},
		{Query: "pdf", Limit: 500, Kind: "document"},
		{Query: "no matches", Limit: 500},
	} {
		baseline, err := Search(t.Context(), path, opts)
		if err != nil {
			t.Fatal(err)
		}
		for _, mode := range []string{"count", "keys", "compact"} {
			result, err := SearchReduced(t.Context(), path, opts, reducedOptions(mode, 1))
			if err != nil || result.Total != len(baseline.Matches) || result.SourceStatus != "unknown" || result.Items == nil {
				t.Fatalf("%+v / %s: %+v, %v", opts, mode, result, err)
			}
			if mode == "count" {
				if result.Returned != 0 || result.HasMore {
					t.Fatal(result)
				}
				continue
			}
			if result.Returned != min(1, result.Total) || result.HasMore != (result.Total > 1) {
				t.Fatal(result)
			}
			for i, row := range result.Items {
				if row.ChannelID != baseline.Matches[i].ChannelID || row.MessageID != baseline.Matches[i].MessageID {
					t.Fatal("order/grouping changed", result)
				}
				for _, match := range []*OutputMatch{row.TextMatch, row.FilenameMatch} {
					if match == nil {
						continue
					}
					if match.OwnerIDs == nil || !match.Unattributed || len(match.OwnerIDs) != 0 {
						t.Fatal("invented owner for imported observation", match)
					}
					thread, err := ContextObservation(t.Context(), path, match.ObservationKey, 0, 0)
					if err != nil || thread.Target.ID != row.MessageID {
						t.Fatalf("cannot reopen key %s: %v", match.ObservationKey, err)
					}
					if mode == "keys" && match.Snippet != nil {
						t.Fatal("keys included a snippet")
					}
					if mode == "compact" && (match.Snippet == nil || !utf8.ValidString(match.Snippet.Text) || utf8.RuneCountInString(match.Snippet.Text) > 20 || strings.ContainsAny(match.Snippet.Text, "\n\r\t")) {
						t.Fatal("invalid fragment", match)
					}
				}
			}
		}
	}
	// A filename match can come from another observation than the text match.
	result, err := SearchReduced(t.Context(), path, SearchOptions{Query: "отчёт"}, reducedOptions("keys", 10))
	if err != nil || result.Total != 1 || result.Items[0].TextMatch == nil || result.Items[0].FilenameMatch == nil {
		t.Fatalf("mixed match = %+v, %v", result, err)
	}
}

func TestOutputArchiveAllowlist(t *testing.T) {
	path := searchArchive(t)
	for _, mode := range []string{"count", "keys"} {
		result, err := SearchReduced(t.Context(), path, SearchOptions{Query: "отчёт"}, reducedOptions(mode, 10))
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(result)
		for _, forbidden := range []string{"Отчёт", "отчёт", "report", "bin", "pdf", "Sample", "snippet", "post_url", "attachment", "filename\"", "path", "caption", "title", "name\""} {
			if bytes.Contains(data, []byte(forbidden)) {
				t.Fatalf("%s leaked %q: %s", mode, forbidden, data)
			}
		}
	}
}

func outputPDFArchive(t *testing.T) string {
	t.Helper()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "SENSITIVE_PATH.sqlite")
	if err := create(ctx, path, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, pdfCacheSchema); err != nil {
			return err
		}
		for _, target := range []archiveTarget{{channel: 725}, {channel: -725}, {dialog: "user:301:725"}, {dialog: "user:302:725"}} {
			if err := writeChannel(ctx, tx, target.key(), ChannelSource{Source: gotd, Name: "SENSITIVE_TITLE"}); err != nil {
				return err
			}
			for i := int64(0); i < 3; i++ {
				data := []byte(fmt.Sprintf("synthetic PDF bytes %v/%d", target, i))
				owner := int64(0)
				o := Observation{Source: gotd, Date: 1767225600, Text: "SENSITIVE_CAPTION", Media: "document",
					Attachment: &Attachment{Kind: "document", Status: stored, OriginalName: "SENSITIVE_FILENAME.pdf", Path: "SENSITIVE_DIRECTORY/file.pdf", SHA256: digest(data)}}
				if target.dialog != "" {
					var err error
					o.Provenance, err = target.dialog.provenance("incoming")
					if err != nil {
						return err
					}
					owner = o.Provenance.OwnerID
				} else if target.channel < 0 {
					owner = 301
				}
				if err := writeMessage(ctx, tx, target, owner, 9007199254740993+i, o, data); err != nil {
					return err
				}
				if target.channel == 725 && i == 0 {
					// One imported observation can also have several verified owners.
					for _, verifiedOwner := range []int64{301, 302} {
						if err := writeMessage(ctx, tx, target, verifiedOwner, 9007199254740993, o, data); err != nil {
							return err
						}
					}
					// PDF search counts both observations; message search groups them.
					o.Source = desktop
					if err := writeMessage(ctx, tx, target, 0, 9007199254740993, o, data); err != nil {
						return err
					}
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO pdf_text_cache VALUES (?, 'indexed', ?)`, digest(data), strings.Repeat("前", 100)+"SENSITIVE_PDF_TEXT 中文 "+strings.Repeat("後", 100)); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestOutputPDFScopeOwnersKeysAndBytes(t *testing.T) {
	path := outputPDFArchive(t)
	for _, opts := range []PDFSearchOptions{
		{Query: "中文", Limit: 500}, {Query: "中文", Channel: -725, Limit: 500},
		{Query: "中文", Channel: 725, Limit: 500},
		{Query: "中文", DialogID: "user:301:725", Limit: 500},
		{Query: "absent", Limit: 500},
	} {
		baseline, err := SearchPDFs(t.Context(), path, opts)
		if err != nil {
			t.Fatal(err)
		}
		for _, mode := range []string{"count", "keys", "compact"} {
			result, err := SearchPDFsReduced(t.Context(), path, opts, reducedOptions(mode, 1))
			if err != nil || result.Total != len(baseline.Matches) || result.Scope.IndexStatus != "present" || result.SourceStatus != "unknown" {
				t.Fatalf("PDF %+v / %s: %+v, %v", opts, mode, result, err)
			}
			encoded, _ := json.Marshal(result)
			if mode != "compact" && bytes.Contains(encoded, []byte("SENSITIVE")) {
				t.Fatalf("PDF leaked content: %s", encoded)
			}
			if mode == "count" && (result.Returned != 0 || result.HasMore) {
				t.Fatal(result)
			}
			for i, row := range result.Items {
				match := row.PDFMatch
				if match.ObservationKey != baseline.Matches[i].ObservationKey || row.MessageID != 9007199254740993 || row.DialogID != opts.DialogID {
					t.Fatal("PDF lost identity or order", row)
				}
				if row.DialogID != "" || row.ChannelID < 0 {
					if !reflect.DeepEqual(match.OwnerIDs, []int64{301}) || match.Unattributed {
						t.Fatal("lost verified owner", match)
					}
				} else if !reflect.DeepEqual(match.OwnerIDs, []int64{301, 302}) || !match.Unattributed {
					t.Fatal("lost known owners or unknown attribution", match)
				}
				var blob bytes.Buffer
				if err := ExtractObservation(t.Context(), path, match.ObservationKey, &blob); err != nil || !strings.HasPrefix(blob.String(), "synthetic PDF bytes") {
					t.Fatalf("extract = %q, %v", &blob, err)
				}
				if mode == "compact" && (match.Snippet == nil || !match.Snippet.Truncated || utf8.RuneCountInString(match.Snippet.Text) > 20) {
					t.Fatal("PDF not bounded", match)
				}
			}
		}
	}
	// Message search must carry the same private owner binding as PDF search.
	result, err := SearchReduced(t.Context(), path, SearchOptions{Query: "SENSITIVE_CAPTION", DialogID: "user:302:725"}, reducedOptions("keys", 1))
	if err != nil || result.Total != 3 || !reflect.DeepEqual(result.Items[0].TextMatch.OwnerIDs, []int64{302}) {
		t.Fatalf("private message search = %+v, %v", result, err)
	}
	posts, err := SearchReduced(t.Context(), path, SearchOptions{Query: "SENSITIVE_CAPTION", Channel: 725}, reducedOptions("count", 1))
	if err != nil || posts.Total != 3 {
		t.Fatalf("post grouping = %+v, %v", posts, err)
	}
	observations, err := SearchPDFsReduced(t.Context(), path, PDFSearchOptions{Query: "中文", Channel: 725}, reducedOptions("count", 1))
	if err != nil || observations.Total != 4 {
		t.Fatalf("observation total = %+v, %v", observations, err)
	}
}

func TestOutputTotalBeyondPageLimit(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "many.sqlite")
	if err := create(ctx, path, func(tx *sql.Tx) error {
		if err := writeChannel(ctx, tx, 725, ChannelSource{Source: gotd, Name: "synthetic"}); err != nil {
			return err
		}
		for i := int64(1); i <= 502; i++ {
			text := "match"
			if i <= 500 {
				text += " boundary"
			}
			if err := writeMessage(ctx, tx, archiveTarget{channel: 725}, 0, i, Observation{Source: gotd, Date: i, Text: text}, nil); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"count", "keys"} {
		result, err := SearchReduced(ctx, path, SearchOptions{Query: "match"}, reducedOptions(mode, 500))
		if err != nil || result.Total != 502 {
			t.Fatalf("beyond page = %+v, %v", result, err)
		}
		if mode == "count" {
			if result.Returned != 0 || result.HasMore {
				t.Fatal(result)
			}
		} else if result.Returned != 500 || !result.HasMore || result.Items[499].MessageID != 500 {
			t.Fatal(result)
		}
	}
	result, err := SearchReduced(ctx, path, SearchOptions{Query: "boundary"}, reducedOptions("keys", 500))
	if err != nil || result.Total != 500 || result.Returned != 500 || result.HasMore {
		t.Fatalf("exact page boundary = %+v, %v", result, err)
	}
}

func TestOutputPDFNoIndexAndOldArchiveNoMigration(t *testing.T) {
	path := searchArchive(t)
	result, err := SearchPDFsReduced(t.Context(), path, PDFSearchOptions{Query: "anything"}, reducedOptions("keys", 1))
	if err != nil || result.Total != 0 || result.Items == nil || result.Scope.IndexStatus != "absent" {
		t.Fatalf("no index = %+v, %v", result, err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DROP TABLE observation_feed; DROP TABLE observation_feed_identity; PRAGMA user_version = 5"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	result, err = SearchReduced(t.Context(), path, SearchOptions{Query: "отчёт"}, reducedOptions("keys", 1))
	if err != nil || result.Total != 1 || !result.Items[0].TextMatch.Unattributed {
		t.Fatalf("old archive = %+v, %v", result, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("reduced read changed archive", err)
	}
}
