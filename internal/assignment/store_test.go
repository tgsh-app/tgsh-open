package assignment

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

func TestReplaceRecord(t *testing.T) {
	dates, err := archivecalendar.Parse("2026-01-01", "2026-01-02", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	goal := Goal{From: "2026-01-01", To: "2026-01-02", Timezone: "UTC", Types: []string{}, Files: []string{}}
	p, f := Digests(goal)
	rec := Record{Schema: Schema, Session: Session{Owner: 1, Peer: 2, Account: "test", Build: "1", ParametersDigest: p, FilesDigest: f}, Goal: goal, State: "active", Completed: []archivecalendar.Interval{}, Remaining: []archivecalendar.Interval{dates.Bounds()}}
	dir := filepath.Join(t.TempDir(), "plan")
	digest, err := planfile.Create(dir, RecordName, rec)
	if err != nil {
		t.Fatal(err)
	}
	root, err := planfile.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	updated := rec
	updated.State = "failed"
	if err := replaceRecord(root, "stale", updated); !errors.Is(err, errRecordChanged) {
		t.Fatalf("stale digest: %v", err)
	}
	var got Record
	if _, err := planfile.Read(root, RecordName, &got); err != nil || got.State != "active" {
		t.Fatalf("old record: %+v %v", got, err)
	}
	if err := replaceRecord(root, digest, updated); err != nil {
		t.Fatal(err)
	}
	if _, err := planfile.Read(root, RecordName, &got); err != nil || got.State != "failed" {
		t.Fatalf("new record: %+v %v", got, err)
	}
	if err := replaceRecord(root, digest, rec); !errors.Is(err, errRecordChanged) {
		t.Fatalf("old digest: %v", err)
	}
}
