package archivedb

import (
	"bytes"
	"database/sql"
	"errors"
	"testing"
	"time"
)

func TestRestoreStored(t *testing.T) {
	for _, tc := range []struct{ name, damage, failure string }{
		{"missing", "missing", ""}, {"same length damage", "damage", ""}, {"wrong revision", "damage", "version"},
		{"wrong size", "damage", "size"}, {"wrong hash", "damage", "hash"}, {"write failure", "damage", "write"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, opts := planFileArchive(t)
			post := storedPost(1, "document", "PRIVATE")
			dates, err := opts.Window.parse()
			if err != nil {
				t.Fatal(err)
			}
			post.o.Date = dates.Bounds().Start
			publishPlanPass(t, path, opts, post)
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			hash := digest([]byte(post.data))
			if tc.damage == "missing" {
				_, err = db.Exec(`PRAGMA foreign_keys=OFF; DELETE FROM blobs WHERE sha256=?`, hash)
			} else {
				_, err = db.Exec(`UPDATE blobs SET data=? WHERE sha256=?`, []byte("BROKEN!"), hash)
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.failure == "write" {
				if _, err = db.Exec(`CREATE TRIGGER stop_restore BEFORE UPDATE ON blobs BEGIN SELECT RAISE(ABORT,'test failure'); END`); err != nil {
					t.Fatal(err)
				}
			}
			target, err := ReadRestoreTarget(t.Context(), path, opts.Account, "PRIVATE", opts.ChannelID, post.id, opts.OwnerID)
			if err != nil {
				t.Fatal(err)
			}
			if target.State != map[string]string{"missing": "missing", "damage": "damaged"}[tc.damage] {
				t.Fatal(target)
			}
			var beforeObservation string
			if err := db.QueryRow(`SELECT digest FROM message_observations`).Scan(&beforeObservation); err != nil {
				t.Fatal(err)
			}
			var beforeBytes []byte
			if tc.damage != "missing" {
				if err := db.QueryRow(`SELECT data FROM blobs WHERE sha256=?`, hash).Scan(&beforeBytes); err != nil {
					t.Fatal(err)
				}
			}
			fresh := post.o
			data := []byte(post.data)
			edit := int64(0)
			switch tc.failure {
			case "version":
				edit = 1
			case "size":
				data = []byte("x")
			case "hash":
				data = []byte("WRONG!!")
			}
			got, err := RestoreStored(t.Context(), path, opts.Account, "PRIVATE", opts.ChannelID, post.id, opts.OwnerID, target, fresh, edit, data)
			switch tc.failure {
			case "version":
				if !errors.Is(err, ErrRestoreVersion) {
					t.Fatal(err)
				}
			case "size":
				if !errors.Is(err, ErrRestoreSize) {
					t.Fatal(err)
				}
			case "hash":
				if !errors.Is(err, ErrRestoreHash) {
					t.Fatal(err)
				}
			case "write":
				if err == nil {
					t.Fatal("write succeeded")
				}
			default:
				if err != nil || got.State != "verified" {
					t.Fatalf("%+v %v", got, err)
				}
			}
			var count int
			if err := db.QueryRow(`SELECT count(*) FROM message_observations`).Scan(&count); err != nil || count != 1 {
				t.Fatalf("observation count %d: %v", count, err)
			}
			after, err := ReadRestoreTarget(t.Context(), path, opts.Account, "PRIVATE", opts.ChannelID, post.id, opts.OwnerID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.failure != "" {
				var afterObservation string
				var afterBytes []byte
				if err := db.QueryRow(`SELECT digest FROM message_observations`).Scan(&afterObservation); err != nil {
					t.Fatal(err)
				}
				if err := db.QueryRow(`SELECT data FROM blobs WHERE sha256=?`, hash).Scan(&afterBytes); err != nil {
					t.Fatal(err)
				}
				if beforeObservation != afterObservation || !bytes.Equal(beforeBytes, afterBytes) {
					t.Fatal("failed restore changed prior observation or bytes")
				}
				if after.State != target.State {
					t.Fatalf("changed: %+v", after)
				}
				return
			}
			var out bytes.Buffer
			if err := Extract(t.Context(), path, opts.ChannelID, post.id, &out); err != nil || out.String() != post.data {
				t.Fatalf("extract %q: %v", out.String(), err)
			}
			again, err := RestoreStored(t.Context(), path, opts.Account, "PRIVATE", opts.ChannelID, post.id, opts.OwnerID, target, fresh, edit, data)
			if err != nil || again.State != "verified" {
				t.Fatalf("repeat %+v %v", again, err)
			}
		})
	}
}

func TestRestoreSharedBlobAndNewRevision(t *testing.T) {
	path, opts := planFileArchive(t)
	one, two := storedPost(2, "document", "PRIVATE"), storedPost(1, "document", "PRIVATE")
	dates, err := opts.Window.parse()
	if err != nil {
		t.Fatal(err)
	}
	one.o.Date = dates.Bounds().Start
	two.o.Date = one.o.Date
	publishPlanPass(t, path, opts, one, two)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`UPDATE blobs SET data=?`, []byte("BROKEN!")); err != nil {
		t.Fatal(err)
	}
	target, err := ReadRestoreTarget(t.Context(), path, opts.Account, "PRIVATE", opts.ChannelID, one.id, opts.OwnerID)
	if err != nil {
		t.Fatal(err)
	}
	newer := one.o
	newer.Text = "new revision"
	if _, err = RestoreStored(t.Context(), path, opts.Account, "PRIVATE", opts.ChannelID, one.id, opts.OwnerID, target, newer, 1, []byte(one.data)); !errors.Is(err, ErrRestoreVersion) {
		t.Fatalf("new revision: %v", err)
	}
	if _, err = RestoreStored(t.Context(), path, opts.Account, "PRIVATE", opts.ChannelID, one.id, opts.OwnerID, target, one.o, 0, []byte(one.data)); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{one.id, two.id} {
		var out bytes.Buffer
		if err := Extract(t.Context(), path, opts.ChannelID, id, &out); err != nil || out.String() != one.data {
			t.Fatalf("extract %d %q %v", id, out.String(), err)
		}
	}
	if _, err = RestoreStored(t.Context(), path, opts.Account, "PRIVATE", opts.ChannelID, one.id, opts.OwnerID, target, one.o, 0, []byte(one.data)); err != nil {
		t.Fatal(err)
	}
	var observations, blobs int
	if err = db.QueryRow(`SELECT (SELECT count(*) FROM message_observations),(SELECT count(*) FROM blobs)`).Scan(&observations, &blobs); err != nil || observations != 2 || blobs != 1 {
		t.Fatalf("observations=%d blobs=%d: %v", observations, blobs, err)
	}
	changed := storedPost(one.id, "document", "NEWFILE")
	changed.o.Date = one.o.Date
	changed.o.Text = "new revision"
	changed.edit = 1
	publishPlanPassAfter(t, path, opts, 5, changed)
	if err = db.QueryRow(`SELECT (SELECT count(*) FROM message_observations),(SELECT count(*) FROM blobs)`).Scan(&observations, &blobs); err != nil || observations != 3 || blobs != 2 {
		t.Fatalf("new revision: observations=%d blobs=%d: %v", observations, blobs, err)
	}
	var original []byte
	if err = db.QueryRow(`SELECT data FROM blobs WHERE sha256=?`, target.SHA256).Scan(&original); err != nil || string(original) != one.data {
		t.Fatalf("old blob %q: %v", original, err)
	}
}

