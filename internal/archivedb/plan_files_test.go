package archivedb

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"math"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/archiveplan"
)

func planFileArchive(t *testing.T, outcome string) (string, PlanOptions, CoverageObservation) {
	t.Helper()
	opts := historyOptions()
	opts.ChannelID, opts.OwnerID = 9007199254740993, 9007199254740995
	opts.Types = []string{"photo", "document"}
	dates, err := opts.Window.parse()
	if err != nil {
		t.Fatal(err)
	}
	b := dates.Bounds()
	path := filepath.Join(t.TempDir(), "PRIVATE.sqlite")
	o := CoverageObservation{ID: "PRIVATE-pass", ChannelID: opts.ChannelID, Source: gotd, CoverageScope: opts.CoverageScope, Origin: "live",
		RangeOrigin: "request", Window: opts.Window, Interval: &b, StartedAt: b.End, FinishedAt: b.End + 1, Outcome: outcome}
	err = importTransaction(t.Context(), path, func(tx *sql.Tx) error {
		if err := writeChannel(t.Context(), tx, opts.ChannelID, ChannelSource{Source: gotd, Name: "PRIVATE", From: opts.From, To: opts.To, Timezone: opts.Timezone}); err != nil {
			return err
		}
		return writeCoverage(t.Context(), tx, o)
	})
	if err != nil {
		t.Fatal(err)
	}
	return path, opts, o
}

func TestArchivePlanFileScope(t *testing.T) {
	path, opts, pass := planFileArchive(t, "complete")
	ctx := t.Context()
	b := pass.Interval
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
			{opts.ChannelID, opts.OwnerID, 1, b.Start, "document", stored, "9007199254740997"},
			{opts.ChannelID, opts.OwnerID, 1, b.Start, "document", stored, "9007199254740997"},  // replay
			{opts.ChannelID, opts.OwnerID, 2, b.Start, "document", stored, "9007199254740997"},  // identical digest, other message
			{opts.ChannelID, opts.OwnerID, 1, b.Start, "document", missing, "9007199254740998"}, // different revision
			{opts.ChannelID, opts.OwnerID, 3, b.End - 1, "photo", stored, "2"},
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
		!slices.Equal(p.Files, []archiveplan.FileSummary{{Type: "photo", Verified: 1}, {Type: "document", Verified: 2, Missing: 1}}) ||
		len(p.Actions) != 1 || p.Actions[0].Kind != "verify" || len(p.Actions[0].Files) != 1 {
		t.Fatalf("%s %+v", p.Decision, p.Details)
	}
	raw, err := json.Marshal(p)
	if err != nil || bytes.Contains(raw, []byte("PRIVATE")) || bytes.Contains(raw, []byte("9007199254740998")) || bytes.Contains(raw, []byte(digest([]byte("PRIVATE")))) {
		t.Fatalf("%s %v", raw, err)
	}
	opts.Types = []string{"photo"}
	if p := PlanHistory(ctx, path, opts); p.Decision != "verify" || len(p.Files) != 1 || p.Files[0].Verified != 1 || slices.Contains(p.Reasons, "missing") {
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
	// The same owner used two labels over the same dates. The feed
	// cannot establish which account supplied an attachment.
	pass.Account, pass.ID = "other", "other"
	if err := transaction(ctx, path, "rw", false, func(tx *sql.Tx) error { return writeCoverage(ctx, tx, pass) }); err != nil {
		t.Fatal(err)
	}
	if p := PlanHistory(ctx, path, opts); p.History != "complete" || p.Decision != "verify" || p.Files[0].Verified != 0 {
		t.Fatal(p)
	}
}

func TestArchivePlanStoredBytes(t *testing.T) {
	path, opts, pass := planFileArchive(t, "complete")
	ctx := t.Context()
	opts.Types = []string{"document"}
	err := transaction(ctx, path, "rw", false, func(tx *sql.Tx) error {
		for i, s := range []string{"", "lost", "hash", "size", "unknown", "swapped"} {
			data := []byte(s)
			size := int64(len(data))
			o := Observation{Source: gotd, Date: pass.Interval.Start, Media: "document", Attachment: &Attachment{Kind: "document", Status: stored, SHA256: digest(data), Size: &size, MediaID: "123"}}
			if err := writeMessage(ctx, tx, archiveTarget{channel: opts.ChannelID}, opts.OwnerID, int64(i+1), o, data); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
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
		UPDATE message_observations SET size=1 WHERE message_id=4;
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
		p.Files[0] != (archiveplan.FileSummary{Type: "document", Verified: 1, Missing: 1, Damaged: 2, Unverified: 2}) ||
		len(p.Actions) != 1 || p.Actions[0].Kind != "verify" || len(p.Actions[0].Files) != 2 {
		t.Fatalf("%s %+v", p.Decision, p.Details)
	}
	// Remove the two inconclusive metadata cases. The remaining known
	// losses cannot be fixed by retrying the same verification or backfill.
	if err := transaction(ctx, path, "rw", false, func(tx *sql.Tx) error {
		_, err := tx.Exec("DELETE FROM observation_feed WHERE message_id IN (5,6)")
		return err
	}); err != nil {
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
	path, opts, pass := planFileArchive(t, "saved")
	ctx := t.Context()
	err := transaction(ctx, path, "rw", false, func(tx *sql.Tx) error {
		for _, id := range []int64{1, 2, 3, math.MaxInt32 + 1} {
			a := &Attachment{Kind: "document", MediaID: "-9007199254740997", Status: omitted}
			switch id {
			case 2:
				a.MediaID = ""
			case 3:
				size := int64(MaxAttachmentBytes + 1)
				a.Size = &size
			}
			o := Observation{Source: gotd, Date: pass.Interval.Start, Media: a.Kind, Attachment: a}
			if err := writeMessage(ctx, tx, archiveTarget{channel: opts.ChannelID}, opts.OwnerID, id, o, nil); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	p := PlanHistory(ctx, path, opts)
	if p.Decision != "work" || p.Files[1].Missing != 4 || p.Files[1].Unavailable != 0 || len(p.Actions) != 3 ||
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
	path, opts, _ := planFileArchive(t, "empty")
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
	path, opts, pass := planFileArchive(t, "saved")
	ctx := t.Context()
	err := transaction(ctx, path, "rw", false, func(tx *sql.Tx) error {
		for i, variant := range []string{"messageMediaContact", "messageMediaPhoto"} {
			o := Observation{Source: gotd, Date: pass.Interval.Start, Media: unsupported, Attachment: &Attachment{Kind: unsupported, Status: unsupported, UnsupportedType: variant}}
			if err := writeMessage(ctx, tx, archiveTarget{channel: opts.ChannelID}, opts.OwnerID, int64(i+1), o, nil); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	p := PlanHistory(ctx, path, opts)
	if p.Decision != "verify" || !slices.Contains(p.Reasons, "unsupported") || len(p.Actions) != 1 || p.Actions[0].Kind != "verify" ||
		!slices.Equal(p.Files, []archiveplan.FileSummary{{Type: "photo", Unverified: 1}, {Type: "document"}}) {
		t.Fatalf("%s %+v", p.Decision, p.Details)
	}
}
