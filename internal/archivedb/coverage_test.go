package archivedb

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

const legacySchema = `CREATE TABLE channels (id INTEGER PRIMARY KEY CHECK (id > 0)) STRICT;` + archiveTables

func TestLegacyCoverageMigration(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "v1.sqlite")
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, err = conn.Exec(legacySchema + fmt.Sprintf("PRAGMA application_id = %d; PRAGMA user_version = 1;", applicationID) + `
		INSERT INTO channels VALUES (741);
		INSERT INTO channel_sources VALUES
		    (741, 'gotd', 'example', '2026-04-14', '2026-04-14', 'Asia/Novosibirsk'),
		    (741, 'desktop', 'Example', '', '', '');
		INSERT INTO blobs VALUES ('fixture-digest', X'F00D');
		INSERT INTO message_observations VALUES
		    (741, 1, 'gotd', 'fixture-observation', 1776142800, 'Fixture body', 'document', 'stored',
		     'files/path.bin', 'Fixture file.bin', '', 2, NULL, NULL, 'fixture-digest');`)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	opts := CoverageOptions{ChannelID: 741, CoverageScope: CoverageScope{Account: "sample"},
		Window: Window{From: "2026-04-13", To: "2026-04-15", Timezone: "Asia/Novosibirsk"}}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	initial, err := Coverage(ctx, path, opts)
	if err != nil || len(initial.Unattributed) != 2 || len(initial.Observations) != 0 ||
		len(initial.Days) != 3 || initial.Days[1].Status != "need_check" {
		t.Fatalf("v1 coverage = %+v, %v", initial, err)
	}
	for _, o := range initial.Unattributed {
		if o.Origin != "legacy" || o.Account != "" || o.OwnerID != 0 || o.Outcome != "saved" {
			t.Fatalf("wrong legacy attribution: %+v", o)
		}
		if o.Source == gotd && (o.RangeOrigin != "legacy_metadata" || o.Interval == nil) {
			t.Fatalf("v1 gotd range was lost: %+v", o)
		}
		if o.Source == desktop && (o.RangeOrigin != "unknown" || o.Interval != nil) {
			t.Fatalf("v1 Desktop range was inferred: %+v", o)
		}
	}
	checkContents := func() {
		t.Helper()
		for _, query := range []string{"fixture body", "fixture file.bin"} {
			hits, err := Search(ctx, path, SearchOptions{Query: query, Limit: DefaultSearchLimit})
			if err != nil || len(hits.Matches) != 1 || !hits.Matches[0].Extractable {
				t.Fatalf("archive search after schema read/write = %+v, %v", hits, err)
			}
		}
		thread, err := Context(ctx, path, 741, 1, 0, 0)
		if err != nil || thread.Target.Text != "Fixture body" {
			t.Fatalf("archive context = %+v, %v", thread, err)
		}
		var b bytes.Buffer
		if err := Extract(ctx, path, 741, 1, &b); err != nil || !bytes.Equal(b.Bytes(), []byte{0xf0, 0x0d}) {
			t.Fatalf("archive blob = %x, %v", b.Bytes(), err)
		}
	}
	checkContents()
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	invalid := writeFixture(t, filepath.Join(dir, "invalid.json"),
		`{"channel":"example","channel_id":741,"messages":[{"id":2,"date":123,"text":"Staged"},{}]}`)
	if _, err := Import(ctx, path, gotd, invalid); err == nil {
		t.Fatal("invalid import accepted")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("reading or failing an import changed v1 archive bytes: %v", err)
	}
	other := writeFixture(t, filepath.Join(dir, "other.json"),
		`{"channel":"other","channel_id":742,"messages":[]}`)
	if _, err := Import(ctx, path, gotd, other); err != nil {
		t.Fatal(err)
	}
	migrated, err := Coverage(ctx, path, opts)
	if err != nil || !reflect.DeepEqual(initial, migrated) {
		t.Fatalf("migration changed legacy evidence: %+v, %v", migrated, err)
	}
	checkContents()
	db, err := openDB(path, "ro", false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if version, err := readSchemaVersion(ctx, db); err != nil || version != schemaVersion {
		t.Fatalf("schema version = %d, %v, want %d", version, err, schemaVersion)
	}
	var messages, blobs int
	err = db.QueryRow(`SELECT (SELECT count(*) FROM message_observations), (SELECT count(*) FROM blobs)`).Scan(&messages, &blobs)
	if err != nil || messages != 1 || blobs != 1 {
		t.Fatalf("migrated archive contains %d observations and %d blobs: %v", messages, blobs, err)
	}
}