func TestRestoreBackfilledRevision(t *testing.T) {
	path, opts := planFileArchive(t)
	post := storedPost(1, "document", "payload")
	post.o.Attachment.Status = missing
	pass := publishPlanPass(t, path, opts, post)
	post.o.Date = pass.Interval.Start
	post.o.Attachment.Path = "backfill.bin"
	backfillPost(t, path, opts, post, time.Unix(pass.StartedAt+3, 0))
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`UPDATE blobs SET data=?`, []byte("BROKEN!")); err != nil {
		t.Fatal(err)
	}
	target, err := ReadRestoreTarget(t.Context(), path, opts.Account, "PRIVATE", opts.ChannelID, post.id, opts.OwnerID)
	if err != nil {
		t.Fatal(err)
	}
	if target.State != "damaged" {
		t.Fatal(target)
	}
	if _, err = RestoreStored(t.Context(), path, opts.Account, "PRIVATE", opts.ChannelID, post.id, opts.OwnerID, target, post.o, post.edit, []byte(post.data)); err != nil {
		t.Fatal(err)
	}
}

func TestReadVerifiedRevision(t *testing.T) {
	path, opts := planFileArchive(t)
	post := storedPost(1, "document", "PRIVATE")
	dates, err := opts.Window.parse()
	if err != nil {
		t.Fatal(err)
	}
	post.o.Date = dates.Bounds().Start
	publishPlanPass(t, path, opts, post)
	read := func(owner, edit int64, fresh Observation) ([]byte, error) {
		return ReadVerifiedRevision(t.Context(), path, opts.Account, "PRIVATE", opts.ChannelID, post.id, owner, edit, fresh)
	}
	data, err := read(opts.OwnerID, 0, post.o)
	if err != nil || string(data) != post.data {
		t.Fatalf("verified revision: %q, %v", data, err)
	}
	if _, err := read(opts.OwnerID+1, 0, post.o); err == nil {
		t.Fatal("accepted different owner")
	}
	if _, err := read(opts.OwnerID, 1, post.o); !errors.Is(err, ErrRestoreVersion) {
		t.Fatalf("accepted different revision: %v", err)
	}
	fresh := post.o
	a := *fresh.Attachment
	size := *a.Size + 1
	a.Size = &size
	fresh.Attachment = &a
	if _, err := read(opts.OwnerID, 0, fresh); !errors.Is(err, ErrRestoreVersion) {
		t.Fatalf("accepted different size: %v", err)
	}
	fresh = post.o
	a = *fresh.Attachment
	a.MediaID = "different"
	fresh.Attachment = &a
	if _, err := read(opts.OwnerID, 0, fresh); !errors.Is(err, ErrRestoreVersion) {
		t.Fatalf("accepted different media ID: %v", err)
	}
	if _, err := ReadVerifiedRevision(t.Context(), path, "other", "PRIVATE", opts.ChannelID, post.id, opts.OwnerID, 0, post.o); err == nil {
		t.Fatal("accepted different account")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE blobs SET data=?`, []byte("BROKEN!")); err != nil {
		t.Fatal(err)
	}
	if _, err := read(opts.OwnerID, 0, post.o); !errors.Is(err, ErrRestoreEvidence) {
		t.Fatalf("accepted damaged bytes: %v", err)
	}
}

func TestReadVerifiedRevisionAmongVersions(t *testing.T) {
	path, opts := planFileArchive(t)
	first := storedPost(1, "document", "FIRST")
	dates, err := opts.Window.parse()
	if err != nil {
		t.Fatal(err)
	}
	first.o.Date = dates.Bounds().Start
	publishPlanPass(t, path, opts, first)
	second := storedPost(1, "document", "SECOND")
	second.o.Date = first.o.Date
	second.o.Text = "edited"
	second.edit = 1
	publishPlanPassAfter(t, path, opts, 5, second)
	for _, post := range []planPost{first, second} {
		data, err := ReadVerifiedRevision(t.Context(), path, opts.Account, "PRIVATE", opts.ChannelID, post.id, opts.OwnerID, post.edit, post.o)
		if err != nil || string(data) != post.data {
			t.Fatalf("revision %d: %q, %v", post.edit, data, err)
		}
	}
	if _, err := ReadVerifiedRevision(t.Context(), path, opts.Account, "PRIVATE", opts.ChannelID, first.id, opts.OwnerID, 2, first.o); !errors.Is(err, ErrRestoreVersion) {
		t.Fatalf("unknown revision: %v", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE blobs SET data=? WHERE data=?`, []byte("BROKEN"), []byte(first.data)); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadVerifiedRevision(t.Context(), path, opts.Account, "PRIVATE", opts.ChannelID, first.id, opts.OwnerID, first.edit, first.o); !errors.Is(err, ErrRestoreEvidence) {
		t.Fatalf("damaged selected revision: %v", err)
	}
	data, err := ReadVerifiedRevision(t.Context(), path, opts.Account, "PRIVATE", opts.ChannelID, second.id, opts.OwnerID, second.edit, second.o)
	if err != nil || string(data) != second.data {
		t.Fatalf("unrelated intact revision: %q, %v", data, err)
	}
}

