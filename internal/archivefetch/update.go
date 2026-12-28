package archivefetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

type UpdateResult struct {
	archivedb.CoverageOptions
	Planned          []archivedb.Window                `json:"planned"`
	Completed        []archivedb.Window                `json:"completed"`
	Remaining        []archivedb.Window                `json:"remaining"`
	UnavailableFiles map[string]UpdateUnavailableFiles `json:"unavailable_files,omitempty"`
}

type UpdateUnavailableFiles struct {
	MissingFiles     int `json:"missing_files,omitempty"`
	UnsupportedFiles int `json:"unsupported_files,omitempty"`
}

var ErrChannelMismatch = errors.New("resolved channel does not match expected channel")

// Update returns a report once coverage has been read and a plan is available,
// including when a later window or the session fails.
func Update(ctx context.Context, opts Options, diagnostics io.Writer) (*UpdateResult, error) {
	return update(ctx, opts, archiveSession(opts, stopOnFloodWait(diagnostics)), diagnostics)
}

func update(ctx context.Context, opts Options, run runSession, diagnostics io.Writer) (*UpdateResult, error) {
	if opts.ExpectedChannelID < 0 {
		return nil, ErrChannelMismatch
	}
	var target dialogPeer
	var username string
	var err error
	if opts.PeerType != "" || opts.PeerID != "" {
		target, _, err = opts.dialogTarget(ctx, "update")
	} else {
		username, _, err = opts.target(ctx, "update")
	}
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
		if opts.ExpectedOwner != "" && strconv.FormatInt(ownerID, 10) != opts.ExpectedOwner {
			return gotdconfig.ErrOwnerMismatch
		}
		var peer tg.InputPeerClass
		var id int64
		name := username
		if target.id == 0 {
			channel, err := resolveChannel(sessionCtx, api, username)
			if err != nil {
				return err
			}
			peer, id = channel, channel.ChannelID
		} else {
			peer, err = resolveDialog(sessionCtx, api, target, ownerID)
			if err != nil {
				return err
			}
			id, name = target.archiveID(), target.String()
		}
		if opts.ExpectedChannelID != 0 && id != opts.ExpectedChannelID {
			return ErrChannelMismatch
		}
		result, err = updateResolved(sessionCtx, ctx, api, peer, opts.DB, opts.coverage(id, ownerID), name, opts.now, diagnostics)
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

func updateResolved(ctx, commandCtx context.Context, api *tg.Client, peer tg.InputPeerClass,
	db string, scope archivedb.CoverageOptions, name string, now func() time.Time, diagnostics io.Writer) (*UpdateResult, error) {
	coverage, err := archivedb.UpdateCoverage(ctx, db, scope)
	if err != nil {
		return nil, err
	}
	result := planUpdate(scope, coverage.Days, now())
	return executeUpdate(ctx, commandCtx, api, peer, db, result, name, now, diagnostics)
}

func planUpdate(scope archivedb.CoverageOptions, days []archivedb.CoverageDay, asOf time.Time) *UpdateResult {
	result := &UpdateResult{CoverageOptions: scope, Planned: []archivedb.Window{}, Completed: []archivedb.Window{}}
	var future []archivedb.Window
	for _, day := range days {
		if day.Status != "need_check" {
			continue
		}
		window := archivedb.Window{From: day.Date, To: day.Date, Timezone: scope.Timezone}
		if day.Start > asOf.Unix() {
			future = append(future, window)
			continue
		}
		result.Planned = append(result.Planned, window)
	}
	result.Remaining = append(append([]archivedb.Window{}, result.Planned...), future...)
	return result
}

func executeUpdate(ctx, commandCtx context.Context, api *tg.Client, peer tg.InputPeerClass,
	db string, result *UpdateResult, name string, now func() time.Time, diagnostics io.Writer) (*UpdateResult, error) {
	scope := result.CoverageOptions
	if _, err := fmt.Fprintf(diagnostics, "archive update plan: %d window(s) in %s\n", len(result.Planned), scope.Timezone); err != nil {
		return result, err
	}
	for _, window := range result.Planned {
		if _, err := fmt.Fprintf(diagnostics, "  %s\n", window.From); err != nil {
			return result, err
		}
	}
	future := result.Remaining[len(result.Planned):]
	result.Remaining = []archivedb.Window{}
	defer func() { result.Remaining = append(result.Remaining, future...) }()
	for i, window := range result.Planned {
		scope.Window = window
		published, closed, err := updateWindow(ctx, commandCtx, api, peer, db, scope, name, now, nil)
		if err != nil {
			result.Remaining = append(result.Remaining, result.Planned[i:]...)
			return result, fmt.Errorf("archive update window %s: %w", window.From, err)
		}
		unavailable := published.HasUnavailableFiles()
		if unavailable {
			if result.UnavailableFiles == nil {
				result.UnavailableFiles = make(map[string]UpdateUnavailableFiles)
			}
			result.UnavailableFiles[window.From] = UpdateUnavailableFiles{
				MissingFiles: published.MissingFiles + published.OmittedFiles, UnsupportedFiles: published.UnsupportedFiles,
			}
		}
		if !closed || unavailable {
			result.Remaining = append(result.Remaining, window)
			continue
		}
		result.Completed = append(result.Completed, window)
	}
	return result, ctx.Err()
}

func updateWindow(ctx, commandCtx context.Context, api *tg.Client, peer tg.InputPeerClass,
	db string, scope archivedb.CoverageOptions, name string, now func() time.Time, day *archivedb.DayRead) (_ archivedb.ImportResult, _ bool, err error) {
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
	if day != nil {
		stage.attempt, err = day.Begin(ctx, db, scope, now())
		if err != nil {
			return archivedb.ImportResult{}, false, err
		}
		stage.types = day.Types
	}
	if err := stage.read(ctx, api, peer, db, scope, name, dates, now); err != nil {
		return archivedb.ImportResult{}, false, groupAccessError(err)
	}
	published, err := stage.publish(ctx)
	startedAt := stage.attempt.StartedAt()
	return published, startedAt != 0 && int64(dates.end) <= startedAt, err
}
