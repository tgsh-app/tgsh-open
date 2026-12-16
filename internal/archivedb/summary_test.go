package archivedb

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
)

func TestArchiveSummaryLocalAndOwner(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.sqlite")
	window := Window{From: "2026-01-01", To: "2026-01-02", Timezone: "UTC"}
	day := window
	day.To = day.From
	gotdJSON := writeFixture(t, filepath.Join(dir, "gotd.json"), `{
		"channel":"PRIVATE_CHANNEL_SENTINEL","channel_id":9007199254740993,"messages":[
		{"id":42,"date":1767225601,"text":"BODY_SENTINEL","media":"document","file_status":"missing"},
		{"id":43,"date":1767225601,"text":"BODY_SENTINEL","media":"document","file":"a.bin"},
		{"id":44,"date":1767225601,"text":"BODY_SENTINEL","media":"document"},
		{"id":45,"date":1767225601,"text":"BODY_SENTINEL","media":"document","file":"PATH_SENTINEL.bin"},
		{"id":46,"date":1767225601,"text":"BODY_SENTINEL","media":"unsupported","unsupported_type":"messageMediaDice"},
		{"id":47,"date":1767225601,"text":"BODY_SENTINEL"},
		{"id":48,"date":1767225601,"text":"BODY_SENTINEL","media":"photo","file":"empty.bin"}
	]}`)
	desktopJSON := writeFixture(t, filepath.Join(dir, "desktop.json"), `{
		"name":"PRIVATE_CHANNEL_SENTINEL","type":"public_channel","id":9007199254740993,"messages":[
		{"id":42,"type":"message","date_unixtime":"1767225601","text":"EDIT_SENTINEL","file":"a.bin","file_name":"NAME_SENTINEL"},
		{"id":43,"type":"message","date_unixtime":"1767225602","text":"EDIT_SENTINEL","file":"a.bin"}
	]}`)
	variantJSON := writeFixture(t, filepath.Join(dir, "variant.json"), `{
		"channel":"PRIVATE_CHANNEL_SENTINEL","channel_id":9007199254740993,"messages":[
		{"id":42,"date":1767225603,"text":"VERSION_SENTINEL","media":"document","file":"c.bin"}
	]}`)
	payloads := [][]byte{[]byte("FIRST_PAYLOAD_SENTINEL"), {}, []byte("SECOND_PAYLOAD_SENTINEL")}
	for i, name := range []string{"a.bin", "empty.bin", "c.bin"} {
		writeFixture(t, filepath.Join(dir, name), string(payloads[i]))
	}
	for replay := range 2 { // Replays must not multiply posts, observations or bytes.
		for _, input := range []struct{ source, file string }{{gotd, gotdJSON}, {desktop, desktopJSON}, {gotd, variantJSON}} {
			opts := ImportOptions{}
			if input.source == desktop {
				opts = ImportOptions{Account: "ACCOUNT_SENTINEL", Window: day, ConfirmComplete: true}
			}
			if _, err := ImportWithOptions(ctx, path, input.source, input.file, opts); err != nil {
				t.Fatal(err)
			}
			if replay == 0 && input.source == desktop {
				var fallback bytes.Buffer
				if err := Extract(ctx, path, 9007199254740993, 42, &fallback); err != nil ||
					sha256.Sum256(fallback.Bytes()) != sha256.Sum256(payloads[0]) {
					t.Fatalf("extract bytes from second source: %x, %v", fallback.Bytes(), err)
				}
			}
		}
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	opts := CoverageOptions{ChannelID: 9007199254740993, Window: window}
	now := time.Date(2026, 1, 4, 0, 0, 0, 0, time.UTC).Unix()
	r, err := coverageSummaryAt(ctx, path, opts, now)
	if err != nil {
		t.Fatal(err)
	}
	want := SummaryCounts{Messages: 7, Observations: 10, StoredObservations: 5, Omitted: 1, Missing: 2,
		Unsupported: 1, NoFile: 1, AvailableMessages: 3, AvailableVariants: 4, AvailableFiles: 3,
		AvailableBytes: int64(len(payloads[0]) + len(payloads[2]))}
	if r.Format != "tgsh-open.archive-summary" || r.Version != 1 || r.Peer.ID != "9007199254740993" ||
		r.Peer.Type != "channel" || r.Local.PeerStatus != "present" || r.Local.Counts != want ||
		r.Coverage.Scope != "archive" || r.Coverage.OwnerID != nil || r.Coverage.NetworkAccess != "unknown" ||
		r.Local.ImportedDays[0].Status != "confirmed" || r.Local.ImportedDays[1].Status != "need_check" ||
		r.Coverage.Days[0].Status != "confirmed" || r.Coverage.NetworkDays[0].Status != "need_check" ||
		r.Local.ImportRecords.UnknownInterval != 1 {
		t.Fatalf("summary = %+v", r)
	}
	encoded, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte("SENTINEL")) || bytes.Contains(encoded, []byte(".bin")) || bytes.Contains(encoded, []byte("messageMediaDice")) {
		t.Fatalf("summary leaked content: %s", encoded)
	}
	// Byte availability is separate from the missing observation of post 42.
	var extracted bytes.Buffer
	if err := Extract(ctx, path, opts.ChannelID, 42, &extracted); err != nil {
		t.Fatal(err)
	}
	// The default extractor prefers gotd's stored variant; compare independently.
	if sha256.Sum256(extracted.Bytes()) != sha256.Sum256(payloads[2]) {
		t.Fatalf("default extraction SHA-256 = %x", sha256.Sum256(extracted.Bytes()))
	}
	// Post 43 has identical bytes in both sources: one file, one variant.
	for _, fixture := range []struct {
		message int64
		payload []byte
	}{{43, payloads[0]}, {48, payloads[1]}} {
		var out bytes.Buffer
		if err := Extract(ctx, path, opts.ChannelID, fixture.message, &out); err != nil ||
			sha256.Sum256(out.Bytes()) != sha256.Sum256(fixture.payload) || !bytes.Equal(out.Bytes(), fixture.payload) {
			t.Fatalf("extract %d SHA-256: %x, %v", fixture.message, sha256.Sum256(out.Bytes()), err)
		}
	}
	for i, f := range r.Local.AvailableFiles {
		if i > 0 && r.Local.AvailableFiles[i-1].SHA256 >= f.SHA256 {
			t.Fatal("files are not sorted by SHA-256")
		}
		found := false
		for _, payload := range payloads {
			if f.SHA256 == fmt.Sprintf("%x", sha256.Sum256(payload)) {
				found = true
				if f.Bytes != int64(len(payload)) {
					t.Fatalf("file length = %+v", f)
				}
			}
		}
		if !found {
			t.Fatalf("unexpected file hash: %+v", f)
		}
		if f.SHA256 == fmt.Sprintf("%x", sha256.Sum256(payloads[0])) && (f.Messages != 2 || f.Observations != 3) {
			t.Fatalf("identical file multiplied: %+v", f)
		}
	}
	opts.CoverageScope = CoverageScope{Account: "ACCOUNT_SENTINEL", OwnerID: 9007199254740995}
	owner, err := coverageSummaryAt(ctx, path, opts, now)
	if err != nil || owner.Coverage.Scope != "account_owner" || owner.Coverage.OwnerID == nil ||
		*owner.Coverage.OwnerID != "9007199254740995" || owner.Coverage.Days[0].Status != "need_check" ||
		owner.Coverage.Records.Total != 0 || !reflect.DeepEqual(owner.Local, r.Local) {
		t.Fatalf("import attributed to owner: %+v, %v", owner, err)
	}
	repeated, err := coverageSummaryAt(ctx, path, opts, now)
	if err != nil || !reflect.DeepEqual(repeated, owner) {
		t.Fatalf("unstable summary: %+v, %v", repeated, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("summary/extraction changed database: %v", err)
	}
}

func TestArchiveSummaryCoverageWindows(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "archive.sqlite")
	window := Window{From: "2026-01-01", To: "2026-01-04", Timezone: "UTC"}
	dates, err := window.parse()
	if err != nil {
		t.Fatal(err)
	}
	start := dates.Bounds().Start
	const day = int64(24 * 60 * 60)
	now := start + 2*day + day/2
	opts := CoverageOptions{ChannelID: 725, Window: window, CoverageScope: CoverageScope{Account: "sample", OwnerID: 101}}
	if err := importTransaction(ctx, path, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO channels(id) VALUES (725)"); err != nil {
			return err
		}
		for i, fixture := range []struct {
			from, to, started int64
			outcome           string
			scope             CoverageScope
		}{
			{0, day, 4 * day, "empty", opts.CoverageScope},
			{day, 2 * day, day + day/2, "complete", opts.CoverageScope},
			{2 * day, 4 * day, 2*day + day/2, "empty", opts.CoverageScope},
			{day, 2 * day, 4 * day, "failed", opts.CoverageScope},
			{day, 2 * day, 4 * day, "cancelled", opts.CoverageScope},
			{2 * day, 3 * day, 2*day + day/2, "running", opts.CoverageScope},
			// These cannot complete the selected owner's half-covered day.
			{day, 2 * day, 4 * day, "empty", CoverageScope{Account: "other", OwnerID: 101}},
			{day, 2 * day, 4 * day, "empty", CoverageScope{Account: "sample", OwnerID: 202}},
		} {
			o := CoverageObservation{ID: fmt.Sprint(i), ChannelID: 725, Source: gotd, Origin: "live", RangeOrigin: "request",
				Window: window, CoverageScope: fixture.scope, Outcome: fixture.outcome, StartedAt: start + fixture.started,
				Interval: &archivecalendar.Interval{Start: start + fixture.from, End: start + fixture.to}}
			if err := writeCoverage(ctx, tx, o); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r, err := coverageSummaryAt(ctx, path, opts, now)
	if err != nil {
		t.Fatal(err)
	}
	wantStatuses := []string{"confirmed", "partial", "partial", "need_check"}
	wantWindows := []string{"closed", "closed", "open", "future"}
	for i, d := range r.Coverage.Days {
		if d.Status != wantStatuses[i] || d.WindowState != wantWindows[i] || !d.Recorded ||
			r.Coverage.NetworkDays[i] != d || r.Local.ImportedDays[i].Status != "need_check" {
			t.Fatalf("day %d: %+v", i, d)
		}
	}
	if r.Coverage.Records != (SummaryRecords{Total: 6, Empty: 2, Complete: 1, Failed: 1, Cancelled: 1, Running: 1}) ||
		r.Local.Counts.Messages != 0 {
		t.Fatalf("records/rows conflated: %+v", r)
	}
	opts.Account = "unseen"
	other, err := coverageSummaryAt(ctx, path, opts, now)
	if err != nil || other.Coverage.Records.Total != 0 || other.Coverage.Days[0].Status != "need_check" ||
		other.Local.PeerStatus != "present" || other.Coverage.NetworkAccess != "unknown" {
		t.Fatalf("account not selected exactly: %+v, %v", other, err)
	}
}

func TestArchiveSummaryLegacyReadOnly(t *testing.T) {
	for version := int64(1); version <= schemaVersion; version++ {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "archive.sqlite")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			schema := legacySchema
			if version >= 2 {
				schema += coverageSchema
			}
			if version >= mediaVersion {
				schema += mediaSchema
			}
			if version >= dialogVersion {
				schema = dialogSchema
			}
			if version >= incrementalVersion {
				schema += incrementalSchema
			}
			if version >= manifestVersion {
				schema += manifestSchema
			}
			if _, err := db.Exec(schema + fmt.Sprintf("PRAGMA application_id = %d; PRAGMA user_version = %d;", applicationID, version) + `
				INSERT INTO channels VALUES (725);
				INSERT INTO channel_sources VALUES (725, 'desktop', 'NAME_SENTINEL', '', '', '');
				INSERT INTO message_observations
				(channel_id, message_id, source, digest, date, text, media, file_status, file_path, original_name, mime_type)
				VALUES (725, 1, 'desktop', 'fixture', 1767225600, 'BODY_SENTINEL', 'document', 'omitted', '', '', '');`); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			opts := CoverageOptions{ChannelID: 725, Window: Window{From: "2026-01-01", To: "2026-01-01", Timezone: "UTC"}}
			r, err := coverageSummaryAt(t.Context(), path, opts, 1767398400)
			if err != nil || r.Local.Counts.Messages != 1 || r.Local.Counts.Omitted != 1 ||
				r.Coverage.Days[0].Status != "need_check" || r.Local.AvailableFiles == nil {
				t.Fatalf("legacy summary: %+v, %v", r, err)
			}
			if version == 1 && (r.Local.ImportRecords.UnknownInterval != 1 || r.Local.ImportedDays[0].Recorded) {
				t.Fatalf("legacy unknown range inferred: %+v", r)
			}
			opts.ChannelID = 726
			absent, err := coverageSummaryAt(t.Context(), path, opts, 1767398400)
			if err != nil || absent.Local.PeerStatus != "absent" || absent.Coverage.NetworkAccess != "unknown" || absent.Local.Counts != (SummaryCounts{}) {
				t.Fatalf("local absence inferred network denial: %+v, %v", absent, err)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("legacy summary changed schema/data: %v", err)
			}
		})
	}
}

