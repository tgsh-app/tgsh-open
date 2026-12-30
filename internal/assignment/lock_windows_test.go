//go:build windows

package assignment

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/archivefetch"
	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

// The holder child re-executes the test binary of the running test with these
// variables. Every test is therefore reproducible offline with two real
// processes and no Telegram or network.
const (
	lockTestDir  = "TGSH_ASSIGNMENT_LOCK_TEST_DIR"
	lockTestDB   = "TGSH_ASSIGNMENT_LOCK_TEST_DB"
	lockTestMode = "TGSH_ASSIGNMENT_LOCK_TEST_MODE"
)

type lockFixture struct {
	dir     string
	db      string
	session Session
	goal    Goal
	opts    archivefetch.Options
	first   archivecalendar.Interval
	second  archivecalendar.Interval
}

// newLockFixture saves an assignment whose first day is confirmed by archive
// evidence and whose second day is still remaining.
func newLockFixture(t *testing.T) *lockFixture {
	t.Helper()
	goal := Goal{From: "2026-01-01", To: "2026-01-02", Timezone: "UTC", Types: []string{}, Files: []string{}}
	p, f := Digests(goal)
	session := Session{Owner: 101, Account: "sample", Peer: 725, Build: "build1", ParametersDigest: p, FilesDigest: f}
	dates, err := archivecalendar.Parse(goal.From, goal.To, goal.Timezone)
	if err != nil {
		t.Fatal(err)
	}
	first, second := dates.Day(dates.First), dates.Day(dates.Last)
	tmp := t.TempDir()
	fixture := &lockFixture{
		dir:     filepath.Join(tmp, "assignment"),
		db:      filepath.Join(tmp, "archive.sqlite"),
		session: session,
		goal:    goal,
		first:   first,
		second:  second,
	}
	fixture.opts = archivefetch.Options{DB: fixture.db, Account: session.Account, Channel: "sample", From: goal.From, To: goal.To, Timezone: goal.Timezone}
	rec := Record{Schema: Schema, Session: session, Goal: goal, State: "active",
		Completed: []archivecalendar.Interval{first}, Remaining: []archivecalendar.Interval{second}}
	if _, err := planfile.Create(fixture.dir, RecordName, rec); err != nil {
		t.Fatal(err)
	}
	fixture.publish(t, t.Context(), fixture.first)
	return fixture
}

// fixtureFromEnv rebuilds the same deterministic fixture in the holder child.
func fixtureFromEnv(t *testing.T) *lockFixture {
	t.Helper()
	goal := Goal{From: "2026-01-01", To: "2026-01-02", Timezone: "UTC", Types: []string{}, Files: []string{}}
	p, f := Digests(goal)
	session := Session{Owner: 101, Account: "sample", Peer: 725, Build: "build1", ParametersDigest: p, FilesDigest: f}
	dates, err := archivecalendar.Parse(goal.From, goal.To, goal.Timezone)
	if err != nil {
		t.Fatal(err)
	}
	db := os.Getenv(lockTestDB)
	return &lockFixture{
		dir:     os.Getenv(lockTestDir),
		db:      db,
		session: session,
		goal:    goal,
		opts:    archivefetch.Options{DB: db, Account: session.Account, Channel: "sample", From: goal.From, To: goal.To, Timezone: goal.Timezone},
		first:   dates.Day(dates.First),
		second:  dates.Day(dates.Last),
	}
}