func TestImportCoverageAttribution(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.sqlite")
	gotdJSON := writeFixture(t, filepath.Join(dir, "export.json"),
		`{"channel":"example","channel_id":741,"from":"2026-04-14","to":"2026-04-14","timezone":"Asia/Novosibirsk","messages":[]}`)
	desktopJSON := writeFixture(t, filepath.Join(dir, "result.json"),
		`{"name":"Example","type":"public_channel","id":741,"messages":[
		    {"id":1,"type":"message","date_unixtime":"1776142800","text":"fixture body","file":"file.bin"}]}`)
	writeFixture(t, filepath.Join(dir, "file.bin"), "BLOB")
	opts := CoverageOptions{ChannelID: 741, CoverageScope: CoverageScope{Account: "sample"},
		Window: Window{From: "2026-04-13", To: "2026-04-15", Timezone: "Asia/Novosibirsk"}}
	day := Window{From: "2026-04-14", To: "2026-04-14", Timezone: opts.Timezone}

	for _, test := range []struct {
		source, file string
		opts         ImportOptions
	}{
		{gotd, gotdJSON, ImportOptions{}},
		{desktop, desktopJSON, ImportOptions{}},
		{desktop, desktopJSON, ImportOptions{Account: opts.Account}},
		{desktop, desktopJSON, ImportOptions{Account: opts.Account, Window: day}},
	} {
		if _, err := ImportWithOptions(ctx, path, test.source, test.file, test.opts); err != nil {
			t.Fatal(err)
		}
	}
	before, err := Coverage(ctx, path, opts)
	if err != nil || len(before.Unattributed) != 2 || len(before.Observations) != 2 || before.Days[1].Status != "need_check" {
		t.Fatalf("coverage before attestation = %+v, %v", before, err)
	}
	for _, o := range before.Unattributed {
		if o.Outcome != "saved" || (o.Source == gotd && (o.RangeOrigin != "export_header" || o.Interval == nil)) ||
			(o.Source == desktop && (o.RangeOrigin != "unknown" || o.Interval != nil)) {
			t.Fatalf("unexpected saved import range: %+v", o)
		}
	}
	for _, incomplete := range []ImportOptions{
		{Account: opts.Account, ConfirmComplete: true},
		{Window: day, ConfirmComplete: true},
		{Account: opts.Account, Window: Window{From: day.From}},
		{Account: opts.Account, ConfirmComplete: true, Window: Window{From: opts.To, To: opts.To, Timezone: opts.Timezone}},
	} {
		if _, err := ImportWithOptions(ctx, path, desktop, desktopJSON, incomplete); err == nil {
			t.Fatalf("invalid attestation accepted: %+v", incomplete)
		}
	}
	for range 2 {
		r, err := ImportWithOptions(ctx, path, desktop, desktopJSON, ImportOptions{
			Account: opts.Account, Window: day, ConfirmComplete: true,
		})
		if err != nil || r.Messages != 1 || r.StoredFiles != 1 {
			t.Fatalf("attested import = %+v, %v", r, err)
		}
	}
	after, err := Coverage(ctx, path, opts)
	if err != nil || len(after.Observations) != 3 || len(after.Scopes) != 1 ||
		len(after.Scopes[0].Gaps) != 2 || after.Days[0].Status != "need_check" ||
		after.Days[1].Status != "confirmed" || after.Days[2].Status != "need_check" ||
		!reflect.DeepEqual(after.Days[1].ConfirmedBy, []CoverageScope{{Account: opts.Account}}) {
		t.Fatalf("coverage after attestation = %+v, %v", after, err)
	}
	for _, o := range after.Observations {
		if o.Outcome == "complete" && (o.Source != desktop || o.RangeOrigin != "declared" ||
			o.OwnerID != 0 || o.Origin != "import") {
			t.Fatalf("unexpected attestation: %+v", o)
		}
	}
	opts.OwnerID = 101
	verified, err := Coverage(ctx, path, opts)
	if err != nil || verified.Days[1].Status != "need_check" || len(verified.Observations) != 0 || len(verified.Unattributed) != 2 {
		t.Fatalf("import treated as verified owner evidence: %+v, %v", verified, err)
	}
}

