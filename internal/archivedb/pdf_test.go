package archivedb

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestPDFIndexAndSearch(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "archive.sqlite")
	report := []byte("%PDF-1.7 synthetic report")
	scan := []byte("%PDF-1.7 synthetic scan")
	invalid := []byte("not a PDF")
	rejected := []byte("%PDF-1.7 synthetic malformed PDF")
	corruptHash := digest([]byte("original bytes"))
	if err := create(ctx, path, func(tx *sql.Tx) error {
		if err := writeChannel(ctx, tx, 725, ChannelSource{Source: gotd, Name: "example"}); err != nil {
			return err
		}
		write := func(id int64, source, name, mime, hash string, data []byte) error {
			return writeMessage(ctx, tx, archiveTarget{channel: 725}, 0, id, Observation{
				Source: source, Date: 123, Text: "Attachment", Media: "document",
				Attachment: &Attachment{
					Kind: "document", Status: stored, OriginalName: name, MIMEType: mime, SHA256: hash,
				},
			}, data)
		}
		// The preferred observation of message 42 points to a different PDF.
		if err := write(42, gotd, "scan.pdf", "", digest(scan), scan); err != nil {
			return err
		}
		if err := write(42, desktop, "report.bin", "", digest(report), report); err != nil {
			return err
		}
		if err := write(43, gotd, "copy.bin", "application/octet-stream", digest(report), report); err != nil {
			return err
		}
		if err := write(44, gotd, "invalid.bin", "application/pdf", digest(invalid), invalid); err != nil {
			return err
		}
		if err := write(45, gotd, "corrupt.pdf", "", corruptHash, []byte("%PDF-1.7 altered")); err != nil {
			return err
		}
		return write(46, gotd, "malformed.pdf", "", digest(rejected), rejected)
	}); err != nil {
		t.Fatal(err)
	}

	const phrase = "Лунный   реестр [42]"
	extractCalls := map[string]int{}
	first, err := indexPDFs(ctx, path, func(_ context.Context, data []byte) (string, error) {
		extractCalls[digest(data)]++
		switch {
		case bytes.Equal(data, report):
			return "Итог: лунный\nреестр [42].\f", nil
		case bytes.Equal(data, scan):
			return "\n\f\t ", nil
		case bytes.Equal(data, rejected):
			return "", errPDFInvalid
		default:
			return "", fmt.Errorf("unexpected extractor input %q", data)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		digest(report): pdfIndexed, digest(scan): pdfNoText, digest(invalid): pdfInvalid,
		digest(rejected): pdfInvalid, corruptHash: "hash_mismatch",
	}
	statuses := map[string]string{}
	for _, file := range first.Files {
		statuses[file.SHA256] = file.Status
	}
	if len(first.Files) != len(want) || !reflect.DeepEqual(statuses, want) ||
		!reflect.DeepEqual(extractCalls, map[string]int{digest(report): 1, digest(scan): 1, digest(rejected): 1}) {
		t.Fatalf("index report = %+v, extractor calls = %v", first, extractCalls)
	}
	t.Setenv("PATH", t.TempDir())
	second, err := IndexPDFs(ctx, path)
	if err != nil || !reflect.DeepEqual(first, second) {
		t.Fatalf("repeated indexing = %+v, %v, want %+v", second, err, first)
	}
	basic, err := Search(ctx, path, SearchOptions{Query: "лунный реестр [42]", Limit: DefaultSearchLimit})
	if err != nil || len(basic.Matches) != 0 {
		t.Fatalf("basic search = %+v, %v", basic, err)
	}
	result, err := SearchPDFs(ctx, path, PDFSearchOptions{Query: phrase, Channel: 725, Limit: DefaultSearchLimit})
	if err != nil || len(result.Matches) != 2 {
		t.Fatalf("PDF search = %+v, %v", result, err)
	}
	hit := result.Matches[0]
	if hit.ChannelID != 725 || hit.MessageID != 42 || hit.Filename != "report.bin" ||
		hit.SHA256 != digest(report) || hit.Snippet != "Итог: лунный реестр [42]." ||
		hit.PostURL != "https://t.me/example/42" || result.Matches[1].MessageID != 43 {
		t.Fatalf("PDF hits = %+v", result.Matches)
	}
	thread, err := ContextObservation(ctx, path, hit.ObservationKey, 0, 1)
	if err != nil || thread.Target.ID != 42 || thread.Target.Attachment == nil ||
		thread.Target.Attachment.SHA256 != hit.SHA256 || len(thread.After) != 1 || thread.After[0].ID != 43 {
		t.Fatalf("context for PDF = %+v, %v", thread, err)
	}
	var out bytes.Buffer
	if err := ExtractObservation(ctx, path, hit.ObservationKey, &out); err != nil || !bytes.Equal(out.Bytes(), report) {
		t.Fatalf("extract PDF = %q, %v", out.Bytes(), err)
	}
	limited, err := SearchPDFs(ctx, path, PDFSearchOptions{Query: phrase, Limit: 1})
	if err != nil || !reflect.DeepEqual(limited.Matches, result.Matches[:1]) {
		t.Fatalf("limited PDF search = %+v, %v", limited, err)
	}
}

func TestPDFSearchDialogObservations(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "mixed.sqlite")
	const dialog DialogID = "user:301:725"
	const otherDialog DialogID = "user:302:725"
	const message = 42
	const phrase = "printed in the PDF"
	publicPDF := []byte("%PDF-1.7 synthetic public document")
	privatePDFs := map[string][]byte{
		"first.pdf":  []byte("%PDF-1.7 synthetic first version"),
		"second.pdf": []byte("%PDF-1.7 synthetic second version"),
	}
	keys := make(map[string]string)
	if err := create(ctx, path, func(tx *sql.Tx) error {
		write := func(target archiveTarget, name string, data []byte) error {
			owner := int64(0)
			o := Observation{Source: gotd, Date: 123, Text: "Attachment " + name, Media: "document",
				Attachment: &Attachment{Kind: "document", Status: stored, OriginalName: name, SHA256: digest(data)}}
			if target.dialog != "" {
				var err error
				o.Provenance, err = target.dialog.provenance("incoming")
				if err != nil {
					return err
				}
				owner = o.Provenance.OwnerID
			}
			encoded, err := json.Marshal(o)
			if err != nil {
				return err
			}
			keys[name] = digest(encoded)
			return writeMessage(ctx, tx, target, owner, message, o, data)
		}
		for _, fixture := range []struct {
			target archiveTarget
			source string
			name   string
		}{
			{archiveTarget{channel: 725}, "example", "channel.pdf"},
			{archiveTarget{channel: -725}, "group", "chat.pdf"},
			{archiveTarget{dialog: otherDialog}, string(otherDialog), "other-owner.pdf"},
		} {
			if err := writeChannel(ctx, tx, fixture.target.key(), ChannelSource{Source: gotd, Name: fixture.source}); err != nil {
				return err
			}
			if err := write(fixture.target, fixture.name, publicPDF); err != nil {
				return err
			}
		}
		target := archiveTarget{dialog: dialog}
		if err := writeChannel(ctx, tx, target.key(), ChannelSource{Source: gotd, Name: string(dialog)}); err != nil {
			return err
		}
		for name, data := range privatePDFs {
			if err := write(target, name, data); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := indexPDFs(ctx, path, func(context.Context, []byte) (string, error) {
		return phrase, nil
	}); err != nil {
		t.Fatal(err)
	}

	opts := PDFSearchOptions{Query: phrase, Limit: DefaultSearchLimit}
	groups, err := SearchPDFs(ctx, path, opts)
	if err != nil || len(groups.Matches) != 2 {
		t.Fatalf("channel and chat PDF search = %+v, %v", groups, err)
	}
	chat, channel := groups.Matches[0], groups.Matches[1]
	if chat.ChannelID != -725 || chat.DialogID != "" || chat.PostURL != "" ||
		chat.ObservationKey != "channel:-725:42:gotd:"+keys["chat.pdf"] ||
		channel.ChannelID != 725 || channel.DialogID != "" || channel.PostURL != "https://t.me/example/42" ||
		channel.ObservationKey != "channel:725:42:gotd:"+keys["channel.pdf"] {
		t.Fatalf("channel/chat PDF hits = %+v", groups.Matches)
	}
	for _, hit := range groups.Matches {
		var out bytes.Buffer
		if err := ExtractObservation(ctx, path, hit.ObservationKey, &out); err != nil || !bytes.Equal(out.Bytes(), publicPDF) {
			t.Fatalf("extract channel/chat PDF = %q, %v", out.Bytes(), err)
		}
	}

	opts.DialogID = dialog
	private, err := SearchPDFs(ctx, path, opts)
	if err != nil || len(private.Matches) != len(privatePDFs) {
		t.Fatalf("private PDF search = %+v, %v", private, err)
	}
	encoded, err := json.Marshal(private)
	if err != nil || bytes.Contains(encoded, []byte(`"post_url"`)) || bytes.Contains(encoded, []byte(`"channel_id"`)) {
		t.Fatalf("private PDF search JSON = %s, %v", encoded, err)
	}
	seen := map[string]bool{}
	for _, hit := range private.Matches {
		payload, ok := privatePDFs[hit.Filename]
		if !ok || seen[hit.Filename] || hit.ChannelID != 0 || hit.DialogID != dialog || hit.MessageID != message ||
			hit.ObservationKey != string(dialog)+":42:gotd:"+keys[hit.Filename] || hit.SHA256 != digest(payload) {
			t.Fatalf("private PDF hit = %+v", hit)
		}
		seen[hit.Filename] = true
		thread, err := ContextObservation(ctx, path, hit.ObservationKey, 0, 0)
		if err != nil || thread.DialogID != dialog || thread.ChannelID != 0 || thread.PostURL != "" ||
			thread.Target.ID != message || thread.Target.Text != "Attachment "+hit.Filename ||
			thread.Target.Attachment == nil || thread.Target.Attachment.SHA256 != hit.SHA256 ||
			len(thread.Target.Observations) != 1 {
			t.Fatalf("context for private PDF = %+v, %v", thread, err)
		}
		var out bytes.Buffer
		if err := ExtractObservation(ctx, path, hit.ObservationKey, &out); err != nil || !bytes.Equal(out.Bytes(), payload) {
			t.Fatalf("extract private PDF = %q, %v", out.Bytes(), err)
		}
	}
}

func TestPDFCacheIsOptionalOnLegacyArchive(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "legacy.sqlite")
	payload := []byte("%PDF-1.7 legacy fixture")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(legacySchema + fmt.Sprintf("PRAGMA application_id = %d; PRAGMA user_version = 1;", applicationID) +
		"INSERT INTO channels VALUES (725)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO blobs VALUES (?, ?)", digest(payload), payload); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO message_observations VALUES
		(725, 42, 'desktop', ?, 123, 'File', 'document', 'stored', 'report.pdf', '', '', NULL, NULL, NULL, ?)`,
		digest([]byte("observation")), digest(payload)); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	opts := PDFSearchOptions{Query: "archive text", Limit: DefaultSearchLimit}
	result, err := SearchPDFs(ctx, path, opts)
	if err != nil || result.Matches == nil || len(result.Matches) != 0 {
		t.Fatalf("search without cache = %+v, %v", result, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("search changed legacy archive bytes: %v", err)
	}

	t.Setenv("PATH", t.TempDir())
	if _, err := IndexPDFs(ctx, path); err == nil || !strings.Contains(err.Error(), "Poppler pdftotext on PATH") {
		t.Fatalf("missing extractor error = %v", err)
	}
	index, err := indexPDFs(ctx, path, func(context.Context, []byte) (string, error) {
		return "", errPDFTimeout
	})
	if err != nil || len(index.Files) != 1 || index.Files[0].Status != "timeout" {
		t.Fatalf("timeout index = %+v, %v", index, err)
	}
	index, err = indexPDFs(ctx, path, func(context.Context, []byte) (string, error) {
		return "Archive text", nil
	})
	if err != nil || len(index.Files) != 1 || index.Files[0].Status != pdfIndexed {
		t.Fatalf("retry index = %+v, %v", index, err)
	}
	result, err = SearchPDFs(ctx, path, opts)
	if err != nil || len(result.Matches) != 1 || result.Matches[0].Filename != "report.pdf" || result.Matches[0].PostURL != "" {
		t.Fatalf("legacy PDF search = %+v, %v", result, err)
	}
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != legacyVersion {
		t.Fatalf("version after indexing = %d, %v", version, err)
	}
}

func TestPDFTextOutputLimit(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := pdfTextOutput{cancel: cancel}
	if n, err := out.Write(make([]byte, maxPDFTextBytes)); err != nil || n != maxPDFTextBytes {
		t.Fatalf("write up to bound = %d, %v", n, err)
	}
	if n, err := out.Write([]byte("x")); n != 0 || !errors.Is(err, errPDFOutputLimit) ||
		!out.exceeded || !errors.Is(ctx.Err(), context.Canceled) || out.buf.Len() != maxPDFTextBytes {
		t.Fatalf("write beyond bound = %d, %v, length %d, context %v", n, err, out.buf.Len(), ctx.Err())
	}
}
