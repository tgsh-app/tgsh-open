package archivedb

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/archiveplan"
)

func backfillPost(t *testing.T, path string, opts PlanOptions, post planPost, at time.Time) {
	t.Helper()
	read := BackfillRead{Account: opts.Account, EditDate: post.edit, Now: func() time.Time { return at }}
	_, err := StoreBackfilledRead(t.Context(), path, opts.ChannelID, post.id, opts.OwnerID, post.o, []byte(post.data), read)
	if err != nil {
		t.Fatal(err)
	}
}

func checkSingleFile(t *testing.T, path string, opts PlanOptions, history, decision string, want archiveplan.FileSummary) {
	t.Helper()
	p := PlanHistory(t.Context(), path, opts)
	want.Type, want.ExpectedKnown = opts.Types[0], true
	if p.Details == nil || p.History != history || p.Decision != decision || len(p.Files) != 1 || p.Files[0] != want || p.PriorEquivalent {
		t.Fatalf("%s: %+v", p.Decision, p.Details)
	}
}

func TestPlanBackfilledRevision(t *testing.T) {
	for _, kind := range []string{"photo", "document"} {
		t.Run(kind, func(t *testing.T) {
			path, opts := planFileArchive(t)
			opts.Types = []string{kind}
			post := storedPost(1, kind, "payload")
			post.o.Attachment.Status = missing
			pass := publishPlanPass(t, path, opts, post)
			post.o.Date = pass.Interval.Start
			post.o.Attachment.Path = "backfill.bin"
			opts.AsOf = time.Unix(pass.StartedAt+3, 0)
			checkSingleFile(t, path, opts, "unknown", "work", archiveplan.FileSummary{Missing: 1})
			page := IncrementalOptions{ChannelID: opts.ChannelID, OwnerID: opts.OwnerID, Limit: 10}
			page.Cursor = incrementalPage(t, path, page).NextCursor
			for i := range 2 {
				backfillPost(t, path, opts, post, opts.AsOf)
				checkSingleFile(t, path, opts, "unknown", "verify", archiveplan.FileSummary{Verified: 1})
				next := incrementalPage(t, path, page)
				if len(next.Observations) != 1-i || (next.NextCursor == page.Cursor) != (i == 1) {
					t.Fatalf("unexpected incremental page after backfill %d: %+v", i, next)
				}
				page.Cursor = next.NextCursor
			}
			early := opts
			early.AsOf = opts.AsOf.Add(-time.Second)
			checkSingleFile(t, path, early, "unknown", "verify", archiveplan.FileSummary{Missing: 1})
			post.o.Attachment.Status = stored
			publishPlanPassAfter(t, path, opts, 4, post)
			// A later pass must not move the original cutoff.
			checkSingleFile(t, path, opts, "unknown", "verify", archiveplan.FileSummary{Verified: 1})
			opts.AsOf = time.Unix(pass.StartedAt+5, 0)
			checkSingleFile(t, path, opts, "complete", "satisfied", archiveplan.FileSummary{Verified: 1})
		})
	}
}

func TestPlanDeliveryOrder(t *testing.T) {
	for _, statuses := range [][]string{{missing, stored, omitted}, {stored, omitted, missing}, {omitted, missing, stored}} {
		t.Run(fmt.Sprint(statuses), func(t *testing.T) {
			path, opts := planFileArchive(t)
			opts.Types = []string{"document"}
			post := storedPost(1, "document", "payload")
			for i, status := range statuses {
				post.o.Attachment.Status = status
				pass := publishPlanPassAfter(t, path, opts, int64(i*2), post)
				if status == stored {
					checkSingleFile(t, path, opts, "complete", "satisfied", archiveplan.FileSummary{Verified: 1})
				}
				if i == 0 && status == missing {
					post.o.Date = pass.Interval.Start
					if _, err := StoreBackfilledAttachmentForOwner(t.Context(), path, opts.ChannelID, post.id, opts.OwnerID, post.o, []byte(post.data)); err != nil {
						t.Fatal(err)
					}
					checkSingleFile(t, path, opts, "unknown", "verify", archiveplan.FileSummary{Missing: 1})
				}
			}
			checkSingleFile(t, path, opts, "complete", "satisfied", archiveplan.FileSummary{Verified: 1})
		})
	}
}

func TestPlanBackfillProfile(t *testing.T) {
	path, opts := planFileArchive(t)
	opts.Types = []string{"photo"}
	post := storedPost(1, "photo", "payload")
	post.o.Attachment.Status = omitted
	pass := publishPlanPass(t, path, opts, post)
	post.o.Date = pass.Interval.Start
	other, owner := opts, opts
	other.Account = "second"
	owner.OwnerID--
	for _, scope := range []PlanOptions{other, owner} {
		publishPlanPass(t, path, scope, post)
	}
	backfillPost(t, path, opts, post, opts.AsOf)
	checkSingleFile(t, path, opts, "unknown", "verify", archiveplan.FileSummary{Verified: 1})
	for _, scope := range []PlanOptions{other, owner} {
		checkSingleFile(t, path, scope, "unknown", "verify", archiveplan.FileSummary{Missing: 1})
	}
}