func TestArchiveSummaryExactExtractionSHA256(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.sqlite")
	input := writeFixture(t, filepath.Join(dir, "export.json"), `{"channel":"fictional","channel_id":725,"messages":[
		{"id":42,"date":1767225600,"text":"BODY_SENTINEL","media":"document","file":"payload.bin"}]}`)
	payload := []byte{0, 1, 2, 255}
	writeFixture(t, filepath.Join(dir, "payload.bin"), string(payload))
	if _, err := Import(ctx, path, gotd, input); err != nil {
		t.Fatal(err)
	}
	window := Window{From: "2026-01-01", To: "2026-01-01", Timezone: "UTC"}
	page, err := Export(ctx, path, 725, window)
	if err != nil || len(page.Observations) != 1 {
		t.Fatalf("exact keys: %+v, %v", page, err)
	}
	opts := CoverageOptions{ChannelID: 725, Window: window}
	r, err := coverageSummaryAt(ctx, path, opts, 1767398400)
	if err != nil || len(r.Local.AvailableFiles) != 1 {
		t.Fatalf("summary files: %+v, %v", r, err)
	}
	var out bytes.Buffer
	if err := ExtractObservation(ctx, path, page.Observations[0].Key, &out); err != nil ||
		fmt.Sprintf("%x", sha256.Sum256(out.Bytes())) != r.Local.AvailableFiles[0].SHA256 || !bytes.Equal(out.Bytes(), payload) {
		t.Fatalf("exact extraction: %x, %v", out.Bytes(), err)
	}
	// Summary reports structural presence only. Exact extraction checks content
	// integrity before writing any bytes, including when a blob is corrupted.
	if err := transaction(ctx, path, "rw", false, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE blobs SET data = X'00'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := ExtractObservation(ctx, path, page.Observations[0].Key, &out); err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") || out.Len() != 0 {
		t.Fatalf("corrupt exact extraction: %x, %v", out.Bytes(), err)
	}
	// Simulate damaged referential integrity; do not silently count unavailable
	// bytes merely because an observation still says stored.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`DELETE FROM blobs`); err != nil {
		t.Fatal(err)
	}
	r, err = coverageSummaryAt(ctx, path, opts, 1767398400)
	if err != nil || r.Local.Counts.StoredObservations != 1 || r.Local.Counts.MissingBlob != 1 || r.Local.Counts.AvailableFiles != 0 {
		t.Fatalf("missing blob counted as available: %+v, %v", r, err)
	}
}