func TestCoverageUnionSeparatesAccountsAndOwners(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.sqlite")
	const date = "2026-04-14"
	opts := CoverageOptions{ChannelID: 741, Window: Window{From: date, To: date, Timezone: "UTC"}}
	left := Window{From: date, To: date, Timezone: "Pacific/Kiritimati"}
	right := Window{From: date, To: date, Timezone: "Pacific/Honolulu"}
	add := func(account string, owner int64, window Window) {
		t.Helper()
		scope := opts
		scope.CoverageScope, scope.Window = CoverageScope{Account: account, OwnerID: owner}, window
		a, err := BeginFetch(ctx, path, scope)
		if err != nil {
			t.Fatal(err)
		}
		buf, err := json.Marshal(struct {
			Channel   string `json:"channel"`
			ChannelID int64  `json:"channel_id"`
			Window
			Messages []int `json:"messages"`
		}{"example", scope.ChannelID, window, []int{}})
		if err != nil {
			t.Fatal(err)
		}
		f := writeFixture(t, filepath.Join(dir, "export.json"), string(buf))
		if _, err := a.Publish(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	add("sample", 101, left)
	add("sample", 202, right)
	add("other", 101, right)
	attested := writeFixture(t, filepath.Join(dir, "result.json"), `{"name":"Example","type":"public_channel","id":741,"messages":[]}`)
	if _, err := ImportWithOptions(ctx, path, desktop, attested, ImportOptions{
		Account: "sample", Window: right, ConfirmComplete: true,
	}); err != nil {
		t.Fatal(err)
	}
	report, err := Coverage(ctx, path, opts)
	if err != nil || len(report.Scopes) != 4 || report.Days[0].Status != "need_check" {
		t.Fatalf("partial coverage across scopes counted as complete: %+v, %v", report, err)
	}
	owner := CoverageScope{Account: "sample", OwnerID: 101}
	opts.CoverageScope = owner
	report, err = Coverage(ctx, path, opts)
	if err != nil || len(report.Scopes) != 1 || len(report.Scopes[0].Gaps) != 1 ||
		report.Scopes[0].Gaps[0].End-report.Scopes[0].Gaps[0].Start != 14*3600 ||
		len(report.Observations) != 1 {
		t.Fatalf("expected a 14-hour gap for %v: %+v, %v", owner, report, err)
	}

	add(owner.Account, owner.OwnerID, right) // Exactly adjacent in UTC.
	add(owner.Account, owner.OwnerID, right) // Exact replay.
	add(owner.Account, owner.OwnerID, Window{From: date, To: "2026-04-15", Timezone: "Pacific/Kiritimati"})
	report, err = Coverage(ctx, path, opts)
	if err != nil || len(report.Observations) != 4 || len(report.Scopes) != 1 ||
		len(report.Scopes[0].ConfirmedIntervals) != 1 || len(report.Scopes[0].Gaps) != 0 ||
		report.Days[0].Status != "confirmed" || !reflect.DeepEqual(report.Days[0].ConfirmedBy, []CoverageScope{owner}) {
		t.Fatalf("coverage union with adjacency, replay, and overlap: %+v, %v", report, err)
	}
}

func TestCoverageCalendarDays(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.sqlite")
	input := writeFixture(t, filepath.Join(dir, "result.json"), `{"name":"Example","type":"public_channel","id":741,"messages":[]}`)
	for _, day := range []struct {
		date string
		h    int64
	}{{"2026-03-08", 23}, {"2026-11-01", 25}} {
		window := Window{From: day.date, To: day.date, Timezone: "America/New_York"}
		const account = "sample"
		if _, err := ImportWithOptions(t.Context(), path, desktop, input, ImportOptions{
			Account: account, Window: window, ConfirmComplete: true,
		}); err != nil {
			t.Fatal(err)
		}
		report, err := Coverage(t.Context(), path, CoverageOptions{
			ChannelID: 741, CoverageScope: CoverageScope{Account: account}, Window: window,
		})
		if err != nil || len(report.Observations) != 1 || report.Observations[0].Outcome != "empty" ||
			report.Days[0].Status != "confirmed" || time.Duration(report.Days[0].End-report.Days[0].Start)*time.Second != time.Duration(day.h)*time.Hour {
			t.Fatalf("coverage on a %d-hour day: %+v, %v", day.h, report, err)
		}
	}
	report, err := Coverage(t.Context(), path, CoverageOptions{ChannelID: 741,
		Window: Window{From: "2011-12-29", To: "2011-12-31", Timezone: "Pacific/Apia"}})
	if err != nil || len(report.Days) != 3 || report.Days[1].Status != "skipped" || report.Days[1].Start != report.Days[1].End {
		t.Fatalf("skipped civil date: %+v, %v", report, err)
	}
}
