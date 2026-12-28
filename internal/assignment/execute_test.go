package assignment

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/archivefetch"
	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

func TestContinueLockAndSession(t *testing.T) {
	goal := Goal{From: "2026-01-01", To: "2026-01-02", Timezone: "UTC", Types: []string{}, Files: []string{}}
	p, f := Digests(goal)
	session := Session{Owner: 101, Account: "sample", Peer: 725, Build: "build1", ParametersDigest: p, FilesDigest: f}
	dates, err := archivecalendar.Parse(goal.From, goal.To, goal.Timezone)
	if err != nil {
		t.Fatal(err)
	}
	first, second := dates.Day(dates.First), dates.Day(dates.Last)
	rec := Record{Schema: Schema, Session: session, Goal: goal, State: "active", Completed: []archivecalendar.Interval{first}, Remaining: []archivecalendar.Interval{second}}
	tmp := t.TempDir()
	db := filepath.Join(tmp, "archive.sqlite")
	dir := filepath.Join(tmp, "plan")
	if _, err = planfile.Create(dir, RecordName, rec); err != nil {
		t.Fatal(err)
	}
	scope := archivedb.CoverageOptions{ChannelID: session.Peer, CoverageScope: archivedb.CoverageScope{OwnerID: session.Owner, Account: session.Account}, Window: archivedb.Window{From: goal.From, To: goal.From, Timezone: goal.Timezone}}
	a, err := archivedb.BeginFetchAt(t.Context(), db, scope, time.Unix(first.End, 0))
	if err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(tmp, "export.json")
	if err = os.WriteFile(input, []byte(`{"channel":"sample","channel_id":725,"from":"2026-01-01","to":"2026-01-01","timezone":"UTC","messages":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = a.Publish(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	opts := archivefetch.Options{DB: db, Account: session.Account, Channel: "sample", From: goal.From, To: goal.To, Timezone: goal.Timezone}
	called := false
	run := func(ctx context.Context, got archivefetch.Options, _ io.Writer) (*archivefetch.UpdateResult, error) {
		called = true
		if got.ExpectedOwner != "101" || got.ExpectedChannelID != 725 {
			t.Fatalf("unbound update: %+v", got)
		}
		return nil, context.Canceled
	}
	wrong := session
	wrong.Peer++
	if err = continueWith(t.Context(), dir, wrong, opts, io.Discard, run); err == nil || called {
		t.Fatal("wrong session executed", err)
	}
	bad := opts
	bad.To = goal.From
	if err = continueWith(t.Context(), dir, session, bad, io.Discard, run); err == nil || called {
		t.Fatal("wrong range executed", err)
	}
	if err = WithExclusive(t.Context(), dir, func() error {
		err := continueWith(t.Context(), dir, session, opts, io.Discard, run)
		if !errors.Is(err, ErrCompetitor) || called {
			t.Fatalf("competitor: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err = continueWith(t.Context(), dir, session, opts, io.Discard, run); !errors.Is(err, context.Canceled) || !called {
		t.Fatalf("cancel: %v, called %v", err, called)
	}
	result := Diagnose(t.Context(), dir, db, session, time.Now(), time.Minute)
	if result.Status != "resumable" || len(result.Record.Completed) != 1 || len(result.Record.Remaining) != 1 {
		t.Fatalf("lost progress: %+v", result)
	}
	// Simulate a crash after a day was published but before progress was saved.
	publishThenCancel := func(ctx context.Context, got archivefetch.Options, _ io.Writer) (*archivefetch.UpdateResult, error) {
		scope.Window.From, scope.Window.To = goal.To, goal.To
		a, err := archivedb.BeginFetchAt(ctx, db, scope, time.Unix(second.End, 0))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(input, []byte(`{"channel":"sample","channel_id":725,"from":"2026-01-02","to":"2026-01-02","timezone":"UTC","messages":[]}`), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Publish(ctx, input); err != nil {
			t.Fatal(err)
		}
		return nil, context.Canceled
	}
	if err := continueWith(t.Context(), dir, session, opts, io.Discard, publishThenCancel); !errors.Is(err, context.Canceled) {
		t.Fatalf("publish interrupted: %v", err)
	}
	result = Diagnose(t.Context(), dir, db, session, time.Now(), time.Minute)
	if result.Status != "resumable" || len(result.Record.Completed) != 2 || len(result.Record.Remaining) != 0 {
		t.Fatalf("published progress not recovered: %+v", result)
	}
	called = false
	if err := continueWith(t.Context(), dir, session, opts, io.Discard, run); err != nil || called {
		t.Fatalf("replayed completed archive: %v", err)
	}
	if err := continueWith(t.Context(), dir, session, opts, io.Discard, run); err != nil || called {
		t.Fatalf("repeated completed assignment: %v", err)
	}
	wrong = session
	wrong.Build = "other"
	if err := continueWith(t.Context(), dir, wrong, opts, io.Discard, run); err == nil || called {
		t.Fatalf("completed assignment accepted a different session: %v", err)
	}
	root, err := planfile.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = planfile.Write(root, ClaimName, Claim{Schema: Schema})
	root.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := continueWith(t.Context(), dir, session, opts, io.Discard, run); err == nil || called {
		t.Fatalf("completed assignment ignored a claim: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, ClaimName)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(db); err != nil {
		t.Fatal(err)
	}
	if err := continueWith(t.Context(), dir, session, opts, io.Discard, run); err == nil || called {
		t.Fatalf("completed assignment accepted missing archive: %v", err)
	}

}

func TestContinueStartsBeforeWholeGoalFileCatalogExists(t *testing.T) {
	goal := Goal{From: "2026-01-01", To: "2026-01-02", Timezone: "UTC", Types: []string{"photo"}, Files: []string{}}
	p, f := Digests(goal)
	session := Session{Owner: 101, Account: "sample", Peer: 725, Build: "build1", ParametersDigest: p, FilesDigest: f}
	tmp := t.TempDir()
	db, dir := filepath.Join(tmp, "archive.sqlite"), filepath.Join(tmp, "plan")
	if _, err := Create(dir, session, goal); err != nil {
		t.Fatal(err)
	}
	// Initialize the database with an unrelated peer, leaving this goal open.
	scope := archivedb.CoverageOptions{ChannelID: 999, CoverageScope: archivedb.CoverageScope{OwnerID: session.Owner, Account: session.Account}, Window: archivedb.Window{From: goal.From, To: goal.From, Timezone: goal.Timezone}}
	if _, err := archivedb.BeginFetchAt(t.Context(), db, scope, time.Now()); err != nil {
		t.Fatal(err)
	}
	opts := archivefetch.Options{DB: db, Account: session.Account, Channel: "sample", From: goal.From, To: goal.To, Timezone: goal.Timezone}
	called := false
	run := func(context.Context, archivefetch.Options, io.Writer) (*archivefetch.UpdateResult, error) {
		called = true
		return nil, context.Canceled
	}
	err := continueWith(t.Context(), dir, session, opts, io.Discard, run)
	if !called || !errors.Is(err, context.Canceled) {
		t.Fatalf("open goal did not start: called=%v, err=%v", called, err)
	}
}

func TestContinueReconcilesPartialFileCatalog(t *testing.T) {
	goal := Goal{From: "2026-01-01", To: "2026-01-02", Timezone: "UTC", Types: []string{"photo"}, Files: []string{}}
	p, f := Digests(goal)
	session := Session{Owner: 101, Account: "sample", Peer: 725, Build: "build1", ParametersDigest: p, FilesDigest: f}
	tmp := t.TempDir()
	db, dir := filepath.Join(tmp, "archive.sqlite"), filepath.Join(tmp, "plan")
	if _, err := Create(dir, session, goal); err != nil {
		t.Fatal(err)
	}
	dates, err := archivecalendar.Parse(goal.From, goal.From, goal.Timezone)
	if err != nil {
		t.Fatal(err)
	}
	day := dates.Bounds()
	scope := archivedb.CoverageOptions{ChannelID: session.Peer, CoverageScope: archivedb.CoverageScope{OwnerID: session.Owner, Account: session.Account}, Window: archivedb.Window{From: goal.From, To: goal.From, Timezone: goal.Timezone}}
	a, err := archivedb.BeginFetchAt(t.Context(), db, scope, time.Unix(day.End, 0))
	if err != nil {
		t.Fatal(err)
	}
	h, err := a.ChannelHistory(session.Peer, day.Start, day.End, func() time.Time { return time.Unix(day.End+1, 0) })
	if err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(tmp, "export.json")
	raw := []byte(`{"channel":"sample","channel_id":725,"from":"2026-01-01","to":"2026-01-01","timezone":"UTC","messages":[]}`)
	if err := os.WriteFile(input, raw, 0600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(raw)
	if _, err := h.Publish(t.Context(), input, fmt.Sprintf("%x", digest)); err != nil {
		t.Fatal(err)
	}
	opts := archivefetch.Options{DB: db, Account: session.Account, Channel: "sample", From: goal.From, To: goal.To, Timezone: goal.Timezone}
	called := false
	run := func(context.Context, archivefetch.Options, io.Writer) (*archivefetch.UpdateResult, error) {
		called = true
		return nil, context.Canceled
	}
	if err := continueWith(t.Context(), dir, session, opts, io.Discard, run); !errors.Is(err, context.Canceled) || !called {
		t.Fatalf("partial continuation: called=%v err=%v", called, err)
	}
	result := Diagnose(t.Context(), dir, db, session, time.Now(), time.Minute)
	if result.Status != "resumable" || len(result.Record.Completed) != 1 || len(result.Record.Remaining) != 1 {
		t.Fatalf("partial progress: %+v", result)
	}
	conn, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`DELETE FROM channel_manifests`); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	called = false
	if err := continueWith(t.Context(), dir, session, opts, io.Discard, run); err == nil || called {
		t.Fatalf("accepted damaged evidence: called=%v err=%v", called, err)
	}
}

func TestContinueFloodWaitPreservesPublishedHistory(t *testing.T) {
	goal := Goal{From: "2026-01-01", To: "2026-01-02", Timezone: "UTC", Types: []string{}, Files: []string{}}
	p, f := Digests(goal)
	session := Session{Owner: 101, Account: "sample", Peer: 725, Build: "build1", ParametersDigest: p, FilesDigest: f}
	tmp := t.TempDir()
	db := filepath.Join(tmp, "archive.sqlite")
	dir := filepath.Join(tmp, "assignment")
	if _, err := Create(dir, session, goal); err != nil {
		t.Fatal(err)
	}
	dates, _ := archivecalendar.Parse(goal.From, goal.To, goal.Timezone)
	first := dates.Day(dates.First)
	scope := archivedb.CoverageOptions{ChannelID: session.Peer, CoverageScope: archivedb.CoverageScope{OwnerID: session.Owner, Account: session.Account}, Window: archivedb.Window{From: goal.From, To: goal.From, Timezone: goal.Timezone}}
	// Initialize an unrelated scope so the first diagnosis has an archive snapshot.
	initial := scope
	initial.ChannelID = 999
	if _, err := archivedb.BeginFetchAt(t.Context(), db, initial, time.Now()); err != nil {
		t.Fatal(err)
	}
	opts := archivefetch.Options{DB: db, Account: session.Account, Channel: "sample", From: goal.From, To: goal.To, Timezone: goal.Timezone}
	flood := errors.New("FLOOD_WAIT_42")
	calls := 0
	run := func(ctx context.Context, _ archivefetch.Options, _ io.Writer) (*archivefetch.UpdateResult, error) {
		calls++
		attempt, err := archivedb.BeginFetchAt(ctx, db, scope, time.Unix(first.End, 0))
		if err != nil {
			t.Fatal(err)
		}
		input := filepath.Join(tmp, "export.json")
		if err = os.WriteFile(input, []byte(`{"channel":"sample","channel_id":725,"from":"2026-01-01","to":"2026-01-01","timezone":"UTC","messages":[]}`), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = attempt.Publish(ctx, input); err != nil {
			t.Fatal(err)
		}
		return &archivefetch.UpdateResult{}, flood
	}
	if err := continueWith(t.Context(), dir, session, opts, io.Discard, run); !errors.Is(err, flood) {
		t.Fatalf("flood: %v", err)
	}
	result := Diagnose(t.Context(), dir, db, session, time.Now(), time.Minute)
	if calls != 1 || result.Status != "resumable" || len(result.Record.Completed) != 1 || len(result.Record.Remaining) != 1 {
		t.Fatalf("progress: calls=%d result=%+v", calls, result)
	}
	before, err := os.ReadFile(filepath.Join(dir, RecordName))
	if err != nil {
		t.Fatal(err)
	}
	wrong := session
	wrong.Owner++
	if err = continueWith(t.Context(), dir, wrong, opts, io.Discard, run); err == nil || calls != 1 {
		t.Fatal("wrong session executed")
	}
	after, _ := os.ReadFile(filepath.Join(dir, RecordName))
	if string(before) != string(after) {
		t.Fatal("history changed after rejected attempt")
	}
}
