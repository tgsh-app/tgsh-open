package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/archivefetch"
	"github.com/tgsh-app/tgsh-open/internal/assignment"
)

func TestAssignmentCLISynthetic(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "assignment")
	db := filepath.Join(t.TempDir(), "archive.db")
	common := []string{"--dir", dir, "--db", db, "--account", "sample", "--expect-owner", "101", "--channel-id", "725", "--from", "2026-01-01", "--to", "2026-01-02", "--timezone", "UTC"}
	invoke := func(action string, flags []string) (int, assignmentReport, error) {
		var out bytes.Buffer
		code, err := run(t.Context(), append([]string{"assignment", action}, flags...), &out, &bytes.Buffer{})
		var report assignmentReport
		if e := json.Unmarshal(out.Bytes(), &report); e != nil {
			t.Fatalf("%s: %v: %s", action, e, out.String())
		}
		return code, report, err
	}
	if code, _, err := invoke("create", common); code != 0 || err != nil {
		t.Fatalf("create: %d %v", code, err)
	}
	before, err := os.ReadFile(filepath.Join(dir, assignment.RecordName))
	if err != nil {
		t.Fatal(err)
	}
	wrong := append([]string{}, common...)
	wrong[7] = "102"
	if code, report, _ := invoke("continue", append(wrong, "--channel", "sample")); code == 0 || !strings.Contains(report.Reason, "mismatch") {
		t.Fatalf("wrong session: %+v", report)
	}
	wrong = append([]string{}, common...)
	wrong[13] = "2026-01-03"
	if code, report, _ := invoke("continue", append(wrong, "--channel", "sample")); code == 0 || !strings.Contains(report.Reason, "mismatch") {
		t.Fatalf("wrong range: %+v", report)
	}
	after, _ := os.ReadFile(filepath.Join(dir, assignment.RecordName))
	if !bytes.Equal(before, after) {
		t.Fatal("rejected attempts changed assignment")
	}
	// Altering the saved goal without its independent binding must stop execution.
	tampered := bytes.Replace(before, []byte("2026-01-02"), []byte("2026-01-03"), 1)
	if bytes.Equal(before, tampered) {
		t.Fatal("test did not change record")
	}
	if err := os.WriteFile(filepath.Join(dir, assignment.RecordName), tampered, 0600); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := invoke("continue", append(common, "--channel", "sample")); code == 0 {
		t.Fatal("accepted substituted goal")
	}
	if err := os.WriteFile(filepath.Join(dir, assignment.RecordName), before, 0600); err != nil {
		t.Fatal(err)
	}
	if code, report, err := invoke("cancel", common); code != 0 || err != nil || report.After.Status != "cancelled" {
		t.Fatalf("cancel: %+v %v", report, err)
	}
	if code, _, _ := invoke("continue", append(common, "--channel", "sample")); code == 0 {
		t.Fatal("cancelled assignment continued")
	}
}

func TestAssignmentCLIRetainsUpdateReportOnFlood(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "task")
	db := filepath.Join(t.TempDir(), "archive.db")
	flags := []string{"--dir", dir, "--db", db, "--account", "sample", "--expect-owner", "101", "--channel-id", "725", "--from", "2026-01-01", "--to", "2026-01-02", "--timezone", "UTC"}
	var out bytes.Buffer
	if code, err := run(t.Context(), append([]string{"assignment", "create"}, flags...), &out, io.Discard); code != 0 || err != nil {
		t.Fatal(code, err)
	}
	old := continueAssignment
	defer func() { continueAssignment = old }()
	continueAssignment = func(context.Context, string, assignment.Session, archivefetch.Options, io.Writer) (*archivefetch.UpdateResult, error) {
		return &archivefetch.UpdateResult{Completed: []archivedb.Window{{From: "2026-01-01", To: "2026-01-01", Timezone: "UTC"}}, Remaining: []archivedb.Window{{From: "2026-01-02", To: "2026-01-02", Timezone: "UTC"}}}, errors.New("Telegram requested a flood wait of 42s")
	}
	out.Reset()
	code, err := run(t.Context(), append(append([]string{"assignment", "continue"}, flags...), "--channel", "sample"), &out, io.Discard)
	var report assignmentReport
	if e := json.Unmarshal(out.Bytes(), &report); e != nil {
		t.Fatal(e)
	}
	if code == 0 || err == nil || !strings.Contains(report.Reason, "flood wait") || report.Update == nil || len(report.Update.Completed) != 1 || len(report.Update.Remaining) != 1 {
		t.Fatalf("code=%d err=%v report=%+v", code, err, report)
	}
}
