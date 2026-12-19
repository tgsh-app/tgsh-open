package archivedb

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/archiveplan"
)

func planFileArchive(t *testing.T) (string, PlanOptions) {
	t.Helper()
	opts := historyOptions()
	opts.ChannelID, opts.OwnerID = 9007199254740993, 9007199254740995
	opts.Types = []string{"photo", "document"}
	return filepath.Join(t.TempDir(), "PRIVATE.sqlite"), opts
}

type planPost struct {
	id   int64
	o    Observation
	data string
	edit int64
}

func publishPlanPass(t *testing.T, path string, opts PlanOptions, posts ...planPost) CoverageObservation {
	t.Helper()
	return publishPlanPassAfter(t, path, opts, 0, posts...)
}

func publishPlanPassAfter(t *testing.T, path string, opts PlanOptions, delay int64, posts ...planPost) CoverageObservation {
	t.Helper()
	ctx := t.Context()
	dates, err := opts.Window.parse()
	if err != nil {
		t.Fatal(err)
	}
	b := dates.Bounds()
	a, err := BeginFetchAt(ctx, path, opts.CoverageOptions, time.Unix(b.End+delay, 0))
	if err != nil {
		t.Fatal(err)
	}
	h, err := a.ChannelHistory(opts.ChannelID, b.Start, b.End, func() time.Time { return time.Unix(b.End+delay+1, 0) })
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	rows := []map[string]any{}
	for _, post := range posts {
		o := post.o
		if o.Date == 0 {
			o.Date = b.Start
		}
		if err := h.Observe(ctx, post.id, post.edit, o); err != nil {
			t.Fatal(err)
		}
		row := map[string]any{"id": post.id, "date": o.Date, "text": o.Text, "media": o.Media}
		if f := o.Attachment; f != nil {
			row["original_name"], row["size"] = f.OriginalName, f.Size
			row["media_id"], row["rendition"], row["unsupported_type"] = f.MediaID, f.Rendition, f.UnsupportedType
			if f.MediaID == "" {
				delete(row, "media_id")
			}
			switch f.Status {
			case stored:
				name := fmt.Sprintf("%d.bin", post.id)
				writeFixture(t, filepath.Join(dir, name), post.data)
				row["file"] = name
				h.Downloaded(post.id, digest([]byte(post.data)))
			case missing:
				row["file_status"] = missing
			}
		}
		rows = append(rows, row)
	}
	raw, err := json.Marshal(map[string]any{"channel": "PRIVATE", "channel_id": opts.ChannelID, "from": opts.From, "to": opts.To, "timezone": opts.Timezone, "messages": rows})
	if err != nil {
		t.Fatal(err)
	}
	input := writeFixture(t, filepath.Join(dir, "input.json"), string(raw))
	if _, err := h.Publish(ctx, input, digest(raw)); err != nil {
		t.Fatal(err)
	}
	return a.observation
}

func storedPost(id int64, kind, data string) planPost {
	size := int64(len(data))
	f := &Attachment{Kind: kind, Status: stored, MediaID: "9007199254740997", Size: &size}
	if kind == "photo" {
		f.Rendition = "x"
	}
	return planPost{id: id, o: Observation{Media: kind, Attachment: f, Text: "PRIVATE"}, data: data}
}