// publish confirms one civil day in the archive database.
func (f *lockFixture) publish(t *testing.T, ctx context.Context, day archivecalendar.Interval) {
	t.Helper()
	date := time.Unix(day.Start, 0).UTC().Format("2006-01-02")
	scope := archivedb.CoverageOptions{ChannelID: f.session.Peer,
		CoverageScope: archivedb.CoverageScope{OwnerID: f.session.Owner, Account: f.session.Account},
		Window:        archivedb.Window{From: date, To: date, Timezone: f.goal.Timezone}}
	attempt, err := archivedb.BeginFetchAt(ctx, f.db, scope, time.Unix(day.End, 0))
	if err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(filepath.Dir(f.db), "export-"+date+".json")
	raw := []byte(fmt.Sprintf(`{"channel":"sample","channel_id":725,"from":%q,"to":%q,"timezone":"UTC","messages":[]}`, date, date))
	if err := os.WriteFile(input, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := attempt.Publish(ctx, input); err != nil {
		t.Fatal(err)
	}
}

// finishUpdate publishes the remaining day and reports success.
func (f *lockFixture) finishUpdate(t *testing.T) updateFunc {
	return func(ctx context.Context, _ archivefetch.Options, _ io.Writer) (*archivefetch.UpdateResult, error) {
		f.publish(t, ctx, f.second)
		return &archivefetch.UpdateResult{}, nil
	}
}

// runLockedContinue is the holder child: it prints "locked" and waits while
// the exclusive lock is held across update, reconciliation and the final
// record write of a continuation.
func runLockedContinue(t *testing.T) {
	t.Helper()
	f := fixtureFromEnv(t)
	err := continueWith(t.Context(), f.dir, f.session, f.opts, io.Discard,
		func(ctx context.Context, _ archivefetch.Options, _ io.Writer) (*archivefetch.UpdateResult, error) {
			fmt.Println("locked")
			if _, err := bufio.NewReader(os.Stdin).ReadByte(); err != nil {
				return nil, err
			}
			f.publish(t, ctx, f.second)
			return &archivefetch.UpdateResult{}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
}

// startLockedChild starts the holder process and returns once it holds the
// lock. Writing one byte to its input releases it.
func startLockedChild(t *testing.T, f *lockFixture) (*exec.Cmd, io.WriteCloser, *bufio.Reader) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), lockTestDir+"="+f.dir, lockTestDB+"="+f.db, lockTestMode+"=continue")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(out)
	line, err := reader.ReadString('\n')
	if err != nil || line != "locked\n" {
		cmd.Process.Kill()
		cmd.Wait()
		t.Fatalf("holder: %q %v", line, err)
	}
	return cmd, input, reader
}

func recordBytes(t *testing.T, dir string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, RecordName))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func entryNames(t *testing.T, dir string) []byte {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []byte
	for _, entry := range entries {
		names = append(names, []byte(entry.Name()+"\n")...)
	}
	return names
}

// TestWindowsExclusiveTwoProcesses runs continuation in one real process and
// competition in another. The competitor is refused without side effects and
// the holder reaches update, reconciliation and the final state write under
// the held lock.
func TestWindowsExclusiveTwoProcesses(t *testing.T) {
	if os.Getenv(lockTestMode) != "" {
		runLockedContinue(t)
		return
	}
	f := newLockFixture(t)
	cmd, input, _ := startLockedChild(t, f)
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	// A different assignment shares no lock and enters while the hold lasts.
	other := newLockFixture(t)
	called := false
	if err := WithExclusive(t.Context(), other.dir, func() error { called = true; return nil }); err != nil || !called {
		t.Fatalf("another assignment was blocked: err=%v called=%v", err, called)
	}
	before, names := recordBytes(t, f.dir), entryNames(t, f.dir)
	called = false
	if err := WithExclusive(t.Context(), f.dir, func() error { called = true; return nil }); !errors.Is(err, ErrCompetitor) || called {
		t.Fatalf("competitor: called=%v err=%v", called, err)
	}
	if err := Cancel(t.Context(), f.dir, f.session); !errors.Is(err, ErrCompetitor) {
		t.Fatalf("competitor cancel: %v", err)
	}
	if !bytes.Equal(before, recordBytes(t, f.dir)) || !bytes.Equal(names, entryNames(t, f.dir)) {
		t.Fatal("competitor changed the assignment directory")
	}
	if _, err := input.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	result := Inspect(t.Context(), f.dir, f.db, f.session, time.Now(), time.Minute)
	if result.Status != "completed" || result.Record == nil || result.Record.State != "completed" ||
		len(result.Record.Completed) != 2 || len(result.Record.Remaining) != 0 {
		t.Fatalf("holder did not finish under the lock: %+v", result)
	}
	if result.Record.Completed[0] != f.first || result.Record.Completed[1] != f.second {
		t.Fatalf("confirmed progress lost: %+v", result.Record.Completed)
	}
}

