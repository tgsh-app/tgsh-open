package archivedb

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
)

const legacySchema = `CREATE TABLE channels (id INTEGER PRIMARY KEY CHECK (id > 0)) STRICT;` + archiveTables

func TestUpdateCoverageRejectsBasicChatConflictEvenOnCoveredDay(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "archive.sqlite")
	scope := CoverageOptions{ChannelID: -725, CoverageScope: CoverageScope{Account: "sample", OwnerID: 101},
		Window: Window{From: "2026-01-01", To: "2026-01-01", Timezone: "UTC"}}
	older := Window{From: "2025-12-31", To: "2025-12-31", Timezone: "UTC"}
	err := importTransaction(ctx, path, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO channels(id) VALUES (?)", scope.ChannelID); err != nil {
			return err
		}
		// Model an archive with conflicting evidence predating the ownership
		// guard. The other owner's row is outside the requested window.
		for i, window := range []Window{scope.Window, older} {
			dates, err := window.parse()
			if err != nil {
				return err
			}
			bounds := dates.Bounds()
			o := CoverageObservation{ID: fmt.Sprint(i), ChannelID: scope.ChannelID, Source: gotd, Origin: "live",
				RangeOrigin: "request", CoverageScope: scope.CoverageScope, Window: window, Interval: &bounds,
				Outcome: "empty", StartedAt: bounds.End}
			o.OwnerID += int64(i)
			if err := writeCoverage(ctx, tx, o); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	plain, err := Coverage(ctx, path, scope)
	if err != nil || len(plain.Days) != 1 || plain.Days[0].Status != "confirmed" {
		t.Fatalf("ordinary coverage = %+v, %v", plain, err)
	}
	if _, err := UpdateCoverage(ctx, path, scope); !errors.Is(err, ErrBasicChatOwnerConflict) {
		t.Fatalf("update coverage error = %v", err)
	}
	byPeer, err := FolderCoverageDays(ctx, path, scope.CoverageScope, scope.Window, []int64{-725, 725})
	if err != nil || !byPeer[-725].BasicChatConflict || len(byPeer[-725].Days) != 0 ||
		byPeer[725].BasicChatConflict || len(byPeer[725].Days) != 1 || byPeer[725].Days[0].Status != "need_check" {
		t.Fatalf("folder coverage = %+v, %v", byPeer, err)
	}
}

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
		a, err := BeginFetchAt(ctx, path, scope, time.Date(2026, 4, 17, 0, 0, 0, 0, time.UTC))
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

func TestLegacyLiveCoverageStopsAtAttemptStart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "archive.sqlite")
	window := Window{From: "2026-03-07", To: "2026-03-09", Timezone: "America/New_York"}
	scope := CoverageScope{Account: "sample", OwnerID: 101}
	started := time.Date(2026, 3, 9, 3, 0, 0, 0, time.UTC).Unix()
	finished := time.Date(2026, 3, 9, 5, 0, 0, 0, time.UTC).Unix()
	if err := importTransaction(ctx, path, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO channels(id) VALUES (741)"); err != nil {
			return err
		}
		future := window
		future.From = future.To
		for i, w := range []Window{window, future} {
			dates, err := w.parse()
			if err != nil {
				return err
			}
			bounds := dates.Bounds() // Old archives recorded the entire request as covered.
			if err := writeCoverage(ctx, tx, CoverageObservation{
				ID: fmt.Sprint(i), ChannelID: 741, Source: gotd, CoverageScope: scope,
				Origin: "live", RangeOrigin: "request", Window: w, Interval: &bounds,
				Outcome: "empty", StartedAt: started, FinishedAt: finished,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	opts := CoverageOptions{ChannelID: 741, Window: window}
	report, err := Coverage(ctx, path, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Days) != 3 || report.Days[0].Status != "confirmed" ||
		report.Days[1].Status != "need_check" || report.Days[2].Status != "need_check" ||
		report.Days[1].End-report.Days[1].Start != 23*3600 {
		t.Fatalf("local days = %+v", report.Days)
	}
	proven := archivecalendar.Interval{Start: report.Days[0].Start, End: started}
	gap := archivecalendar.Interval{Start: started, End: report.Days[2].End}
	if len(report.Scopes) != 1 || !slices.Equal(report.Scopes[0].ConfirmedIntervals, []archivecalendar.Interval{proven}) ||
		!slices.Equal(report.Scopes[0].Gaps, []archivecalendar.Interval{gap}) {
		t.Fatalf("coverage scopes = %+v", report.Scopes)
	}
	if len(report.Observations) != 2 || report.Observations[0].Window != window ||
		report.Observations[0].Interval == nil || *report.Observations[0].Interval != proven ||
		report.Observations[1].From != window.To || report.Observations[1].Interval != nil {
		t.Fatalf("coverage observations = %+v", report.Observations)
	}
	exported, err := Export(ctx, path, opts.ChannelID, window)
	if err != nil || !reflect.DeepEqual(exported.Coverage, report) {
		t.Fatalf("exported coverage = %+v, %v", exported.Coverage, err)
	}

	opts.Window = Window{From: "2026-03-08", To: "2026-03-09", Timezone: "UTC"}
	utc, err := Coverage(ctx, path, opts)
	if err != nil || len(utc.Days) != 2 || utc.Days[0].Status != "confirmed" || utc.Days[1].Status != "need_check" {
		t.Fatalf("same evidence in UTC = %+v, %v", utc.Days, err)
	}
}
