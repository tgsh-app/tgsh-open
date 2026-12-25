package assignment

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

func TestDiagnose(t *testing.T) {
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	dates, err := archivecalendar.Parse("2026-01-01", "2026-01-02", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	first := dates.Day(dates.First)
	second := dates.Day(dates.Last)
	goal := Goal{From: "2026-01-01", To: "2026-01-02", Timezone: "UTC", Types: []string{}, Files: []string{"source"}}
	p, f := Digests(goal)
	session := Session{Owner: 101, Account: "sample", Peer: 725, Build: "build1", ParametersDigest: p, FilesDigest: f}
	rec := Record{Schema: Schema, Session: session, Goal: goal, State: "active", Completed: []archivecalendar.Interval{first}, Remaining: []archivecalendar.Interval{second}}
	tmp := t.TempDir()
	db := filepath.Join(tmp, "archive.sqlite")
	scope := archivedb.CoverageOptions{ChannelID: 725, CoverageScope: archivedb.CoverageScope{OwnerID: 101, Account: "sample"}, Window: archivedb.Window{From: goal.From, To: goal.From, Timezone: "UTC"}}
	attempt, err := archivedb.BeginFetchAt(t.Context(), db, scope, time.Unix(first.End, 0))
	if err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(tmp, "export.json")
	if err = os.WriteFile(input, []byte(`{"channel":"sample","channel_id":725,"from":"2026-01-01","to":"2026-01-01","timezone":"UTC","messages":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = attempt.Publish(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T, r Record, s Session, claim *Claim, want, reason string) {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "plan")
		digest, err := planfile.Create(dir, RecordName, r)
		if err != nil {
			t.Fatal(err)
		}
		if claim != nil {
			copy := *claim
			if copy.AssignmentDigest == "" {
				copy.AssignmentDigest = digest
			}
			root, err := planfile.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			_, err = planfile.Write(root, ClaimName, copy)
			root.Close()
			if err != nil {
				t.Fatal(err)
			}
		}
		got := Diagnose(t.Context(), dir, db, s, now, time.Minute)
		if got.Status != want || got.Reason != reason || got.Record == nil {
			t.Fatalf("got %+v want %s/%s", got, want, reason)
		}
		if want == "resumable" && (got.Archive == nil || len(got.Archive.Covered) != 1 || got.Record.Remaining[0] != second) {
			t.Fatalf("missing snapshot: %+v", got)
		}
	}
	t.Run("confirmed", func(t *testing.T) { check(t, rec, session, nil, "resumable", "") })
	t.Run("fresh claim", func(t *testing.T) {
		check(t, rec, session, &Claim{Schema: Schema, Heartbeat: now.Add(-time.Second)}, "blocked_by_competitor", "")
	})
	t.Run("stale claim", func(t *testing.T) {
		check(t, rec, session, &Claim{Schema: Schema, Heartbeat: now.Add(-time.Minute)}, "resumable", "")
	})
	t.Run("future claim", func(t *testing.T) {
		check(t, rec, session, &Claim{Schema: Schema, Heartbeat: now.Add(time.Second)}, "unavailable", "invalid_claim")
	})
	t.Run("wrong claim", func(t *testing.T) {
		check(t, rec, session, &Claim{Schema: Schema, Heartbeat: now, AssignmentDigest: "wrong"}, "unavailable", "invalid_claim")
	})
	t.Run("cancel", func(t *testing.T) { r := rec; r.State = "cancelled"; check(t, r, session, nil, "cancelled", "") })
	t.Run("schema", func(t *testing.T) {
		r := rec
		r.Schema = "future"
		check(t, r, session, nil, "version_mismatch", "schema")
	})
	t.Run("build", func(t *testing.T) { s := session; s.Build = "new"; check(t, rec, s, nil, "version_mismatch", "build") })
	for _, tc := range []struct {
		name   string
		mutate func(*Session)
	}{{"owner", func(s *Session) { s.Owner++ }}, {"peer", func(s *Session) { s.Peer++ }}, {"account", func(s *Session) { s.Account = "other" }}, {"files", func(s *Session) { s.FilesDigest = "other" }}} {
		t.Run(tc.name, func(t *testing.T) {
			s := session
			tc.mutate(&s)
			check(t, rec, s, nil, "unavailable", "session_mismatch")
		})
	}
	for _, tc := range []struct {
		name   string
		mutate func(*Record)
	}{
		{"duplicate", func(r *Record) { r.Completed = append(r.Completed, first) }},
		{"missing window", func(r *Record) { r.Remaining = []archivecalendar.Interval{} }},
		{"bad boundary", func(r *Record) { r.Remaining = []archivecalendar.Interval{{Start: second.Start, End: second.End - 1}} }},
		{"missing progress", func(r *Record) { r.Completed = nil }},
		{"duplicate files", func(r *Record) { r.Goal.Files = []string{"source", "source"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := rec
			tc.mutate(&r)
			check(t, r, session, nil, "unavailable", "invalid_assignment")
		})
	}
	t.Run("archive ahead", func(t *testing.T) {
		r := rec
		r.Completed = []archivecalendar.Interval{}
		r.Remaining = []archivecalendar.Interval{first, second}
		check(t, r, session, nil, "unavailable", "archive_ahead_of_progress")
	})
	t.Run("reconcile covered day under lock", func(t *testing.T) {
		r := rec
		r.Completed = []archivecalendar.Interval{}
		r.Remaining = []archivecalendar.Interval{{Start: first.Start, End: second.End}}
		dir := filepath.Join(t.TempDir(), "plan")
		if _, err := planfile.Create(dir, RecordName, r); err != nil {
			t.Fatal(err)
		}
		if err := WithExclusive(t.Context(), dir, func() error {
			wrong := session
			wrong.Peer++
			if changed, err := reconcile(t.Context(), dir, db, wrong, now, time.Minute); err == nil || changed {
				t.Fatal("accepted wrong session")
			}
			root, err := planfile.Open(dir)
			if err != nil {
				return err
			}
			var existing Record
			digest, err := planfile.Read(root, RecordName, &existing)
			if err != nil {
				root.Close()
				return err
			}
			_, err = planfile.Write(root, ClaimName, Claim{Schema: Schema, AssignmentDigest: digest, Heartbeat: now.Add(-time.Hour)})
			if err != nil {
				root.Close()
				return err
			}
			if changed, err := reconcile(t.Context(), dir, db, session, now, time.Minute); err == nil || changed {
				root.Close()
				t.Fatal("accepted stale claim")
			}
			if err := root.Remove(ClaimName); err != nil {
				root.Close()
				return err
			}
			root.Close()
			changed, err := reconcile(t.Context(), dir, db, session, now, time.Minute)
			if err != nil || !changed {
				t.Fatalf("reconcile: %v %v", changed, err)
			}
			changed, err = reconcile(t.Context(), dir, db, session, now, time.Minute)
			if err != nil || changed {
				t.Fatalf("repeat: %v %v", changed, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		got := Diagnose(t.Context(), dir, db, session, now, time.Minute)
		if got.Status != "resumable" || len(got.Record.Completed) != 1 || got.Record.Completed[0] != first || len(got.Record.Remaining) != 1 || got.Record.Remaining[0] != second {
			t.Fatalf("unexpected progress: %+v", got)
		}
	})
	t.Run("unconfirmed progress", func(t *testing.T) {
		r := rec
		r.Completed = []archivecalendar.Interval{second}
		r.Remaining = []archivecalendar.Interval{first}
		check(t, r, session, nil, "unavailable", "unconfirmed_progress")
	})
	t.Run("running is not claim", func(t *testing.T) {
		a, err := archivedb.BeginFetchAt(t.Context(), db, scope, time.Unix(first.End, 0))
		if err != nil {
			t.Fatal(err)
		}
		defer a.Abort(t.Context(), false)
		check(t, rec, session, nil, "resumable", "")
	})
	t.Run("missing archive", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "plan")
		if _, err := planfile.Create(dir, RecordName, rec); err != nil {
			t.Fatal(err)
		}
		got := Diagnose(t.Context(), dir, filepath.Join(tmp, "missing"), session, now, time.Minute)
		if got.Status != "unavailable" || got.Reason != "archive_unavailable_store" {
			t.Fatal(got)
		}
	})
}
