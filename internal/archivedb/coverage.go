package archivedb

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"sort"
	"strings"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
)

type CoverageOptions struct {
	ChannelID int64    `json:"channel_id,omitempty"`
	DialogID  DialogID `json:"dialog_id,omitempty"`
	CoverageScope
	Window
}

type CoverageReport struct {
	CoverageOptions
	Days         []CoverageDay         `json:"days"`
	Scopes       []ScopeCoverage       `json:"scopes"`
	Observations []CoverageObservation `json:"observations"`
	Unattributed []CoverageObservation `json:"unattributed_observations"`
	Interrupted  []CoverageObservation `json:"interrupted_attempts"`
	Unfinished   []CoverageObservation `json:"unfinished_attempts"`
}

type CoverageDay struct {
	Date   string `json:"date"`
	Status string `json:"status"`
	archivecalendar.Interval
	ConfirmedBy []CoverageScope `json:"confirmed_by,omitempty"`
}

type ScopeCoverage struct {
	CoverageScope
	ConfirmedIntervals []archivecalendar.Interval `json:"confirmed_intervals"`
	Gaps               []archivecalendar.Interval `json:"gaps"`
}

func Coverage(ctx context.Context, path string, opts CoverageOptions) (CoverageReport, error) {
	return coverage(ctx, path, opts, false)
}

// UpdateCoverage checks basic chat ownership even when all dates are covered.
func UpdateCoverage(ctx context.Context, path string, opts CoverageOptions) (CoverageReport, error) {
	return coverage(ctx, path, opts, true)
}

func coverage(ctx context.Context, path string, opts CoverageOptions, forUpdate bool) (CoverageReport, error) {
	target := archiveTarget{channel: opts.ChannelID, dialog: opts.DialogID}
	if strings.TrimSpace(path) == "" || !target.valid() {
		return CoverageReport{}, errors.New("archive coverage requires --db FILE and --channel or --dialog")
	}
	if opts.OwnerID < 0 {
		return CoverageReport{}, errors.New("--owner must be a positive decimal ID")
	}
	if owner, _, ok := opts.DialogID.users(); ok && opts.OwnerID != 0 && opts.OwnerID != owner {
		return CoverageReport{}, errors.New("--owner does not match --dialog")
	}
	dates, err := opts.Window.parse()
	if err != nil {
		return CoverageReport{}, err
	}
	var observations []CoverageObservation
	err = transaction(ctx, path, "ro", false, func(tx *sql.Tx) error {
		version, err := readSchemaVersion(ctx, tx)
		if err != nil {
			return err
		}
		if forUpdate {
			if err := checkBasicChatOwner(ctx, tx, opts.ChannelID, opts.OwnerID, version); err != nil {
				return err
			}
		}
		observations, err = readTargetCoverage(ctx, tx, target, dates.Bounds(), version)
		return err
	})
	if err != nil {
		return CoverageReport{}, err
	}
	return summarizeCoverage(ctx, opts, dates, observations)
}

func readCoverageForRange(ctx context.Context, tx *sql.Tx, channel int64, bounds archivecalendar.Interval) ([]CoverageObservation, error) {
	version, err := readSchemaVersion(ctx, tx)
	if err != nil {
		return nil, err
	}
	return readTargetCoverage(ctx, tx, archiveTarget{channel: channel}, bounds, version)
}

func readTargetCoverage(ctx context.Context, tx *sql.Tx, target archiveTarget, bounds archivecalendar.Interval,
	version int64) ([]CoverageObservation, error) {
	if version == legacyVersion {
		if target.dialog != "" {
			return nil, nil
		}
		return readLegacyCoverage(ctx, tx, target.channel)
	}
	return readCoverage(ctx, tx, target, bounds)
}

