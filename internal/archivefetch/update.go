package archivefetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

type UpdateResult struct {
	archivedb.CoverageOptions
	Planned   []archivedb.Window `json:"planned"`
	Completed []archivedb.Window `json:"completed"`
	Remaining []archivedb.Window `json:"remaining"`

	hasUnavailableFiles bool
}

// Update returns a report once coverage has been read and a plan is available,
// including when a later window or the session fails.
func Update(ctx context.Context, opts Options, diagnostics io.Writer) (*UpdateResult, error) {
	return update(ctx, opts, liveSession(opts, diagnostics), diagnostics)
}

func update(ctx context.Context, opts Options, run runSession, diagnostics io.Writer) (*UpdateResult, error) {
	username, _, err := opts.target(ctx, "update")
	if err != nil {
		return nil, err
	}
	var result *UpdateResult
	var callbackErr error
	runErr := run(ctx, func(sessionCtx context.Context, api *tg.Client, ownerID int64) (err error) {
		defer func() { callbackErr = err }()
		if ownerID <= 0 || opts.Account == "" {
			return errors.New("archive update requires an account and a verified owner")
		}
		channel, err := resolveChannel(sessionCtx, api, username)
		if err != nil {
			return err
		}
		result, err = updateResolved(sessionCtx, ctx, api, channel, opts.DB, opts.coverage(channel.ChannelID, ownerID),
			username, opts.now, diagnostics)
		return err
	})
	// A session can return nil on cancellation or report a separate connection error.
	if callbackErr != nil && !errors.Is(runErr, callbackErr) {
		runErr = errors.Join(callbackErr, runErr)
	}
	if runErr != nil {
		return result, runErr
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if result == nil {
		return nil, errors.New("Telegram connection ended before the archive update was planned")
	}
	return result, nil
}

func updateResolved(ctx, commandCtx context.Context, api *tg.Client, channel *tg.InputPeerChannel,
	db string, scope archivedb.CoverageOptions, username string, now func() time.Time, diagnostics io.Writer) (*UpdateResult, error) {
	coverage, err := archivedb.Coverage(ctx, db, scope)
	if err != nil {
		return nil, err
	}
	result := &UpdateResult{CoverageOptions: scope, Planned: []archivedb.Window{}, Completed: []archivedb.Window{}}
	asOf := now().Unix()
	var future []archivedb.Window
	for _, day := range coverage.Days {
		if day.Status != "need_check" {
			continue
		}
		window := archivedb.Window{From: day.Date, To: day.Date, Timezone: scope.Timezone}
		if day.Start > asOf {
			future = append(future, window)
			continue
		}
		result.Planned = append(result.Planned, window)
	}
	result.Remaining = result.Planned
	defer func() { result.Remaining = append(result.Remaining, future...) }()
	if _, err := fmt.Fprintf(diagnostics, "archive update plan: %d window(s) in %s\n", len(result.Planned), scope.Timezone); err != nil {
		return result, err
	}
	for _, window := range result.Planned {
		if _, err := fmt.Fprintf(diagnostics, "  %s\n", window.From); err != nil {
			return result, err
		}
	}
	result.Remaining = []archivedb.Window{}
	for i, window := range result.Planned {
		scope.Window = window
		published, closed, err := updateWindow(ctx, commandCtx, api, channel, db, scope, username, now)
		if err != nil {
			result.Remaining = append(result.Remaining, result.Planned[i:]...)
			return result, fmt.Errorf("archive update window %s: %w", window.From, err)
		}
		unavailable := published.HasUnavailableFiles()
		result.hasUnavailableFiles = result.hasUnavailableFiles || unavailable
		if !closed || unavailable {
			result.Remaining = append(result.Remaining, window)
			continue
		}
		result.Completed = append(result.Completed, window)
	}
	return result, ctx.Err()
}

func updateWindow(ctx, commandCtx context.Context, api *tg.Client, channel *tg.InputPeerChannel,
	db string, scope archivedb.CoverageOptions, username string, now func() time.Time) (_ archivedb.ImportResult, _ bool, err error) {
	if err := ctx.Err(); err != nil {
		return archivedb.ImportResult{}, false, err
	}
	dates, err := parseDates(scope.From, scope.To, scope.Timezone)
	if err != nil {
		return archivedb.ImportResult{}, false, err
	}
	stage, err := newStagedFetch()
	if err != nil {
		return archivedb.ImportResult{}, false, err
	}
	defer func() { err = stage.cleanup(commandCtx, err) }()
	if err := stage.read(ctx, api, channel, db, scope, username, dates, now); err != nil {
		return archivedb.ImportResult{}, false, err
	}
	published, err := stage.publish(ctx)
	startedAt := stage.attempt.StartedAt()
	return published, startedAt != 0 && int64(dates.end) <= startedAt, err
}
