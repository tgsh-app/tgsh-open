// Package assignment diagnoses a saved archive assignment without mutating it.
package assignment

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/archiveplan"
	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

const Schema = "open-assignment/1"
const RecordName = "assignment.json"
const ClaimName = "claim.json"

// Session must be supplied from independently verified current session data.
type Session struct {
	Owner            int64  `json:"owner"`
	Account          string `json:"account"`
	Peer             int64  `json:"peer"`
	Build            string `json:"build"`
	ParametersDigest string `json:"parameters_digest"`
	FilesDigest      string `json:"files_digest"`
}

type Goal struct {
	From     string   `json:"from"`
	To       string   `json:"to"`
	Timezone string   `json:"timezone"`
	Types    []string `json:"types"`
	Files    []string `json:"files"`
}

type Record struct {
	Schema    string                     `json:"schema"`
	Session   Session                    `json:"session"`
	Goal      Goal                       `json:"goal"`
	State     string                     `json:"state"`
	Completed []archivecalendar.Interval `json:"completed"`
	Remaining []archivecalendar.Interval `json:"remaining"`
}

type Claim struct {
	Schema           string    `json:"schema"`
	AssignmentDigest string    `json:"assignment_digest"`
	Heartbeat        time.Time `json:"heartbeat"`
}

type Result struct {
	Status  string            `json:"status"`
	Reason  string            `json:"reason,omitempty"`
	Record  *Record           `json:"record,omitempty"`
	Archive *archiveplan.Plan `json:"archive,omitempty"`
}

// Digests binds the exact goal parameters and ordered file list to a session.
func Digests(g Goal) (parameters, files string) {
	p, _ := json.Marshal(struct {
		From, To, Timezone string
		Types              []string
	}{g.From, g.To, g.Timezone, g.Types})
	f, _ := json.Marshal(g.Files)
	a, b := sha256.Sum256(p), sha256.Sum256(f)
	return hex.EncodeToString(a[:]), hex.EncodeToString(b[:])
}

// Diagnose is a snapshot, not an execution permit. Execution must acquire and
// recheck the exclusive claim, session and archive before making changes.
func Diagnose(ctx context.Context, dir, db string, current Session, now time.Time, timeout time.Duration) Result {
	return diagnose(ctx, dir, db, current, now, timeout, false)
}

// Inspect includes a completed record only after revalidating its archive evidence.
func Inspect(ctx context.Context, dir, db string, current Session, now time.Time, timeout time.Duration) Result {
	result := diagnose(ctx, dir, db, current, now, timeout, true)
	if result.Status == "resumable" && result.Record != nil && result.Record.State == "completed" {
		result.Status = "completed"
	}
	return result
}