// TestWindowsExclusiveCrashRelease kills the holder without unlocking and
// shows that the next process enters safely, keeps the confirmed progress and
// never reports unsaved work as done.
func TestWindowsExclusiveCrashRelease(t *testing.T) {
	if os.Getenv(lockTestMode) != "" {
		runLockedContinue(t)
		return
	}
	f := newLockFixture(t)
	cmd, _, _ := startLockedChild(t, f)
	before := recordBytes(t, f.dir)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("holder was not killed")
	}
	probe := errors.New("probe")
	called := false
	if err := WithExclusive(t.Context(), f.dir, func() error { called = true; return probe }); !errors.Is(err, probe) || !called {
		t.Fatalf("lock not released by the crash: called=%v err=%v", called, err)
	}
	if !bytes.Equal(before, recordBytes(t, f.dir)) {
		t.Fatal("unsaved work was reported as done")
	}
	result := Diagnose(t.Context(), f.dir, f.db, f.session, time.Now(), time.Minute)
	if result.Status != "resumable" || len(result.Record.Completed) != 1 || len(result.Record.Remaining) != 1 {
		t.Fatalf("confirmed progress lost: %+v", result)
	}
	if err := continueWith(t.Context(), f.dir, f.session, f.opts, io.Discard, f.finishUpdate(t)); err != nil {
		t.Fatal(err)
	}
	result = Inspect(t.Context(), f.dir, f.db, f.session, time.Now(), time.Minute)
	if result.Status != "completed" || result.Record.State != "completed" || len(result.Record.Completed) != 2 {
		t.Fatalf("continuation after the crash failed: %+v", result)
	}
}

// TestWindowsExclusivePathReplacement refuses a renamed or replaced
// assignment directory: no write reaches the substituted path and the
// original assignment keeps its state.
func TestWindowsExclusivePathReplacement(t *testing.T) {
	if os.Getenv(lockTestMode) != "" {
		runLockedContinue(t)
		return
	}
	t.Run("hard-linked lock", func(t *testing.T) {
		f := newLockFixture(t)
		target := filepath.Join(f.dir, "unrelated")
		if err := os.WriteFile(target, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(target, filepath.Join(f.dir, lockName)); err != nil {
			t.Fatal(err)
		}
		if err := WithExclusive(t.Context(), f.dir, func() error { t.Fatal("entered using a hard link"); return nil }); err == nil {
			t.Fatal("accepted hard-linked lock")
		}
		if data, err := os.ReadFile(target); err != nil || len(data) != 0 {
			t.Fatal("unrelated file modified", err)
		}
	})
	f := newLockFixture(t)
	cmd, input, _ := startLockedChild(t, f)
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	// While the lock is held the directory cannot be renamed or replaced.
	moved := f.dir + ".moved"
	if err := os.Rename(f.dir, moved); err == nil {
		t.Fatal("assignment directory was renamed while locked")
	}
	before := recordBytes(t, f.dir)
	if err := Cancel(t.Context(), f.dir, f.session); !errors.Is(err, ErrCompetitor) {
		t.Fatalf("cancel during hold: %v", err)
	}
	if !bytes.Equal(before, recordBytes(t, f.dir)) {
		t.Fatal("refused attempt changed the assignment")
	}
	if _, err := input.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	// A copied directory keeps the identity of its source and is refused.
	original := recordBytes(t, f.dir)
	lock, err := os.ReadFile(filepath.Join(f.dir, lockName))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.dir, moved); err != nil {
		t.Fatal(err)
	}
	decoy := f.dir
	if _, err := Create(decoy, f.session, f.goal); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(decoy, RecordName), original, 0600); err != nil {
		t.Fatal(err)
	}
	root, err := planfile.Open(decoy)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	copyLock, err := planfile.CreateRecord(root, lockName)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := copyLock.Write(lock)
	if err := errors.Join(writeErr, copyLock.Close()); err != nil {
		t.Fatal(err)
	}
	if err := Cancel(t.Context(), decoy, f.session); !errors.Is(err, errDirectoryChanged) {
		t.Fatalf("replaced directory: %v", err)
	}
	if !bytes.Equal(original, recordBytes(t, f.dir)) {
		t.Fatal("replaced directory was written")
	}
	if !bytes.Equal(original, recordBytes(t, moved)) {
		t.Fatal("original assignment was changed")
	}
}

