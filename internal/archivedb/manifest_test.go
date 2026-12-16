package archivedb

import (
	"bytes"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestManifestMigrationPreservesFeed(t *testing.T) {
	ctx := t.Context()
	path, opts := planFileArchive(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(dialogSchema + incrementalSchema + fmt.Sprintf(
		"PRAGMA application_id=%d; PRAGMA user_version=6;", applicationID)); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	dates, err := opts.Window.parse()
	if err != nil {
		t.Fatal(err)
	}
	b := dates.Bounds()
	pass := CoverageObservation{ID: "prior", Source: gotd, ChannelID: opts.ChannelID, CoverageScope: opts.CoverageScope,
		Origin: "live", RangeOrigin: "request", Window: opts.Window, Interval: &b, StartedAt: b.End, FinishedAt: b.End + 1, Outcome: "complete"}
	if err := writeChannel(ctx, tx, opts.ChannelID, ChannelSource{Source: gotd, Name: "sample"}); err != nil {
		t.Fatal(err)
	}
	if err := writeCoverage(ctx, tx, pass); err != nil {
		t.Fatal(err)
	}
	post := storedPost(1, "document", "old")
	post.o.Source, post.o.Date = gotd, b.Start
	post.o.Attachment.SHA256 = digest([]byte(post.data))
	post.o.Attachment.Path = "1.bin"
	if err := writeMessage(ctx, tx, archiveTarget{channel: opts.ChannelID}, opts.OwnerID, 1, post.o, []byte(post.data)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	page := IncrementalOptions{ChannelID: opts.ChannelID, OwnerID: opts.OwnerID, Limit: 10}
	first := incrementalPage(t, path, page)
	if len(first.Observations) != 1 {
		t.Fatal(first)
	}
	checkUnknown := func() {
		t.Helper()
		p := PlanHistory(ctx, path, opts)
		if p.Decision != "verify" || p.History != "complete" || p.Files[1].ExpectedKnown || p.Files[1].Verified != 0 {
			t.Fatal(p)
		}
	}
	checkUnknown()
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("read changed v6")
	}
	// A failing write also rolls back the schema change.
	bad := writeFixture(t, filepath.Join(t.TempDir(), "bad.json"), fmt.Sprintf(`{"channel":"sample","channel_id":%d,"messages":[{}]}`, opts.ChannelID))
	if _, err := Import(ctx, path, gotd, bad); err == nil {
		t.Fatal("accepted invalid import")
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("failed migration changed v6")
	}
	page.Bootstrap = true
	if got := incrementalPage(t, path, page); !reflect.DeepEqual(got, first) {
		t.Fatal(got)
	}
	checkUnknown()
	// An authentic replay may bind an existing observation, with no new
	// feed entry and no change to the original cursor position.
	publishPlanPass(t, path, opts, post)
	page.Bootstrap, page.Cursor = false, first.NextCursor
	if next := incrementalPage(t, path, page); next.NextCursor != first.NextCursor || len(next.Observations) != 0 {
		t.Fatal(next)
	}
	if p := PlanHistory(ctx, path, opts); p.Decision != "satisfied" || p.Files[1].Verified != 1 {
		t.Fatal(p)
	}
}

func TestManifestIntegrityAndCopy(t *testing.T) {
	for _, test := range []struct{ name, change string }{
		{"copy", ""},
		{"member", "DELETE FROM channel_items"},
		{"pass", "UPDATE coverage_observations SET finished_at=finished_at+1"},
		{"rendition", "UPDATE channel_items SET rendition='small'"},
		{"version", "UPDATE channel_items SET edit_date=edit_date+1"},
		{"feed", "UPDATE observation_feed SET token='different'"},
		{"database", "UPDATE observation_feed_identity SET identity='different'"},
		{"binding", "UPDATE message_observations SET media_id='77'"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			path, opts := planFileArchive(t)
			publishPlanPass(t, path, opts, storedPost(17, "photo", "abc"))
			if p := PlanHistory(ctx, path, opts); p.Decision != "satisfied" {
				t.Fatal(p)
			}
			if test.change == "" {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				path = filepath.Join(t.TempDir(), "copy.sqlite")
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			} else if err := transaction(ctx, path, "rw", false, func(tx *sql.Tx) error {
				_, err := tx.Exec(test.change)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if p := PlanHistory(ctx, path, opts); p.Decision != "verify" || p.Files[0].Verified != 0 || p.Files[0].ExpectedKnown && p.Files[0].Unverified != 1 {
				t.Fatal(p)
			}
		})
	}
}

func TestManifestWindowAndRevision(t *testing.T) {
	ctx := t.Context()
	path, opts := planFileArchive(t)
	start := opts.From
	publishPlanPass(t, path, opts, planPost{id: 1, o: Observation{Text: "text only"}})
	opts.To = "2026-01-02"
	if p := PlanHistory(ctx, path, opts); p.History != "partial" || p.Files[0].ExpectedKnown {
		t.Fatal(p)
	}
	opts.From = opts.To
	post := storedPost(2, "photo", "abc")
	pass := publishPlanPass(t, path, opts, post)
	opts.From = start
	early := opts
	early.AsOf = time.Unix(pass.StartedAt, 0)
	if p := PlanHistory(ctx, path, early); p.History != "partial" || p.Files[0].ExpectedKnown || p.Files[0].Verified != 0 {
		t.Fatal(p)
	}
	if p := PlanHistory(ctx, path, opts); p.Decision != "satisfied" || p.Files[0].Verified != 1 || !p.Files[1].ExpectedKnown {
		t.Fatal(p)
	}
	// The normalized public observation can stay identical across edits.
	opts.From = opts.To
	post.edit = pass.StartedAt - 1
	publishPlanPass(t, path, opts, post)
	if p := PlanHistory(ctx, path, opts); p.Decision != "verify" || p.Files[0].ExpectedKnown || !p.Files[1].ExpectedKnown {
		t.Fatal(p)
	}
}

func TestManifestAtomicPublication(t *testing.T) {
	ctx := t.Context()
	path, opts := planFileArchive(t)
	dates, err := opts.Window.parse()
	if err != nil {
		t.Fatal(err)
	}
	b := dates.Bounds()
	a, err := BeginFetchAt(ctx, path, opts.CoverageOptions, time.Unix(b.End, 0))
	if err != nil {
		t.Fatal(err)
	}
	h, err := a.ChannelHistory(opts.ChannelID, b.Start, b.End, func() time.Time { return time.Unix(b.End+1, 0) })
	if err != nil {
		t.Fatal(err)
	}
	o := Observation{Date: b.Start, Media: "document", Attachment: &Attachment{Kind: "document", Status: missing, MediaID: "42"}}
	if err := h.Observe(ctx, 7, 0, o); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"channel":"sample","channel_id":%d,"from":"%s","to":"%s","timezone":"%s","messages":[{"id":7,"date":%d,"text":"","media":"document","media_id":"42","file_status":"missing"}]}`, opts.ChannelID, opts.From, opts.To, opts.Timezone, b.Start)
	input := writeFixture(t, filepath.Join(t.TempDir(), "input.json"), raw)
	if err := transaction(ctx, path, "rw", false, func(tx *sql.Tx) error {
		_, err := tx.Exec(`CREATE TRIGGER stop_finish BEFORE UPDATE ON coverage_observations BEGIN SELECT RAISE(ABORT,'stop'); END`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	publish := func() error { _, err := h.Publish(ctx, input, digest([]byte(raw))); return err }
	if err := publish(); err == nil {
		t.Fatal("expected rollback")
	}
	if err := transaction(ctx, path, "rw", false, func(tx *sql.Tx) error {
		var drafts, published int
		err := tx.QueryRow(`SELECT (SELECT count(*) FROM channel_items WHERE digest IS NULL),
			(SELECT count(*) FROM channel_manifests)+(SELECT count(*) FROM message_observations)+
			(SELECT count(*) FROM observation_feed)+(SELECT count(*) FROM channel_sources)`).Scan(&drafts, &published)
		if err != nil || drafts != 1 || published != 0 {
			t.Fatalf("drafts %d published %d err %v", drafts, published, err)
		}
		_, err = tx.Exec("DROP TRIGGER stop_finish")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := publish(); err != nil {
		t.Fatal(err)
	}
	if err := publish(); err == nil {
		t.Fatal("published twice")
	}
	if err := transaction(ctx, path, "rw", false, func(tx *sql.Tx) error { return writeCoverage(ctx, tx, a.observation) }); err == nil {
		t.Fatal("reused attempt ID")
	}
	if p := PlanHistory(ctx, path, opts); p.Details == nil || p.Files[1].Missing != 1 || !p.Files[1].ExpectedKnown {
		t.Fatal(p)
	}
}

func TestManifestCannotComeFromJSON(t *testing.T) {
	ctx := t.Context()
	path, opts := planFileArchive(t)
	dates, err := opts.Window.parse()
	if err != nil {
		t.Fatal(err)
	}
	b := dates.Bounds()
	raw := fmt.Sprintf(`{"channel":"sample","channel_id":%d,"from":"%s","to":"%s","timezone":"%s",
		"manifest":{"complete":true,"owner_id":%d},"messages":[
		{"id":7,"date":%d,"text":"","media":"document","media_id":"42","file_status":"missing"}]}`,
		opts.ChannelID, opts.From, opts.To, opts.Timezone, opts.OwnerID, b.Start)
	input := writeFixture(t, filepath.Join(t.TempDir(), "input.json"), raw)
	if _, err := ImportWithOptions(ctx, path, gotd, input, ImportOptions{Account: opts.Account, Window: opts.Window, ConfirmComplete: true}); err != nil {
		t.Fatal(err)
	}
	// Even a file with the exact header and an owner feed entry cannot
	// replace observations captured independently in the history reader.
	attempt, err := BeginFetchAt(ctx, path, opts.CoverageOptions, time.Unix(b.End, 0))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := attempt.Publish(ctx, input); err != nil {
		t.Fatal(err)
	}
	opts.AsOf = time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	p := PlanHistory(ctx, path, opts)
	if p.Decision != "verify" || p.Files[0].ExpectedKnown || p.Files[1].ExpectedKnown || p.Files[1].Missing != 0 {
		t.Fatal(p)
	}
}
