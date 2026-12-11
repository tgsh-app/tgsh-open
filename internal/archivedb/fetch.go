package archivedb

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"strings"
	"time"
)

type FetchAttempt struct {
	path        string
	observation CoverageObservation
}

// BeginFetch records a resolved channel and verified account before reading history.
func BeginFetch(ctx context.Context, path string, scope CoverageOptions) (*FetchAttempt, error) {
	if strings.TrimSpace(path) == "" || scope.Account == "" || scope.OwnerID <= 0 || scope.ChannelID <= 0 {
		return nil, errors.New("a fetch attempt requires a database, account, verified owner and channel")
	}
	dates, err := scope.Window.parse()
	if err != nil {
		return nil, err
	}
	bounds := dates.Bounds()
	o := CoverageObservation{ID: rand.Text(), ChannelID: scope.ChannelID, Source: gotd,
		CoverageScope: scope.CoverageScope, Origin: "live", RangeOrigin: "request",
		Window: scope.Window, Interval: &bounds, Outcome: "running", StartedAt: time.Now().Unix()}
	err = importTransaction(ctx, path, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO channels(id) VALUES (?) ON CONFLICT DO NOTHING`, o.ChannelID); err != nil {
			return err
		}
		return writeCoverage(ctx, tx, o)
	})
	if err != nil {
		return nil, err
	}
	return &FetchAttempt{path: path, observation: o}, nil
}

// Publish requires stored attachments and commits the attempt with the staged rows.
func (a *FetchAttempt) Publish(ctx context.Context, exportPath string) (ImportResult, error) {
	return importExport(ctx, a.path, exportPath, a.observation, true)
}

// Abort records the outcome of an unsuccessful run without publishing staged rows.
func (a *FetchAttempt) Abort(ctx context.Context, cancelled bool) error {
	outcome := "failed"
	if cancelled {
		outcome = "cancelled"
	}
	return importTransaction(ctx, a.path, func(tx *sql.Tx) error {
		return finishFetch(ctx, tx, a.observation.ID, outcome)
	})
}

func finishFetch(ctx context.Context, tx *sql.Tx, id, outcome string) error {
	res, err := tx.ExecContext(ctx, `
		UPDATE coverage_observations SET outcome = ?, finished_at = ?
		WHERE id = ? AND outcome = 'running'`, outcome, time.Now().Unix(), id)
	if err != nil {
		return err
	}
	count, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return errors.New("fetch attempt is no longer pending")
	}
	return nil
}