func TestArchivePlanFileScope(t *testing.T) {
	path, opts := planFileArchive(t)
	ctx := t.Context()
	pass := publishPlanPass(t, path, opts, storedPost(2, "document", "PRIVATE"), storedPost(1, "document", "PRIVATE"))
	b := pass.Interval
	photo := storedPost(3, "photo", "PRIVATE")
	photo.o.Date = b.End - 1
	for range 2 {
		publishPlanPass(t, path, opts, photo)
	}
	publishPlanPass(t, path, opts, planPost{id: 1, o: Observation{Media: "document", Attachment: &Attachment{Kind: "document", Status: missing, MediaID: "9007199254740998"}}})
	err := transaction(ctx, path, "rw", false, func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO channels VALUES (?), (?)", -opts.ChannelID, opts.ChannelID-1); err != nil {
			return err
		}
		data := []byte("PRIVATE")
		size := int64(len(data))
		for _, row := range []struct {
			channel, owner, id, date int64
			kind, status, mediaID    string
		}{
			{opts.ChannelID, opts.OwnerID, 4, b.Start - 1, "photo", stored, "2"},
			{opts.ChannelID, opts.OwnerID, 5, b.End, "photo", stored, "2"},
			{opts.ChannelID, opts.OwnerID - 1, 1, b.Start, "document", stored, "9007199254740998"},
			{opts.ChannelID, 0, 1, b.Start, "document", stored, "3"},
			{-opts.ChannelID, opts.OwnerID, 1, b.Start, "document", stored, "3"},
			{opts.ChannelID - 1, opts.OwnerID, 1, b.Start, "document", stored, "3"},
		} {
			a := &Attachment{Kind: row.kind, Status: row.status, MediaID: row.mediaID, OriginalName: "PRIVATE", Size: &size}
			if row.status == stored {
				a.SHA256 = digest(data)
				a.Path = "PRIVATE.bin"
			}
			o := Observation{Source: gotd, Date: row.date, Text: "PRIVATE", Media: row.kind, Attachment: a}
			if err := writeMessage(ctx, tx, archiveTarget{channel: row.channel}, row.owner, row.id, o, data); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	p := PlanHistory(ctx, path, opts)
	if p.Decision != "verify" || p.History != "complete" || p.PriorEquivalent || len(p.Gaps) != 0 ||
		!slices.Equal(p.Files, []archiveplan.FileSummary{{Type: "photo", ExpectedKnown: true, Verified: 1}, {Type: "document", Verified: 2, Missing: 1}}) ||
		len(p.Actions) != 1 || p.Actions[0].Kind != "verify" || len(p.Actions[0].Files) != 1 {
		t.Fatalf("%s %+v", p.Decision, p.Details)
	}
	raw, err := json.Marshal(p)
	if err != nil || bytes.Contains(raw, []byte("PRIVATE")) || bytes.Contains(raw, []byte("9007199254740998")) || bytes.Contains(raw, []byte(digest([]byte("PRIVATE")))) {
		t.Fatalf("%s %v", raw, err)
	}
	opts.Types = []string{"photo"}
	if p := PlanHistory(ctx, path, opts); p.Decision != "satisfied" || len(p.Files) != 1 || p.Files[0].Verified != 1 || slices.Contains(p.Reasons, "missing") {
		t.Fatal(p)
	}
	for _, change := range []func(*PlanOptions){
		func(o *PlanOptions) { o.OwnerID-- },
		func(o *PlanOptions) { o.Account = "other" },
		func(o *PlanOptions) { o.AsOf = time.Unix(pass.StartedAt, 0) },
		func(o *PlanOptions) { o.ChannelID-- },
	} {
		other := opts
		change(&other)
		if p := PlanHistory(ctx, path, other); p.Details == nil || p.History != "unknown" || p.Files[0] != (archiveplan.FileSummary{Type: "photo"}) {
			t.Fatal(p)
		}
	}
	// A second label for the same owner has an independent inventory.
	other := opts
	other.Account = "other"
	publishPlanPass(t, path, other, storedPost(4, "photo", "other"))
	if p := PlanHistory(ctx, path, opts); p.Decision != "satisfied" || p.Files[0].Verified != 1 {
		t.Fatal(p)
	}
	if p := PlanHistory(ctx, path, other); p.Decision != "satisfied" || p.Files[0].Verified != 1 {
		t.Fatal(p)
	}
}

func TestArchivePlanStoredBytes(t *testing.T) {
	path, opts := planFileArchive(t)
	ctx := t.Context()
	opts.Types = []string{"document"}
	var posts []planPost
	for i, s := range []string{"swapped", "unknown", "size", "hash", "lost", ""} {
		posts = append(posts, storedPost(int64(6-i), "document", s))
	}
	publishPlanPass(t, path, opts, posts...)
	// Simulate offline loss and corruption, including a same-length edit
	// and a valid hash belonging to another item.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		PRAGMA foreign_keys=OFF;
		DELETE FROM blobs WHERE sha256=(SELECT sha256 FROM message_observations WHERE message_id=2);
		UPDATE blobs SET data=X'62616421' WHERE sha256=(SELECT sha256 FROM message_observations WHERE message_id=3);
		UPDATE blobs SET data=X'00' WHERE sha256=(SELECT sha256 FROM message_observations WHERE message_id=4);
		UPDATE message_observations SET size=NULL WHERE message_id=5;
		UPDATE message_observations SET sha256=(SELECT sha256 FROM message_observations WHERE message_id=5) WHERE message_id=6;`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	p := PlanHistory(ctx, path, opts)
	if p.Decision != "verify" || p.History != "complete" || p.PriorEquivalent || len(p.Gaps) != 0 ||
		p.Files[0] != (archiveplan.FileSummary{Type: "document", ExpectedKnown: true, Verified: 1, Missing: 1, Damaged: 2, Unverified: 2}) ||
		len(p.Actions) != 1 || p.Actions[0].Kind != "verify" || len(p.Actions[0].Files) != 2 {
		t.Fatalf("%s %+v", p.Decision, p.Details)
	}
	// A lost feed binding remains an expectation even after the row is gone.
	if err := transaction(ctx, path, "rw", false, func(tx *sql.Tx) error {
		_, err := tx.Exec("DELETE FROM observation_feed WHERE message_id IN (5,6)")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if p := PlanHistory(ctx, path, opts); p.Decision != "verify" || p.Files[0].Unverified != 2 {
		t.Fatal(p)
	}
	// Check the known losses alone with intact metadata.
	path = filepath.Join(t.TempDir(), "loss.sqlite")
	publishPlanPass(t, path, opts, posts[2:]...)
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`PRAGMA foreign_keys=OFF;
		DELETE FROM blobs WHERE sha256=(SELECT sha256 FROM message_observations WHERE message_id=2);
		UPDATE blobs SET data=X'62616421' WHERE sha256=(SELECT sha256 FROM message_observations WHERE message_id=3);
		UPDATE blobs SET data=X'00' WHERE sha256=(SELECT sha256 FROM message_observations WHERE message_id=4);`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"strict", "repeat"} {
		opts.Mode = mode
		p := PlanHistory(ctx, path, opts)
		if p.Decision != "blocked" || p.History != "complete" || p.PriorEquivalent || len(p.Gaps) != 0 ||
			len(p.Actions) != 0 || p.Files[0].Missing != 1 || p.Files[0].Damaged != 2 || !slices.Contains(p.Reasons, "unresolved") {
			t.Fatal(p)
		}
	}
	opts.Types = nil
	if p := PlanHistory(ctx, path, opts); p.Decision != "satisfied" || len(p.Files) != 0 || len(p.Actions) != 0 {
		t.Fatal(p)
	}
}

func TestArchivePlanBackfillLimits(t *testing.T) {
	path, opts := planFileArchive(t)
	ctx := t.Context()
	var posts []planPost
	for _, id := range []int64{math.MaxInt32 + 1, 3, 2, 1} {
		a := &Attachment{Kind: "document", MediaID: "-9007199254740997", Status: omitted}
		switch id {
		case 2:
			a.MediaID = ""
		case 3:
			size := int64(MaxAttachmentBytes + 1)
			a.Size = &size
		}
		posts = append(posts, planPost{id: id, o: Observation{Media: a.Kind, Attachment: a}})
	}
	publishPlanPass(t, path, opts, posts...)
	p := PlanHistory(ctx, path, opts)
	if p.Decision != "work" || !p.Files[1].ExpectedKnown || p.Files[1].Missing != 4 || p.Files[1].Unavailable != 0 || len(p.Actions) != 3 ||
		p.Actions[1].Kind != "fetch" || len(p.Actions[1].Files) != 1 || p.Actions[2].Kind != "verify" || len(p.Actions[2].Files) != 3 {
		t.Fatalf("%s %+v", p.Decision, p.Details)
	}
	if err := transaction(ctx, path, "rw", false, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE channel_sources SET name='channel:9007199254740993'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if p := PlanHistory(ctx, path, opts); p.Decision != "verify" || len(p.Actions) != 2 || p.Actions[1].Kind != "verify" {
		t.Fatal(p)
	}
}

func TestArchivePlanEmptyCatalog(t *testing.T) {
	path, opts := planFileArchive(t)
	publishPlanPass(t, path, opts)
	p := PlanHistory(t.Context(), path, opts)
	if p.Decision != "satisfied" || !p.Files[0].ExpectedKnown || !p.Files[1].ExpectedKnown {
		t.Fatal(p)
	}
	opts.Types = append(opts.Types, "video")
	p = PlanHistory(t.Context(), path, opts)
	if p.Decision != "blocked" || p.History != "complete" || !slices.Contains(p.Reasons, "unsupported") || p.Files[2].ExpectedKnown || len(p.Actions) != 0 {
		t.Fatal(p)
	}
}

func TestArchivePlanUnsupportedVariants(t *testing.T) {
	path, opts := planFileArchive(t)
	ctx := t.Context()
	var posts []planPost
	for i, variant := range []string{"messageMediaContact", "messageMediaPhoto"} {
		o := Observation{Media: unsupported, Attachment: &Attachment{Kind: unsupported, Status: unsupported, UnsupportedType: variant}}
		posts = append(posts, planPost{id: int64(2 - i), o: o})
	}
	publishPlanPass(t, path, opts, posts...)
	p := PlanHistory(ctx, path, opts)
	if p.Decision != "verify" || !slices.Contains(p.Reasons, "unsupported") || len(p.Actions) != 1 || p.Actions[0].Kind != "verify" ||
		!slices.Equal(p.Files, []archiveplan.FileSummary{{Type: "photo", Unverified: 1}, {Type: "document"}}) {
		t.Fatalf("%s %+v", p.Decision, p.Details)
	}
}

func TestArchivePlanClassifyStoredBlob(t *testing.T) {
	data := []byte("PRIVATE")
	bad := []byte("PRIVATX")
	sha, size := digest(data), int64(len(data))
	large := int64(MaxAttachmentBytes + 1)
	for _, tc := range []struct {
		name     string
		sha      string
		declared *int64
		blobSize int64
		data     []byte
		want     string
	}{
		// A zero-byte document is a valid blob.
		{"verified", sha, &size, size, data, "verified"},
		{"same-length corruption", sha, &size, size, bad, "damaged"},
		{"size mismatch", sha, &size, size - 1, data, "damaged"},
		{"declared size missing", sha, nil, size, data, "unverified"},
		{"declared checksum empty", "", &size, size, data, "unverified"},
		{"blob beyond readable limit", sha, &large, large, nil, "unverified"},
		{"blob beyond limit and size", sha, nil, large, nil, "unverified"},
	} {
		if got := classifyStoredBlob(tc.sha, tc.declared, tc.blobSize, tc.data); got != tc.want {
			t.Errorf("%s: classifyStoredBlob = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A same message with two stored versions in one request leaves the
// version unproven: the conflict is neither missing nor damaged bytes.
func TestArchivePlanStoredHashConflict(t *testing.T) {
	path, opts := planFileArchive(t)
	ctx := t.Context()
	opts.Types = []string{"document"}
	publishPlanPass(t, path, opts, storedPost(1, "document", "PRIVATE"))
	publishPlanPass(t, path, opts, storedPost(1, "document", "SWAPPED"))
	p := PlanHistory(ctx, path, opts)
	if p.Decision != "verify" || p.History != "complete" || len(p.Gaps) != 0 ||
		p.Files[0] != (archiveplan.FileSummary{Type: "document", ExpectedKnown: true, Unverified: 1}) ||
		slices.Contains(p.Reasons, "missing") || slices.Contains(p.Reasons, "damaged") {
		t.Fatalf("%s %+v", p.Decision, p.Details)
	}
	raw, err := json.Marshal(p)
	if err != nil || bytes.Contains(raw, []byte("SWAPPED")) || bytes.Contains(raw, []byte(digest([]byte("SWAPPED")))) {
		t.Fatalf("%s %v", raw, err)
	}
}