func TestReadVerifiedRevisionRejectsCorruptSelectedEvidenceAmongVersions(t *testing.T) {
	path, opts := planFileArchive(t)
	first := storedPost(1, "document", "FIRST")
	dates, err := opts.Window.parse()
	if err != nil {
		t.Fatal(err)
	}
	first.o.Date = dates.Bounds().Start
	publishPlanPass(t, path, opts, first)
	second := storedPost(1, "document", "SECOND")
	second.o.Date, second.o.Text, second.edit = first.o.Date, "edited", 1
	publishPlanPassAfter(t, path, opts, 5, second)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE message_observations SET text='corrupted' WHERE text=?`, first.o.Text); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadVerifiedRevision(t.Context(), path, opts.Account, "PRIVATE", opts.ChannelID, first.id, opts.OwnerID, first.edit, first.o); !errors.Is(err, ErrRestoreEvidence) {
		t.Fatalf("corrupt selected evidence must not be treated as a new revision: %v", err)
	}
}

func TestReadVerifiedRevisionRejectsCorruptManifestAmongVersions(t *testing.T) {
	path, opts := planFileArchive(t)
	first := storedPost(1, "document", "FIRST")
	dates, err := opts.Window.parse()
	if err != nil {
		t.Fatal(err)
	}
	first.o.Date = dates.Bounds().Start
	publishPlanPass(t, path, opts, first)
	second := storedPost(1, "document", "SECOND")
	second.o.Date, second.o.Text, second.edit = first.o.Date, "edited", 1
	publishPlanPassAfter(t, path, opts, 5, second)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE channel_items SET media_id='damaged' WHERE edit_date=0`); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadVerifiedRevision(t.Context(), path, opts.Account, "PRIVATE", opts.ChannelID, first.id, opts.OwnerID, first.edit, first.o); err == nil || errors.Is(err, ErrRestoreVersion) {
		t.Fatalf("corrupt manifest must not be treated as a new revision: %v", err)
	}
}

