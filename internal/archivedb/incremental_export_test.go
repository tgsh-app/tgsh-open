package archivedb

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestIncrementalExportImportBackfillAndReplay(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.sqlite")
	importJSON := func(source, name, data string) error {
		t.Helper()
		_, err := Import(ctx, path, source, writeFixture(t, filepath.Join(dir, name), data))
		return err
	}
	writeFixture(t, filepath.Join(dir, "gotd.txt"), "gotd original")
	writeFixture(t, filepath.Join(dir, "desktop.txt"), "desktop original")
	initial := `{"channel_id":725,"channel":"example","messages":[
		{"id":42,"date":123,"text":"First","media":"document","media_id":"36","file_status":"missing"},
		{"id":60,"date":124,"text":"Gotd copy","media":"document","file":"gotd.txt"}]}`
	if err := importJSON(gotd, "initial.json", initial); err != nil {
		t.Fatal(err)
	}
	opts := IncrementalOptions{ChannelID: 725, Limit: 1}
	first := incrementalPage(t, path, opts)
	if !first.HasMore || len(first.Observations) != 1 || first.Observations[0].Text != "First" ||
		first.Observations[0].Attachment == nil || first.Observations[0].Attachment.Status != missing ||
		first.Scope.OwnerID != nil || first.Format != "tgsh-open.archive-incremental" || first.Version != 1 {
		t.Fatalf("first page = %+v", first)
	}

	// Commit older IDs and a version with the same ID between pages.
	update := `{"channel_id":725,"channel":"example","messages":[
		{"id":10,"date":100,"text":"Discovered older post"},
		{"id":42,"date":123,"text":"Second version"}]}`
	if err := importJSON(gotd, "update.json", update); err != nil {
		t.Fatal(err)
	}
	desktopCopy := `{"type":"public_channel","id":725,"name":"Example","messages":[
		{"id":60,"type":"message","date_unixtime":"124","text":"Desktop copy","file":"desktop.txt"}]}`
	if err := importJSON(desktop, "desktop.json", desktopCopy); err != nil {
		t.Fatal(err)
	}
	// A repeated ID after a valid first row rolls back the rows and their positions.
	if err := importJSON(gotd, "broken.json", `{"channel_id":725,"channel":"example","messages":[
		{"id":71,"date":125,"text":"Rolled back"},{"id":71,"date":125,"text":"Duplicate"}]}`); err == nil {
		t.Fatal("broken import succeeded")
	}

	payload := []byte("late attachment")
	size := int64(len(payload))
	fresh := Observation{Date: 123, Text: "First", Media: "document",
		Attachment: &Attachment{Kind: "document", MediaID: "36", Size: &size}}
	conflict := fresh
	conflict.Attachment = &Attachment{Kind: "document", MediaID: "37", Size: &size}
	if _, err := StoreBackfilledAttachment(ctx, path, 725, 42, conflict, payload); !errors.Is(err, ErrAttachmentConflict) {
		t.Fatalf("backfill conflict = %v", err)
	}
	if stored, err := StoreBackfilledAttachment(ctx, path, 725, 42, fresh, payload); err != nil || stored.Status != "stored" {
		t.Fatalf("backfill = %+v, %v", stored, err)
	}

	opts.Cursor = first.NextCursor
	page := incrementalPage(t, path, opts)
	if retry := incrementalPage(t, path, opts); !reflect.DeepEqual(retry, page) {
		t.Fatalf("retry changed page: %+v vs %+v", retry, page)
	}
	rows := append([]IncrementalObservation{}, page.Observations...)
	for page.HasMore {
		opts.Cursor = page.NextCursor
		page = incrementalPage(t, path, opts)
		rows = append(rows, page.Observations...)
		if len(rows) > 5 {
			t.Fatalf("pagination repeated observations: %+v", rows)
		}
	}
	if len(rows) != 5 || rows[0].Text != "Gotd copy" || rows[1].MessageID != "10" ||
		rows[2].Text != "Second version" || rows[2].MessageID != "42" || rows[2].Key == first.Observations[0].Key ||
		rows[3].Text != "Desktop copy" || rows[3].Source != desktop || rows[3].Key == rows[0].Key ||
		rows[4].MessageID != "42" || rows[4].Key == first.Observations[0].Key {
		t.Fatalf("incremental rows = %+v", rows)
	}
	for _, row := range append([]IncrementalObservation{first.Observations[0]}, rows...) {
		context, err := ContextObservation(ctx, path, row.Key, 0, 0)
		if err != nil || len(context.Target.Observations) != 1 || !reflect.DeepEqual(context.Target.Observations[0], row.Observation) {
			t.Fatalf("exact context for %s = %+v, %v", row.Key, context, err)
		}
	}
	for i, want := range map[int]string{0: "gotd original", 3: "desktop original", 4: string(payload)} {
		var out bytes.Buffer
		row := rows[i]
		if err := ExtractObservation(ctx, path, row.Key, &out); err != nil || out.String() != want ||
			row.Attachment == nil || row.Attachment.Status != "stored" || digest(out.Bytes()) != row.Attachment.SHA256 {
			t.Fatalf("exact file for %s = %q, %v", row.Key, out.Bytes(), err)
		}
	}
	// Retry an import and a backfill, and import a list with no messages.
	if err := importJSON(gotd, "update.json", update); err != nil {
		t.Fatal(err)
	}
	if stored, err := StoreBackfilledAttachment(ctx, path, 725, 42, fresh, payload); err != nil || stored.Status != "already_stored" {
		t.Fatalf("replayed backfill = %+v, %v", stored, err)
	}
	if err := importJSON(gotd, "empty.json", `{"channel_id":725,"channel":"example","messages":[]}`); err != nil {
		t.Fatal(err)
	}
	opts.Cursor = page.NextCursor
	empty := incrementalPage(t, path, opts)
	if empty.HasMore || empty.Observations == nil || len(empty.Observations) != 0 || empty.NextCursor != opts.Cursor {
		t.Fatalf("empty page = %+v", empty)
	}
	if err := transaction(ctx, path, "rw", false, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE blobs SET data = X'00' WHERE sha256 = ?`, rows[3].Attachment.SHA256)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var corrupt bytes.Buffer
	if err := ExtractObservation(ctx, path, rows[3].Key, &corrupt); err == nil ||
		!strings.Contains(err.Error(), "SHA-256 mismatch") || corrupt.Len() != 0 {
		t.Fatalf("corrupt payload = %q, %v", corrupt.Bytes(), err)
	}
}

func TestIncrementalExportScopeAndCursor(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.sqlite")
	window := Window{From: "1970-01-01", To: "1970-01-01", Timezone: "UTC"}
	publish := func(channel int64, dialog DialogID, owner int64, body string) {
		t.Helper()
		scope := CoverageOptions{ChannelID: channel, DialogID: dialog, Window: window,
			CoverageScope: CoverageScope{Account: "example", OwnerID: owner}}
		attempt, err := BeginFetch(ctx, path, scope)
		if err != nil {
			t.Fatal(err)
		}
		identity := fmt.Sprintf(`"channel_id":%d`, channel)
		direction := ""
		if dialog != "" {
			identity = fmt.Sprintf(`"dialog_id":%q`, dialog)
			direction = `,"direction":"incoming"`
		}
		input := writeFixture(t, filepath.Join(dir, "stage.json"), fmt.Sprintf(
			`{"channel":"example",%s,"from":"1970-01-01","to":"1970-01-01","timezone":"UTC",
			"messages":[{"id":42,"date":123,"text":%q%s}]}`, identity, body, direction))
		if _, err := attempt.Publish(ctx, input); err != nil {
			t.Fatal(err)
		}
	}
	publish(725, "", 101, "Shared content")
	publish(725, "", 102, "Shared content")
	publish(725, "", 102, "Another version")
	publish(725, "", 101, "Shared content")
	publish(-725, "", 101, "Basic group")
	publish(0, "user:101:725", 101, "Private dialog")
	publish(0, "user:102:725", 102, "Other private dialog")

	opts := IncrementalOptions{ChannelID: 725, OwnerID: 101, Limit: 10}
	first := incrementalPage(t, path, opts)
	other := opts
	other.OwnerID = 102
	second := incrementalPage(t, path, other)
	if len(first.Observations) != 1 || len(second.Observations) != 2 || first.Scope.OwnerID == nil ||
		*first.Scope.OwnerID != "101" || second.Observations[0].Key != first.Observations[0].Key ||
		second.Observations[1].Text != "Another version" {
		t.Fatalf("owner pages = %+v, %+v", first, second)
	}
	unattributed := incrementalPage(t, path, IncrementalOptions{ChannelID: 725, Limit: 10})
	if len(unattributed.Observations) != 0 {
		t.Fatalf("owner rows leaked into unattributed scope: %+v", unattributed)
	}
	group := incrementalPage(t, path, IncrementalOptions{ChannelID: -725, OwnerID: 101, Limit: 10})
	if len(group.Observations) != 1 || group.Observations[0].Text != "Basic group" {
		t.Fatalf("group page = %+v", group)
	}
	private := incrementalPage(t, path, IncrementalOptions{DialogID: "user:101:725", Limit: 10})
	if len(private.Observations) != 1 || private.Observations[0].Text != "Private dialog" ||
		private.Observations[0].Provenance == nil || private.Observations[0].Provenance.OwnerID != 101 {
		t.Fatalf("private page = %+v", private)
	}
	if result, err := ContextObservation(ctx, path, private.Observations[0].Key, 0, 0); err != nil ||
		result.Target.Text != "Private dialog" || result.DialogID != "user:101:725" {
		t.Fatalf("exact private context = %+v, %v", result, err)
	}
	otherDB := filepath.Join(dir, "other.sqlite")
	staged := writeFixture(t, filepath.Join(dir, "other.json"), `{"channel_id":725,"channel":"example","messages":[]}`)
	if _, err := Import(ctx, otherDB, gotd, staged); err != nil {
		t.Fatal(err)
	}
	badCursor := func(path string, scope IncrementalOptions, cursor string) {
		t.Helper()
		scope.Cursor = cursor
		if result, err := ExportIncremental(ctx, path, scope); err == nil || result.NextCursor != "" {
			t.Fatalf("accepted wrong cursor %q: %+v, %v", cursor, result, err)
		}
	}
	badCursor(path, other, first.NextCursor)
	badCursor(path, IncrementalOptions{ChannelID: -725, OwnerID: 101, Limit: 10}, first.NextCursor)
	badCursor(path, IncrementalOptions{DialogID: "user:102:725", Limit: 10}, private.NextCursor)
	badCursor(otherDB, opts, first.NextCursor)
	badCursor(path, opts, "garbage")
	parts := strings.Split(first.NextCursor, ".")
	parts[len(parts)-2] = "999999"
	badCursor(path, opts, strings.Join(parts, "."))
	parts = strings.Split(first.NextCursor, ".")
	parts[len(parts)-1] = strings.Repeat("x", 32)
	badCursor(path, opts, strings.Join(parts, "."))

	// A copy preserves the cursor only while the exact position exists. Two
	// independent writes can occupy the same sequence in a restored copy.
	copyPath := filepath.Join(dir, "copy.sqlite")
	image, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(copyPath, image, 0600); err != nil {
		t.Fatal(err)
	}
	opts.Cursor = first.NextCursor
	if got := incrementalPage(t, copyPath, opts); len(got.Observations) != 0 {
		t.Fatalf("copy has unexpected new observations: %+v", got)
	}
	originalCursor := unattributed.NextCursor
	unattributedOpts := IncrementalOptions{ChannelID: 725, Limit: 10, Cursor: originalCursor}
	for i, db := range []string{path, copyPath} {
		input := writeFixture(t, filepath.Join(dir, "branch.json"), fmt.Sprintf(
			`{"channel_id":725,"channel":"example","messages":[{"id":42,"date":123,"text":"Branch %d"}]}`, i))
		if _, err := Import(ctx, db, gotd, input); err != nil {
			t.Fatal(err)
		}
	}
	newPage := incrementalPage(t, path, unattributedOpts)
	badCursor(copyPath, unattributedOpts, newPage.NextCursor)
}

func TestIncrementalExportBootstrapKeepsLegacyKeysAndAttribution(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "legacy.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hash := digest([]byte("legacy"))
	if _, err := db.Exec(dialogSchema + fmt.Sprintf("PRAGMA application_id = %d; PRAGMA user_version = 5;", applicationID) + `
		INSERT INTO channels VALUES (725), (-725), ('user:101:725');
		INSERT INTO channel_sources VALUES
			(725, 'gotd', 'example', '', '', ''), (-725, 'gotd', 'example', '', '', ''),
			('user:101:725', 'gotd', 'example', '', '', '');
		INSERT INTO coverage_observations VALUES
			('attempt', 725, 'gotd', 'example', 101, 'live', 'request',
			 '1970-01-01', '1970-01-01', 'UTC', 0, 86400, 'complete', 86400, 86401);`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO message_observations
		(channel_id, message_id, source, digest, date, text, media, file_status, file_path, original_name, mime_type, user_direction)
		VALUES (725, 42, 'gotd', ?, 123, 'Old channel', '', '', '', '', '', ''),
		       (-725, 42, 'gotd', ?, 123, 'Old basic group', '', '', '', '', '', ''),
		       ('user:101:725', 42, 'gotd', ?, 123, 'Old private dialog', '', '', '', '', '', 'incoming')`,
		hash, hash, hash); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	window := Window{From: "1970-01-01", To: "1970-01-01", Timezone: "UTC"}
	before, err := Export(ctx, path, 725, window)
	if err != nil || len(before.Observations) != 1 {
		t.Fatalf("legacy snapshot = %+v, %v", before, err)
	}
	opts := IncrementalOptions{ChannelID: 725, Limit: 10}
	if _, err := ExportIncremental(ctx, path, opts); err == nil || !strings.Contains(err.Error(), "--bootstrap") {
		t.Fatalf("reading legacy feed = %v", err)
	}
	opts.Bootstrap = true
	legacy := incrementalPage(t, path, opts)
	after, err := Export(ctx, path, 725, window)
	if err != nil || !reflect.DeepEqual(after, before) || len(legacy.Observations) != 1 ||
		legacy.Observations[0].Key != before.Observations[0].Key ||
		!reflect.DeepEqual(legacy.Observations[0].Observation, before.Observations[0].Observation) {
		t.Fatalf("bootstrap changed the snapshot or key: %+v, %+v, %v", legacy, after, err)
	}
	opts.Bootstrap = false
	if again := incrementalPage(t, path, opts); !reflect.DeepEqual(again, legacy) {
		t.Fatalf("bootstrap changed cursor identity: %+v, %+v", legacy, again)
	}
	opts.OwnerID = 101
	if page := incrementalPage(t, path, opts); len(page.Observations) != 0 {
		t.Fatalf("coverage attributed an old channel observation: %+v", page)
	}
	opts.ChannelID = -725
	if page := incrementalPage(t, path, opts); len(page.Observations) != 0 {
		t.Fatalf("bootstrap attributed an old basic group observation: %+v", page)
	}
	private := incrementalPage(t, path, IncrementalOptions{DialogID: "user:101:725", Limit: 10})
	if len(private.Observations) != 1 || private.Observations[0].Text != "Old private dialog" {
		t.Fatalf("bootstrap lost typed private observation: %+v", private)
	}
}

func incrementalPage(t *testing.T, path string, opts IncrementalOptions) IncrementalExport {
	t.Helper()
	page, err := ExportIncremental(t.Context(), path, opts)
	if err != nil {
		t.Fatal(err)
	}
	return page
}