func TestArchiveSummaryCalendarAndScopeBoundaries(t *testing.T) {
	for _, fixture := range []struct {
		window Window
		hours  int64
	}{
		{Window{From: "2026-03-08", To: "2026-03-08", Timezone: "America/New_York"}, 23},
		{Window{From: "2026-11-01", To: "2026-11-01", Timezone: "America/New_York"}, 25},
		{Window{From: "2011-12-29", To: "2011-12-31", Timezone: "Pacific/Apia"}, 48},
	} {
		dates, err := fixture.window.parse()
		if err != nil {
			t.Fatal(err)
		}
		bounds := dates.Bounds()
		if bounds.End-bounds.Start != fixture.hours*3600 {
			t.Fatalf("unexpected fixture bounds: %+v", bounds)
		}
		o := CoverageObservation{Source: desktop, Origin: "import", Outcome: "complete", Interval: &bounds,
			CoverageScope: CoverageScope{Account: "sample"}}
		days, err := summaryDays(t.Context(), CoverageOptions{Window: fixture.window}, dates, []CoverageObservation{o}, bounds.End+1)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range days {
			if d.Date == "2011-12-30" {
				if d.Status != "skipped" || d.WindowState != "skipped" || d.Recorded {
					t.Fatalf("skipped date: %+v", d)
				}
			} else if d.Status != "confirmed" || d.WindowState != "closed" || !d.Recorded {
				t.Fatalf("calendar day: %+v", d)
			}
		}
	}
	window := Window{From: "2026-01-01", To: "2026-01-01", Timezone: "UTC"}
	dates, err := window.parse()
	if err != nil {
		t.Fatal(err)
	}
	bounds := dates.Bounds()
	middle := bounds.Start + (bounds.End-bounds.Start)/2
	observations := []CoverageObservation{
		{Source: gotd, Origin: "live", Outcome: "complete", StartedAt: bounds.End,
			CoverageScope: CoverageScope{Account: "sample", OwnerID: 101},
			Interval:      &archivecalendar.Interval{Start: bounds.Start, End: middle}},
		{Source: gotd, Origin: "live", Outcome: "complete", StartedAt: bounds.End,
			CoverageScope: CoverageScope{Account: "sample", OwnerID: 202},
			Interval:      &archivecalendar.Interval{Start: middle, End: bounds.End}},
	}
	days, err := summaryDays(t.Context(), CoverageOptions{Window: window}, dates, observations, bounds.End+1)
	if err != nil || len(days) != 1 || days[0].Status != "partial" {
		t.Fatalf("independent owners stitched together: %+v, %v", days, err)
	}
	// An import attestation cannot close today's still-open window either.
	observations = []CoverageObservation{{Source: desktop, Origin: "import", Outcome: "complete",
		CoverageScope: CoverageScope{Account: "sample"}, Interval: &bounds}}
	days, err = summaryDays(t.Context(), CoverageOptions{Window: window}, dates, observations, middle)
	if err != nil || len(days) != 1 || days[0].Status != "partial" || days[0].WindowState != "open" {
		t.Fatalf("unfinished import window counted complete: %+v, %v", days, err)
	}
	observations[0].Outcome = "saved"
	days, err = summaryDays(t.Context(), CoverageOptions{Window: window}, dates, observations, bounds.End+1)
	if err != nil || len(days) != 1 || days[0].Status != "need_check" || !days[0].Recorded {
		t.Fatalf("saved import counted complete: %+v, %v", days, err)
	}
}