func TestReadVerifiedRevisionRejectsMissingManifestAmongVersions(t *testing.T) {
	path, opts := planFileArchive(t)
	first := storedPost(1, "document", "FIRST")
	dates, err := opts.Window.parse()
	if err != nil {
		t.Fatal(err)
	}
	first.o.Date = dates.Bounds().Start
	pass := publishPlanPass(t, path, opts, first)
	second := storedPost(1, "document", "SECOND")
	second.o.Date, second.o.Text, second.edit = first.o.Date, "edited", 1
	publishPlanPassAfter(t, path, opts, 5, second)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`DELETE FROM channel_manifests WHERE pass_id=?`, pass.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadVerifiedRevision(t.Context(), path, opts.Account, "PRIVATE", opts.ChannelID, first.id, opts.OwnerID, first.edit, first.o); !errors.Is(err, ErrRestoreEvidence) {
		t.Fatalf("missing manifest must not be treated as a new revision: %v", err)
	}
}

func TestReadVerifiedRevisionRejectsChangedSourceAmongVersions(t *testing.T) {
	path, opts := planFileArchive(t)
	first := storedPost(1, "document", "FIRST")
	dates, err := opts.Window.parse()
	if err != nil {
		t.Fatal(err)
	}
	first.o.Date = dates.Bounds().Start
	pass := publishPlanPass(t, path, opts, first)
	second := storedPost(1, "document", "SECOND")
	second.o.Date, second.edit = first.o.Date, 1
	second.o.Text = "edited"
	publishPlanPassAfter(t, path, opts, 5, second)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE channel_manifests SET source_name='changed' WHERE pass_id=?`, pass.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadVerifiedRevision(t.Context(), path, opts.Account, "PRIVATE", opts.ChannelID, first.id, opts.OwnerID, first.edit, first.o); !errors.Is(err, ErrRestoreEvidence) {
		t.Fatalf("changed source must not be treated as a new revision: %v", err)
	}
}

func TestReadVerifiedRevisionRejectsDeletedManifestAndItem(t *testing.T) {
	path, opts := planFileArchive(t)
	first := storedPost(1, "document", "FIRST")
	dates, err := opts.Window.parse()
	if err != nil {
		t.Fatal(err)
	}
	first.o.Date = dates.Bounds().Start
	pass := publishPlanPass(t, path, opts, first)
	second := storedPost(1, "document", "SECOND")
	second.o.Date, second.o.Text, second.edit = first.o.Date, "edited", 1
	publishPlanPassAfter(t, path, opts, 5, second)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`DELETE FROM channel_items WHERE pass_id=?`, pass.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM channel_manifests WHERE pass_id=?`, pass.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadVerifiedRevision(t.Context(), path, opts.Account, "PRIVATE", opts.ChannelID, first.id, opts.OwnerID, first.edit, first.o); !errors.Is(err, ErrRestoreEvidence) {
		t.Fatalf("deleted evidence must not be classified as a new revision: %v", err)
	}
}

