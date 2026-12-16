package archivedb

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
)

type FetchAttempt struct {
	path        string
	observation CoverageObservation
}

// ErrBasicChatOwnerConflict indicates the archive cannot safely reuse a basic chat ID.
var ErrBasicChatOwnerConflict = errors.New("this archive already has another owner for this basic chat (use a separate database)")

func checkBasicChatOwner(ctx context.Context, tx *sql.Tx, id, owner int64, version int64) error {
	if id >= 0 {
		return nil
	}
	query := `SELECT EXISTS (SELECT 1 FROM coverage_observations
		WHERE channel_id = ? AND owner_id <> ?
		AND outcome IN ('running', 'saved', 'complete', 'empty'))`
	args := []any{id, owner}
	if version == legacyVersion {
		// The first write migrates these sources to coverage with no verified owner.
		query = `SELECT EXISTS (SELECT 1 FROM channel_sources WHERE channel_id = ?)`
		args = []any{id}
	}
	var conflict bool
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&conflict); err != nil {
		return err
	}
	if conflict {
		return ErrBasicChatOwnerConflict
	}
	return nil
}

// BeginFetch records a peer, verified account and request before fetching history.
func BeginFetch(ctx context.Context, path string, scope CoverageOptions) (*FetchAttempt, error) {
	return BeginFetchAt(ctx, path, scope, time.Now())
}

// BeginFetchAt records a fetch started at the given time.
func BeginFetchAt(ctx context.Context, path string, scope CoverageOptions, startedAt time.Time) (*FetchAttempt, error) {
	return beginFetchAt(ctx, path, scope, startedAt, nil)
}

// DayRead is the upper bound agreed before opening a session.
type DayRead struct {
	File   os.FileInfo
	Bounds archivecalendar.Interval
	Types  []string
}

var ErrDayChanged = errors.New("archive day no longer available for a whole-day read")

// Begin rechecks the day under the same SQLite write lock as the attempt.
// No lock is held during the history request.
func (d DayRead) Begin(ctx context.Context, path string, scope CoverageOptions, startedAt time.Time) (*FetchAttempt, error) {
	return beginFetchAt(ctx, path, scope, startedAt, &d)
}

func (d DayRead) check(ctx context.Context, tx *sql.Tx, path string, o CoverageObservation) error {
	info, err := os.Stat(path)
	if err != nil || d.File == nil || !os.SameFile(info, d.File) || o.From != o.To ||
		o.ChannelID <= 0 || o.StartedAt < d.Bounds.End || *o.Interval != d.Bounds {
		return ErrDayChanged
	}
	rows, err := readCoverageForRange(ctx, tx, o.ChannelID, d.Bounds)
	if err != nil {
		return err
	}
	for _, prev := range rows {
		if prev.Account != "" && prev.Account != o.Account || prev.OwnerID != 0 && prev.OwnerID != o.OwnerID {
			continue
		}
		switch prev.Outcome {
		case "complete", "empty":
			if prev.Origin != "live" || confirmedInterval(prev) != nil && prev.StartedAt > d.Bounds.Start {
				return ErrDayChanged
			}
		case "running", "saved":
			if prev.Origin == "live" {
				return ErrDayChanged
			}
		}
	}
	return nil
}

func beginFetchAt(ctx context.Context, path string, scope CoverageOptions, startedAt time.Time, day *DayRead) (*FetchAttempt, error) {
	target := archiveTarget{channel: scope.ChannelID, dialog: scope.DialogID}
	if strings.TrimSpace(path) == "" || scope.Account == "" || scope.OwnerID <= 0 || !target.valid() {
		return nil, errors.New("a fetch attempt requires a database, account, verified owner and archive ID")
	}
	if owner, _, ok := scope.DialogID.users(); ok && owner != scope.OwnerID {
		return nil, errors.New("private dialog does not match the verified owner")
	}
	dates, err := scope.Window.parse()
	if err != nil {
		return nil, err
	}
	// Keep the request for staged row validation and attempt history. Coverage
	// only counts the part of this interval before StartedAt.
	bounds := dates.Bounds()
	o := CoverageObservation{ID: rand.Text(), ChannelID: scope.ChannelID, DialogID: scope.DialogID, Source: gotd,
		CoverageScope: scope.CoverageScope, Origin: "live", RangeOrigin: "request",
		Window: scope.Window, Interval: &bounds, Outcome: "running", StartedAt: startedAt.Unix()}
	write := func(tx *sql.Tx) error {
		if day != nil {
			if err := day.check(ctx, tx, path, o); err != nil {
				return err
			}
		}
		// Basic chat message IDs are account-local. Check under the same write
		// lock that records the new attempt, even after checking during planning.
		if err := checkBasicChatOwner(ctx, tx, o.ChannelID, o.OwnerID, schemaVersion); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO channels(id) VALUES (?) ON CONFLICT DO NOTHING`, target.key()); err != nil {
			return err
		}
		return writeCoverage(ctx, tx, o)
	}
	if day != nil {
		err = transaction(ctx, path, "rw", false, write)
	} else {
		err = importTransaction(ctx, path, write)
	}
	if err != nil {
		return nil, err
	}
	return &FetchAttempt{path: path, observation: o}, nil
}

// StartedAt is the fetch's start time in Unix seconds.
func (a *FetchAttempt) StartedAt() int64 { return a.observation.StartedAt }

// Publish commits the attempt with the staged rows and their attachment states.
func (a *FetchAttempt) Publish(ctx context.Context, exportPath string) (ImportResult, error) {
	return importExport(ctx, a.path, exportPath, a.observation, true, nil)
}

// Abort records the outcome of an unsuccessful run without publishing staged rows.
func (a *FetchAttempt) Abort(ctx context.Context, cancelled bool) error {
	outcome := "failed"
	if cancelled {
		outcome = "cancelled"
	}
	return a.finish(ctx, outcome)
}

// Unavailable records a private-dialog attempt that could not read history.
func (a *FetchAttempt) Unavailable(ctx context.Context, absent bool) error {
	outcome := "access_denied"
	if absent {
		outcome = "absent"
	}
	return a.finish(ctx, outcome)
}

func (a *FetchAttempt) finish(ctx context.Context, outcome string) error {
	return importTransaction(ctx, a.path, func(tx *sql.Tx) error {
		return finishFetch(ctx, tx, a.observation, outcome, time.Now().Unix())
	})
}

func finishFetch(ctx context.Context, tx *sql.Tx, o CoverageObservation, outcome string, finished int64) error {
	res, err := tx.ExecContext(ctx, `
		UPDATE coverage_observations SET outcome = ?, finished_at = ?
		WHERE id = ? AND outcome = 'running' AND finished_at = 0 AND origin = 'live'
		  AND channel_id = ? AND account = ? AND owner_id = ? AND started_at = ?
		  AND start_utc = ? AND end_utc = ? AND date_from = ? AND date_to = ? AND timezone = ?`,
		outcome, finished, o.ID, (archiveTarget{channel: o.ChannelID, dialog: o.DialogID}).key(), o.Account, o.OwnerID,
		o.StartedAt, o.Interval.Start, o.Interval.End, o.From, o.To, o.Timezone)
	if err != nil {
		return err
	}
	return requireOne(res)
}

func requireOne(res sql.Result) error {
	count, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return errors.New("fetch attempt or staged observation changed")
	}
	return nil
}