func diagnose(ctx context.Context, dir, db string, current Session, now time.Time, timeout time.Duration, allowCompleted bool) Result {
	bad := func(reason string) Result { return Result{Status: "unavailable", Reason: reason} }
	if now.IsZero() || timeout <= 0 {
		return bad("invalid_clock")
	}
	root, err := planfile.Open(dir)
	if err != nil {
		return bad("assignment_store")
	}
	defer root.Close()
	var rec Record
	digest, err := planfile.Read(root, RecordName, &rec)
	if err != nil {
		return bad("assignment_record")
	}
	result := Result{Record: &rec}
	fail := func(status, reason string) Result { result.Status, result.Reason = status, reason; return result }
	if rec.Schema != Schema {
		return fail("version_mismatch", "schema")
	}
	if rec.Session.Build == "" || current.Build == "" {
		return fail("unavailable", "session")
	}
	if rec.Session.Build != current.Build {
		return fail("version_mismatch", "build")
	}
	if !validRecord(rec) {
		return fail("unavailable", "invalid_assignment")
	}
	if current != rec.Session {
		return fail("unavailable", "session_mismatch")
	}
	if rec.State == "cancelled" {
		return fail("cancelled", "")
	}
	if rec.State != "active" && rec.State != "failed" && !(allowCompleted && rec.State == "completed" && len(rec.Remaining) == 0) {
		return fail("unavailable", "assignment_completed")
	}
	var claim Claim
	_, err = planfile.Read(root, ClaimName, &claim)
	if err == nil {
		if claim.Schema != Schema {
			return fail("version_mismatch", "claim_schema")
		}
		if claim.AssignmentDigest != digest || claim.Heartbeat.IsZero() || claim.Heartbeat.After(now) {
			return fail("unavailable", "invalid_claim")
		}
		if now.Sub(claim.Heartbeat) < timeout {
			return fail("blocked_by_competitor", "")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fail("unavailable", "claim_store")
	}
	opts := archivedb.PlanOptions{CoverageOptions: archivedb.CoverageOptions{ChannelID: rec.Session.Peer, CoverageScope: archivedb.CoverageScope{OwnerID: rec.Session.Owner, Account: rec.Session.Account}, Window: archivedb.Window{From: rec.Goal.From, To: rec.Goal.To, Timezone: rec.Goal.Timezone}}, Types: rec.Goal.Types, AsOf: now, Mode: "strict"}
	plan := archivedb.PlanHistory(ctx, db, opts)
	result.Archive = &plan
	if plan.Details == nil {
		return fail("unavailable", "archive_"+plan.Reason)
	}
	for _, w := range rec.Completed {
		covered := false
		for _, c := range plan.Covered {
			if c.Start.Unix() <= w.Start && c.End.Unix() >= w.End {
				covered = true
				break
			}
		}
		if !covered {
			return fail("unavailable", "unconfirmed_progress")
		}
	}
	// Do not replay saved work already covered by the archive. Reconciliation is
	// intentionally outside diagnosis.
	for _, w := range rec.Remaining {
		for _, c := range plan.Covered {
			if c.Start.Unix() < w.End && c.End.Unix() > w.Start {
				return fail("unavailable", "archive_ahead_of_progress")
			}
		}
	}
	for _, f := range plan.Files {
		if f.Damaged != 0 || f.Unavailable != 0 {
			return fail("unavailable", "damaged_or_unavailable_files")
		}
	}
	// Check only completed civil days: later days may not have a catalog yet.
	if len(rec.Completed) > 0 {
		dates, err := archivecalendar.Parse(rec.Goal.From, rec.Goal.To, rec.Goal.Timezone)
		if err != nil {
			return fail("unavailable", "invalid_assignment")
		}
		for day := dates.First; !day.After(dates.Last); day = day.AddDate(0, 0, 1) {
			window := dates.Day(day)
			for _, completed := range rec.Completed {
				if window.Start < window.End && completed.Start <= window.Start && completed.End >= window.End && !verifiedDay(ctx, db, rec, day, now) {
					return fail("unavailable", "unconfirmed_files")
				}
			}
		}
	}
	if plan.Decision == "blocked" || plan.Decision == "verify" || plan.Decision == "wait" {
		return fail("unavailable", "archive_"+plan.Decision)
	}
	return fail("resumable", "")
}

func validRecord(r Record) bool {
	s, g := r.Session, r.Goal
	if s.Owner <= 0 || s.Peer <= 0 || strings.TrimSpace(s.Account) == "" || !utf8.ValidString(s.Account) || strings.TrimSpace(s.Build) == "" || !utf8.ValidString(s.Build) || !planfile.ValidHex(s.ParametersDigest, 32) || !planfile.ValidHex(s.FilesDigest, 32) || g.Types == nil || g.Files == nil || r.Completed == nil || r.Remaining == nil {
		return false
	}
	if r.State != "active" && r.State != "failed" && r.State != "cancelled" && r.State != "completed" {
		return false
	}
	if !archiveplan.ValidTypes(g.Types) {
		return false
	}
	for i, f := range g.Files {
		if strings.TrimSpace(f) == "" || !utf8.ValidString(f) || slices.Contains(g.Files[:i], f) {
			return false
		}
	}
	p, f := Digests(g)
	if p != s.ParametersDigest || f != s.FilesDigest {
		return false
	}
	dates, err := archivecalendar.Parse(g.From, g.To, g.Timezone)
	if err != nil {
		return false
	}
	bounds := dates.Bounds()
	boundaries := map[int64]bool{bounds.Start: true, bounds.End: true}
	for day := dates.First; !day.After(dates.Last); day = day.AddDate(0, 0, 1) {
		d := dates.Day(day)
		boundaries[d.Start] = true
		boundaries[d.End] = true
	}
	all := append(slices.Clone(r.Completed), r.Remaining...)
	slices.SortFunc(all, func(a, b archivecalendar.Interval) int { return cmpInt64(a.Start, b.Start) })
	pos := bounds.Start
	for _, w := range all {
		if w.Start != pos || w.End <= w.Start || !boundaries[w.Start] || !boundaries[w.End] {
			return false
		}
		pos = w.End
	}
	return pos == bounds.End
}
func cmpInt64(a, b int64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}