func TestReadVerifiedRevisionRejectsChangedSourceAndDeletedItem(t *testing.T) {
	path, opts := planFileArchive(t)
	first := storedPost(1, "document", "FIRST")
	dates, err := opts.Window.parse()
	if err != nil {
		t.Fatal(err)
	}
	first.o.Date = dates.Bounds().Start
	pass := publishPlanPass(t, path, opts, first)
	second := storedPost(1, "document", "SECOND")
	second.o.Date, second.o.Text, second.edit = first.o.Date, "edited", 1
	publishPlanPassAfter(t, path, opts, 5, second)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`DELETE FROM channel_items WHERE pass_id=?`, pass.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE channel_manifests SET source_name='changed' WHERE pass_id=?`, pass.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadVerifiedRevision(t.Context(), path, opts.Account, "PRIVATE", opts.ChannelID, first.id, opts.OwnerID, first.edit, first.o); !errors.Is(err, ErrRestoreEvidence) {
		t.Fatalf("changed source and deleted item must not be classified as a new revision: %v", err)
	}
}

func TestReadVerifiedRevisionRejectsChangedPassFinish(t *testing.T) {
	path, opts := planFileArchive(t)
	first := storedPost(1, "document", "FIRST")
	dates, err := opts.Window.parse()
	if err != nil {
		t.Fatal(err)
	}
	first.o.Date = dates.Bounds().Start
	pass := publishPlanPass(t, path, opts, first)
	second := storedPost(1, "document", "SECOND")
	second.o.Date, second.o.Text, second.edit = first.o.Date, "edited", 1
	publishPlanPassAfter(t, path, opts, 5, second)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE coverage_observations SET finished_at=0 WHERE id=?`, pass.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadVerifiedRevision(t.Context(), path, opts.Account, "PRIVATE", opts.ChannelID, first.id, opts.OwnerID, first.edit, first.o); err == nil || errors.Is(err, ErrRestoreVersion) {
		t.Fatalf("changed pass finish must not hide a revision: %v", err)
	}
}