func summarizeCoverage(ctx context.Context, opts CoverageOptions, dates archivecalendar.Range, observations []CoverageObservation) (CoverageReport, error) {
	bounds := dates.Bounds()
	report := CoverageReport{CoverageOptions: opts, Days: []CoverageDay{}, Scopes: []ScopeCoverage{},
		Observations: []CoverageObservation{}, Unattributed: []CoverageObservation{},
		Interrupted: []CoverageObservation{}, Unfinished: []CoverageObservation{}}
	slices.SortFunc(observations, func(a, b CoverageObservation) int {
		if a.StartedAt != b.StartedAt {
			if a.StartedAt < b.StartedAt {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	intervals := make(map[CoverageScope][]archivecalendar.Interval)
	for _, o := range observations {
		if o.Interval != nil && (o.Interval.End <= bounds.Start || o.Interval.Start >= bounds.End) {
			continue
		}
		if o.Account == "" {
			report.Unattributed = append(report.Unattributed, o)
			continue
		}
		if (opts.Account != "" && o.Account != opts.Account) || (opts.OwnerID != 0 && o.OwnerID != opts.OwnerID) {
			continue
		}
		scope := o.CoverageScope
		if _, ok := intervals[scope]; !ok {
			intervals[scope] = nil
		}
		switch o.Outcome {
		case "running":
			report.Unfinished = append(report.Unfinished, o)
		case "failed", "cancelled":
			report.Interrupted = append(report.Interrupted, o)
		case "complete", "empty":
			o.Interval = confirmedInterval(o)
			report.Observations = append(report.Observations, o)
			if o.Interval != nil && o.Interval.Start < bounds.End && o.Interval.End > bounds.Start {
				intervals[scope] = append(intervals[scope], archivecalendar.Interval{
					Start: max(bounds.Start, o.Interval.Start), End: min(bounds.End, o.Interval.End),
				})
			}
		default:
			report.Observations = append(report.Observations, o)
		}
	}
	for scope, confirmed := range intervals {
		report.Scopes = append(report.Scopes, summarizeScope(scope, bounds, confirmed))
	}
	sort.Slice(report.Scopes, func(i, j int) bool {
		a, b := report.Scopes[i], report.Scopes[j]
		if a.Account != b.Account {
			return a.Account < b.Account
		}
		return a.OwnerID < b.OwnerID
	})
	for day := dates.First; !day.After(dates.Last); day = day.AddDate(0, 0, 1) {
		if err := ctx.Err(); err != nil {
			return CoverageReport{}, err
		}
		d := CoverageDay{Date: day.Format(archivecalendar.Layout), Interval: dates.Day(day), Status: "need_check"}
		if d.Start == d.End {
			d.Status = "skipped"
		} else {
			for _, scope := range report.Scopes {
				ranges := scope.ConfirmedIntervals
				i := sort.Search(len(ranges), func(i int) bool { return ranges[i].End > d.Start })
				if i < len(ranges) && ranges[i].Start <= d.Start && ranges[i].End >= d.End {
					d.Status = "confirmed"
					d.ConfirmedBy = append(d.ConfirmedBy, scope.CoverageScope)
				}
			}
		}
		report.Days = append(report.Days, d)
	}
	return report, nil
}

func confirmedInterval(o CoverageObservation) *archivecalendar.Interval {
	if o.Origin != "live" || o.Interval == nil {
		return o.Interval
	}
	// Older attempts also stored the full requested range. Finishing after
	// midnight cannot establish coverage for time that was open at the start.
	end := min(o.Interval.End, o.StartedAt)
	if o.StartedAt == 0 || end <= o.Interval.Start {
		return nil
	}
	return &archivecalendar.Interval{Start: o.Interval.Start, End: end}
}

func summarizeScope(scope CoverageScope, bounds archivecalendar.Interval, intervals []archivecalendar.Interval) ScopeCoverage {
	sort.Slice(intervals, func(i, j int) bool { return intervals[i].Start < intervals[j].Start })
	summary := ScopeCoverage{CoverageScope: scope, ConfirmedIntervals: []archivecalendar.Interval{},
		Gaps: []archivecalendar.Interval{}}
	for _, interval := range intervals {
		n := len(summary.ConfirmedIntervals)
		if n > 0 && summary.ConfirmedIntervals[n-1].End >= interval.Start {
			last := &summary.ConfirmedIntervals[n-1]
			last.End = max(last.End, interval.End)
		} else {
			summary.ConfirmedIntervals = append(summary.ConfirmedIntervals, interval)
		}
	}
	cursor := bounds.Start
	for _, interval := range summary.ConfirmedIntervals {
		if cursor < interval.Start {
			summary.Gaps = append(summary.Gaps, archivecalendar.Interval{Start: cursor, End: interval.Start})
		}
		cursor = interval.End
	}
	if cursor < bounds.End {
		summary.Gaps = append(summary.Gaps, archivecalendar.Interval{Start: cursor, End: bounds.End})
	}
	return summary
}

func readCoverage(ctx context.Context, tx *sql.Tx, target archiveTarget, bounds archivecalendar.Interval) ([]CoverageObservation, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT id, source, account, owner_id, origin, range_origin, date_from, date_to, timezone,
		       start_utc, end_utc, outcome, started_at, finished_at
		FROM coverage_observations
		WHERE channel_id = ? AND (start_utc IS NULL OR (start_utc < ? AND end_utc > ?))`,
		target.key(), bounds.End, bounds.Start)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var observations []CoverageObservation
	for rows.Next() {
		o := CoverageObservation{ChannelID: target.channel, DialogID: target.dialog}
		var start, end sql.NullInt64
		if err := rows.Scan(&o.ID, &o.Source, &o.Account, &o.OwnerID, &o.Origin, &o.RangeOrigin,
			&o.From, &o.To, &o.Timezone, &start, &end, &o.Outcome, &o.StartedAt, &o.FinishedAt); err != nil {
			return nil, err
		}
		if start.Valid && end.Valid {
			o.Interval = &archivecalendar.Interval{Start: start.Int64, End: end.Int64}
		}
		observations = append(observations, o)
	}
	return observations, rows.Err()
}
