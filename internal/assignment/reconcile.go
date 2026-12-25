package assignment

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

// reconcile advances only entire civil days backed by the strict archive
// snapshot. The caller must hold WithExclusive throughout this operation and
// any subsequent execution. It does not repair or modify archive data.
func reconcile(ctx context.Context, dir, db string, current Session, now time.Time, timeout time.Duration) (bool, error) {
	root, err := planfile.Open(dir)
	if err != nil {
		return false, err
	}
	defer root.Close()
	var rec Record
	expected, err := planfile.Read(root, RecordName, &rec)
	if err != nil {
		return false, err
	}
	// A claim binds the previous record digest; replacing the record would
	// invalidate it. Leave claim lifecycle to the eventual executor.
	var claim Claim
	if _, err := planfile.Read(root, ClaimName, &claim); err == nil {
		return false, errors.New("assignment claim requires executor reconciliation")
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	result := Diagnose(ctx, dir, db, current, now, timeout)
	if result.Status != "resumable" && !(result.Status == "unavailable" && result.Reason == "archive_ahead_of_progress") {
		return false, errors.New("assignment not eligible for reconciliation: " + result.Status + "/" + result.Reason)
	}
	if result.Archive == nil || result.Archive.Details == nil {
		return false, errors.New("archive snapshot unavailable")
	}
	plan := result.Archive
	if plan.Decision == "blocked" || plan.Decision == "verify" || plan.Decision == "wait" {
		return false, errors.New("archive requires verification or waiting")
	}
	dates, err := archivecalendar.Parse(rec.Goal.From, rec.Goal.To, rec.Goal.Timezone)
	if err != nil {
		return false, err
	}
	completed := append([]archivecalendar.Interval{}, rec.Completed...)
	remaining := []archivecalendar.Interval{}
	changed := false
	for day := dates.First; !day.After(dates.Last); day = day.AddDate(0, 0, 1) {
		w := dates.Day(day)
		if w.Start == w.End {
			continue
		}
		wasRemaining := false
		for _, r := range rec.Remaining {
			if r.Start <= w.Start && r.End >= w.End {
				wasRemaining = true
				break
			}
		}
		if !wasRemaining {
			if !verifiedDay(ctx, db, rec, day, now) {
				return false, errors.New("archive files are not verified")
			}
			continue
		}
		covered := false
		for _, c := range plan.Covered {
			if c.Start.Unix() <= w.Start && c.End.Unix() >= w.End {
				covered = true
				break
			}
		}
		if covered {
			if !verifiedDay(ctx, db, rec, day, now) {
				return false, errors.New("archive files are not verified")
			}
			completed = append(completed, w)
			changed = true
		} else {
			remaining = append(remaining, w)
		}
	}
	if !changed {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	rec.Completed, rec.Remaining = completed, remaining
	if err := replaceRecord(root, expected, rec); err != nil {
		return false, err
	}
	return true, nil
}

// verifiedDay checks the scoped archive evidence before advancing a civil day.
func verifiedDay(ctx context.Context, db string, rec Record, day, now time.Time) bool {
	date := day.Format("2006-01-02")
	opts := archivedb.PlanOptions{CoverageOptions: archivedb.CoverageOptions{
		ChannelID:     rec.Session.Peer,
		CoverageScope: archivedb.CoverageScope{OwnerID: rec.Session.Owner, Account: rec.Session.Account},
		Window:        archivedb.Window{From: date, To: date, Timezone: rec.Goal.Timezone},
	}, Types: rec.Goal.Types, AsOf: now, Mode: "strict"}
	plan := archivedb.PlanHistory(ctx, db, opts)
	if plan.Details == nil || plan.Decision != "satisfied" {
		return false
	}
	for _, f := range plan.Files {
		if !f.ExpectedKnown || f.Missing+f.Damaged+f.Unavailable+f.Unverified != 0 {
			return false
		}
	}
	return true
}