func TestPlanUnrelatedDelivery(t *testing.T) {
	for _, change := range []string{"caption", "edit", "filename", "early", "import"} {
		t.Run(change, func(t *testing.T) {
			path, opts := planFileArchive(t)
			opts.Types = []string{"document"}
			post := storedPost(1, "document", "payload")
			post.o.Attachment.Status = missing
			pass := publishPlanPass(t, path, opts, post)
			post.o.Date = pass.Interval.Start
			at := opts.AsOf
			switch change {
			case "caption":
				post.o.Text += " edit"
			case "edit":
				post.edit = post.o.Date + 1
			case "filename":
				post.o.Attachment.OriginalName = "new.bin"
			case "early":
				at = time.Unix(pass.StartedAt, 0)
			case "import":
				dir := t.TempDir()
				writeFixture(t, filepath.Join(dir, "1.bin"), post.data)
				input := writeFixture(t, filepath.Join(dir, "import.json"), fmt.Sprintf(`{"channel":"PRIVATE","channel_id":%d,"messages":[{"id":1,"date":%d,"text":"PRIVATE","media":"document","media_id":%s,"size":7,"file":"1.bin"}]}`, opts.ChannelID, post.o.Date, post.o.Attachment.MediaID))
				if _, err := ImportWithOptions(t.Context(), path, gotd, input, ImportOptions{Account: opts.Account}); err != nil {
					t.Fatal(err)
				}
			}
			if change != "import" {
				backfillPost(t, path, opts, post, at)
			}
			checkSingleFile(t, path, opts, "unknown", "verify", archiveplan.FileSummary{Missing: 1})
		})
	}
}

func TestPlanDeliveryIntegrity(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		want      archiveplan.FileSummary
	}{
		{"data", `UPDATE blobs SET data=X'00000000000000'`, archiveplan.FileSummary{Damaged: 1}},
		{"time", `UPDATE channel_backfills SET observed_at=observed_at-1`, archiveplan.FileSummary{Unverified: 1}},
		{"token", `DELETE FROM observation_feed WHERE digest IN (SELECT digest FROM channel_backfills)`, archiveplan.FileSummary{Unverified: 1}},
		{"source", `UPDATE message_observations SET text='changed' WHERE file_status='missing'`, archiveplan.FileSummary{Unverified: 1}},
		{"delivery", `UPDATE message_observations SET text='changed' WHERE file_status='stored'`, archiveplan.FileSummary{Unverified: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, opts := planFileArchive(t)
			opts.Types = []string{"document"}
			post := storedPost(1, "document", "payload")
			post.o.Attachment.Status = missing
			pass := publishPlanPass(t, path, opts, post)
			post.o.Date = pass.Interval.Start
			backfillPost(t, path, opts, post, opts.AsOf)
			if err := transaction(t.Context(), path, "rw", false, func(tx *sql.Tx) error {
				_, err := tx.Exec(tc.sql)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			checkSingleFile(t, path, opts, "unknown", "verify", tc.want)
		})
	}
}

func TestPlanConflictingDeliveryHashes(t *testing.T) {
	path, opts := planFileArchive(t)
	opts.Types = []string{"photo"}
	for _, data := range []string{"abc", "def", "abc"} {
		publishPlanPass(t, path, opts, storedPost(1, "photo", data))
	}
	checkSingleFile(t, path, opts, "complete", "verify", archiveplan.FileSummary{Unverified: 1})
}

func TestBackfillProofRollback(t *testing.T) {
	path, opts := planFileArchive(t)
	opts.Types = []string{"document"}
	post := storedPost(1, "document", "payload")
	post.o.Attachment.Status = missing
	pass := publishPlanPass(t, path, opts, post)
	post.o.Date = pass.Interval.Start
	if err := transaction(t.Context(), path, "rw", false, func(tx *sql.Tx) error {
		_, err := tx.Exec(backfillSchema + `CREATE TRIGGER reject_read BEFORE INSERT ON channel_backfills
			BEGIN SELECT RAISE(ABORT,'stop'); END`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	read := BackfillRead{Account: opts.Account, Now: func() time.Time { return opts.AsOf }}
	if _, err := StoreBackfilledRead(t.Context(), path, opts.ChannelID, 1, opts.OwnerID, post.o, []byte(post.data), read); err == nil {
		t.Fatal("expected rollback")
	}
	checkSingleFile(t, path, opts, "unknown", "work", archiveplan.FileSummary{Missing: 1})
	if err := transaction(t.Context(), path, "ro", false, func(tx *sql.Tx) error {
		var count int
		err := tx.QueryRow(`SELECT (SELECT count(*) FROM observation_feed)+(SELECT count(*) FROM message_observations)
			+(SELECT count(*) FROM blobs)+(SELECT count(*) FROM channel_backfills)`).Scan(&count)
		if count != 2 {
			t.Fatalf("rollback left %d rows", count)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPlanBackfillConflictingRevisions(t *testing.T) {
	for _, change := range []string{"edit", "rendition", "media"} {
		t.Run(change, func(t *testing.T) {
			path, opts := planFileArchive(t)
			opts.Types = []string{"photo"}
			post := storedPost(1, "photo", "abc")
			post.o.Attachment.Status = missing
			pass := publishPlanPass(t, path, opts, post)
			switch change {
			case "edit":
				post.edit = pass.Interval.Start + 1
			case "rendition":
				post.o.Attachment.Rendition = "y"
			case "media":
				post.o.Attachment.MediaID = "901"
			}
			publishPlanPassAfter(t, path, opts, 2, post)
			p := PlanHistory(t.Context(), path, opts)
			if p.Details == nil || p.Decision != "verify" || p.Files[0].ExpectedKnown || p.Files[0].Verified != 0 || p.Files[0].Missing != 2 {
				t.Fatal(p)
			}
			if change == "edit" {
				// The same owner feed row represents both edits. Only the
				// revision seen on the fresh read can gain verified bytes.
				post.o.Date = pass.Interval.Start
				backfillPost(t, path, opts, post, opts.AsOf)
				p = PlanHistory(t.Context(), path, opts)
				if p.Details == nil || p.Decision != "verify" || p.Files[0].ExpectedKnown || p.Files[0].Verified != 1 || p.Files[0].Missing != 1 {
					t.Fatal(p)
				}
			}
		})
	}
}