// TestWindowsExclusiveContextCancel keeps completed and confirmed progress
// across a cancelled context, an interrupted update and their retries, and
// releases the lock for the next process.
func TestWindowsExclusiveContextCancel(t *testing.T) {
	f := newLockFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	called := false
	if err := WithExclusive(ctx, f.dir, func() error { called = true; return nil }); !errors.Is(err, context.Canceled) || called {
		t.Fatalf("cancelled entry: called=%v err=%v", called, err)
	}
	flood := errors.New("FLOOD_WAIT_42")
	if err := continueWith(t.Context(), f.dir, f.session, f.opts, io.Discard,
		func(context.Context, archivefetch.Options, io.Writer) (*archivefetch.UpdateResult, error) {
			return &archivefetch.UpdateResult{}, flood
		}); !errors.Is(err, flood) {
		t.Fatalf("flood: %v", err)
	}
	result := Diagnose(t.Context(), f.dir, f.db, f.session, time.Now(), time.Minute)
	if result.Status != "resumable" || len(result.Record.Completed) != 1 || len(result.Record.Remaining) != 1 {
		t.Fatalf("progress lost on FloodWait: %+v", result)
	}
	// A cancelled update that already published its window must not lose it.
	publishThenCancel := func(ctx context.Context, _ archivefetch.Options, _ io.Writer) (*archivefetch.UpdateResult, error) {
		f.publish(t, ctx, f.second)
		return nil, context.Canceled
	}
	if err := continueWith(t.Context(), f.dir, f.session, f.opts, io.Discard, publishThenCancel); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	result = Diagnose(t.Context(), f.dir, f.db, f.session, time.Now(), time.Minute)
	if result.Status != "resumable" || len(result.Record.Completed) != 2 || len(result.Record.Remaining) != 0 {
		t.Fatalf("published progress not recovered: %+v", result)
	}
	probe := errors.New("probe")
	if err := WithExclusive(t.Context(), f.dir, func() error { return probe }); !errors.Is(err, probe) {
		t.Fatalf("lock not released after cancellation: %v", err)
	}
	if err := continueWith(t.Context(), f.dir, f.session, f.opts, io.Discard, f.finishUpdate(t)); err != nil {
		t.Fatal(err)
	}
	result = Inspect(t.Context(), f.dir, f.db, f.session, time.Now(), time.Minute)
	if result.Status != "completed" || result.Record.State != "completed" || len(result.Record.Completed) != 2 {
		t.Fatalf("repeated continuation failed: %+v", result)
	}
}

// TestWindowsExclusiveLegacyClaim refuses a claim even with an expired
// heartbeat, exactly like the Unix protocol.
func TestWindowsExclusiveLegacyClaim(t *testing.T) {
	f := newLockFixture(t)
	root, err := planfile.Open(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := planfile.Read(root, RecordName, &Record{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := planfile.Write(root, ClaimName, Claim{Schema: Schema, AssignmentDigest: digest,
		Heartbeat: time.Now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	root.Close()
	before := recordBytes(t, f.dir)
	called := false
	run := func(context.Context, archivefetch.Options, io.Writer) (*archivefetch.UpdateResult, error) {
		called = true
		return nil, nil
	}
	if err := continueWith(t.Context(), f.dir, f.session, f.opts, io.Discard, run); err == nil || called {
		t.Fatalf("stale claim was taken over: %v", err)
	}
	if err := Cancel(t.Context(), f.dir, f.session); err == nil {
		t.Fatal("cancel ignored the claim")
	}
	if !bytes.Equal(before, recordBytes(t, f.dir)) {
		t.Fatal("refused claim attempt changed the assignment")
	}
}

// TestWindowsExclusiveUnixParity keeps the protocol semantics of the Unix
// implementation: nesting is refused, release admits the next caller and a
// cancelled context never runs the callback.
func TestWindowsExclusiveUnixParity(t *testing.T) {
	f := newLockFixture(t)
	dir := f.dir
	called := false
	err := WithExclusive(t.Context(), dir, func() error {
		err := WithExclusive(t.Context(), dir, func() error { called = true; return nil })
		if !errors.Is(err, ErrCompetitor) || called {
			t.Fatalf("competitor: called=%v err=%v", called, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := WithExclusive(t.Context(), dir, func() error { called = true; return nil }); err != nil || !called {
		t.Fatalf("released: called=%v err=%v", called, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	called = false
	if err := WithExclusive(ctx, dir, func() error { called = true; return nil }); !errors.Is(err, context.Canceled) || called {
		t.Fatalf("cancelled: called=%v err=%v", called, err)
	}
}
