package archivefetch

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

type UpdateResult struct {
	archivedb.CoverageOptions
	Planned   []archivedb.Window `json:"planned"`
	Completed []archivedb.Window `json:"completed"`
	Remaining []archivedb.Window `json:"remaining"`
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
		scope := opts.coverage(channel.ChannelID, ownerID)
		coverage, err := archivedb.Coverage(sessionCtx, opts.DB, scope)
		if err != nil {
			return err
		}

		result = &UpdateResult{CoverageOptions: scope, Planned: []archivedb.Window{}, Completed: []archivedb.Window{}}
		for _, day := range coverage.Days {
			if day.Status == "need_check" {
				result.Planned = append(result.Planned, archivedb.Window{
					From: day.Date, To: day.Date, Timezone: scope.Timezone,
				})
			}
		}
		result.Remaining = result.Planned
		if _, err := fmt.Fprintf(diagnostics, "archive update plan: %d window(s) in %s\n", len(result.Planned), scope.Timezone); err != nil {
			return err
		}
		for _, window := range result.Planned {
			if _, err := fmt.Fprintf(diagnostics, "  %s\n", window.From); err != nil {
				return err
			}
		}

		for _, window := range result.Planned {
			scope.Window = window
			if err := updateWindow(sessionCtx, ctx, api, channel, opts.DB, scope, username); err != nil {
				return fmt.Errorf("archive update window %s: %w", window.From, err)
			}
			result.Completed = append(result.Completed, window)
			result.Remaining = result.Remaining[1:]
		}
		return sessionCtx.Err()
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

func updateWindow(ctx, commandCtx context.Context, api *tg.Client, channel *tg.InputPeerChannel,
	db string, scope archivedb.CoverageOptions, username string) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	dates, err := parseDates(scope.From, scope.To, scope.Timezone)
	if err != nil {
		return err
	}
	stage, err := newStagedFetch()
	if err != nil {
		return err
	}
	defer func() { err = stage.cleanup(commandCtx, err) }()
	if err := stage.read(ctx, api, channel, db, scope, username, dates); err != nil {
		return err
	}
	_, err = stage.publish(ctx)
	return err
}
