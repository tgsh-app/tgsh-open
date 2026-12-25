package assignment

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

func TestCreate(t *testing.T) {
	goal := Goal{From: "2026-03-28", To: "2026-03-30", Timezone: "Europe/Berlin", Types: []string{}, Files: []string{}}
	p, f := Digests(goal)
	s := Session{Owner: 1, Peer: 2, Account: "test", Build: "v1", ParametersDigest: p, FilesDigest: f}
	dir := filepath.Join(t.TempDir(), "assignment")
	digest, err := Create(dir, s, goal)
	if err != nil {
		t.Fatal(err)
	}
	root, err := planfile.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var rec Record
	got, err := planfile.Read(root, RecordName, &rec)
	if err != nil {
		t.Fatal(err)
	}
	dates, _ := archivecalendar.Parse(goal.From, goal.To, goal.Timezone)
	if got != digest || !validRecord(rec) || rec.State != "active" || len(rec.Completed) != 0 || len(rec.Remaining) != 1 || rec.Remaining[0] != dates.Bounds() {
		t.Fatalf("unexpected saved assignment: %+v", rec)
	}
	if _, err := Create(dir, s, goal); err == nil {
		t.Fatal("overwrote existing assignment")
	}
	bad := s
	bad.Peer = 0
	invalidDir := filepath.Join(t.TempDir(), "invalid")
	if _, err := Create(invalidDir, bad, goal); err == nil {
		t.Fatal("accepted invalid session")
	}
	if _, err := os.Lstat(invalidDir); !os.IsNotExist(err) {
		t.Fatalf("invalid assignment created directory: %v", err)
	}
	goal.Files = []string{"changed"}
	if _, err := Create(invalidDir, s, goal); err == nil {
		t.Fatal("accepted mismatched goal digest")
	}
}
