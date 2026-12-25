package assignment

import (
	"context"
	"errors"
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

}