func TestArchiveSummaryObservationDateBounds(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.sqlite")
	window := Window{From: "2026-03-08", To: "2026-03-08", Timezone: "America/New_York"}
	dates, err := window.parse()
	if err != nil {
		t.Fatal(err)
	}
	bounds := dates.Bounds()
	writeFixture(t, filepath.Join(dir, "payload.bin"), "OUTSIDE_WINDOW_PAYLOAD")
	for i, input := range []string{
		fmt.Sprintf(`{"channel":"fictional","channel_id":725,"messages":[
			{"id":42,"date":%d,"text":"outside version","media":"document","file":"payload.bin"},
			{"id":43,"date":%d,"text":"before window","media":"document","file":"payload.bin"},
			{"id":45,"date":%d,"text":"end excluded"}]}`, bounds.End, bounds.Start-1, bounds.End),
		fmt.Sprintf(`{"channel":"fictional","channel_id":725,"messages":[
			{"id":42,"date":%d,"text":"inside version","media":"document","file_status":"missing"},
			{"id":44,"date":%d,"text":"last second"},
			{"id":46,"date":%d,"text":"first second"}]}`, bounds.Start, bounds.End-1, bounds.Start),
		fmt.Sprintf(`{"channel":"other","channel_id":726,"messages":[
			{"id":46,"date":%d,"text":"other channel","media":"document","file":"payload.bin"}]}`, bounds.Start),
	} {
		file := writeFixture(t, filepath.Join(dir, fmt.Sprintf("export%d.json", i)), input)
		if _, err := Import(ctx, path, gotd, file); err != nil {
			t.Fatal(err)
		}
	}
	r, err := coverageSummaryAt(ctx, path, CoverageOptions{ChannelID: 725, Window: window}, bounds.End+1)
	want := SummaryCounts{Messages: 3, Observations: 3, Missing: 1, NoFile: 2}
	if err != nil || r.Local.Counts != want || len(r.Local.AvailableFiles) != 0 || r.End-r.Start != 23*3600 {
		t.Fatalf("observation dates leaked outside local day: %+v, %v", r, err)
	}
}
