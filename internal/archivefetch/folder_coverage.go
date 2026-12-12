package archivefetch

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

type FolderUpdateSummary struct {
	Status             string    `json:"status"`
	Error              string    `json:"error,omitempty"`
	AsOf               time.Time `json:"as_of"`
	SnapshotComplete   bool      `json:"snapshot_complete"`
	SupportedSources   int       `json:"supported_sources"`
	UnsupportedSources int       `json:"unsupported_sources"`
	CoveredSources     int       `json:"covered_sources"`
	UnknownSources     int       `json:"unknown_sources"`
	ConfirmedDays      int       `json:"confirmed_days"`
	RemainingDays      int       `json:"remaining_days"`
	CurrentDays        int       `json:"current_days"`
	FutureDays         int       `json:"future_days"`
	MissingFiles       int       `json:"missing_files"`
	UnsupportedFiles   int       `json:"unsupported_files"`
}

type FolderSourceCoverage struct {
	Status string              `json:"status"`
	Days   []FolderCoverageDay `json:"days"`
}

type FolderCoverageDay struct {
	Date             string `json:"date"`
	Status           string `json:"status"`
	MissingFiles     int    `json:"missing_files,omitempty"`
	UnsupportedFiles int    `json:"unsupported_files,omitempty"`
}

func (r *FolderUpdateResult) readCoverage(ctx context.Context, opts FolderOptions,
	scope archivedb.CoverageScope) (map[int64]archivedb.FolderPeerCoverage, error) {
	var ids []int64
	for _, source := range r.Results {
		if peer := folderPeer(source.Key); source.Status != "unsupported" && peer.id != 0 {
			ids = append(ids, peer.archiveID())
		}
	}
	days, err := archivedb.FolderCoverageDays(ctx, opts.DB, scope, r.Window, ids)
	if err != nil {
		return nil, fmt.Errorf("read folder coverage: %w", err)
	}
	var invalid []error
	for i := range r.Results {
		source := &r.Results[i]
		if source.Status == "unsupported" {
			continue
		}
		peer := folderPeer(source.Key)
		if peer.id == 0 {
			if opts.Plan {
				err := fmt.Errorf("saved peer ID %q must be a positive decimal ID", source.PeerID)
				source.Status, source.Reason, source.Error = "error", "invalid_saved_identity", err.Error()
				invalid = append(invalid, err)
			}
			continue
		}
		coverage := days[peer.archiveID()]
		if coverage.BasicChatConflict {
			if opts.Plan {
				err := fmt.Errorf("%s: %w", peer, archivedb.ErrBasicChatOwnerConflict)
				source.Status, source.Reason, source.Error = "error", "basic_chat_owner_conflict", err.Error()
				invalid = append(invalid, err)
			}
			continue
		}
		source.Coverage = folderSourceCoverage(coverage.Days, r.Summary.AsOf)
		if opts.Plan {
			source.Status, source.Reason = "planned", ""
		}
	}
	return days, errors.Join(append(invalid, ctx.Err())...)
}

func folderSourceCoverage(days []archivedb.CoverageDay, asOf time.Time) FolderSourceCoverage {
	coverage := FolderSourceCoverage{Days: make([]FolderCoverageDay, 0, len(days))}
	for _, day := range days {
		status := day.Status
		if status == "need_check" {
			switch {
			case day.Start > asOf.Unix():
				status = "future_day"
			case day.End > asOf.Unix():
				status = "current_day"
			default:
				status = "pending"
			}
		}
		coverage.Days = append(coverage.Days, FolderCoverageDay{Date: day.Date, Status: status})
	}
	coverage.checkComplete()
	return coverage
}

func (c *FolderSourceCoverage) apply(update *UpdateResult) {
	completed := update.Completed
	for i := range c.Days {
		day := &c.Days[i]
		if len(completed) > 0 && day.Date == completed[0].From {
			day.Status = "confirmed"
			completed = completed[1:]
		}
		files := update.UnavailableFiles[day.Date]
		day.MissingFiles, day.UnsupportedFiles = files.MissingFiles, files.UnsupportedFiles
	}
	c.checkComplete()
}

func (c *FolderSourceCoverage) checkComplete() {
	c.Status = "complete"
	for _, day := range c.Days {
		if day.Status != "confirmed" && day.Status != "skipped" {
			c.Status = "partial"
			break
		}
	}
}

func (r *FolderUpdateResult) summarize(err error) {
	summary := &r.Summary
	summary.SnapshotComplete = r.snapshotComplete()
	for _, source := range r.Results {
		if source.Coverage.Status == "unsupported" {
			summary.UnsupportedSources++
			continue
		}
		summary.SupportedSources++
		switch source.Coverage.Status {
		case "complete":
			summary.CoveredSources++
		case "unknown":
			summary.UnknownSources++
		}
		for _, day := range source.Coverage.Days {
			summary.MissingFiles += day.MissingFiles
			summary.UnsupportedFiles += day.UnsupportedFiles
			switch day.Status {
			case "confirmed":
				summary.ConfirmedDays++
			case "skipped":
			case "current_day":
				summary.CurrentDays++
				summary.RemainingDays++
			case "future_day":
				summary.FutureDays++
				summary.RemainingDays++
			default:
				summary.RemainingDays++
			}
		}
	}
	switch {
	case err != nil:
		summary.Status = folderFailure(err)
		summary.Error = err.Error()
	case summary.SupportedSources == 0:
		summary.Status = "no_supported_sources"
	case !summary.SnapshotComplete || summary.UnsupportedSources > 0 || summary.CoveredSources != summary.SupportedSources:
		summary.Status = "partial"
	default:
		summary.Status = "complete"
	}
}

func folderFailure(err error) string {
	var floodStop floodWaitStopped
	switch {
	case errors.As(err, &floodStop):
		return "flood_wait"
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		return "interrupted"
	default:
		return "failed"
	}
}
