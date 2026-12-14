package archivedb

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
)

// ArchiveSummary deliberately contains no display metadata or message payloads.
// Local counts always describe the database, never an account's observations.
type ArchiveSummary struct {
	Format  string `json:"format"`
	Version int    `json:"version"`
	Peer    struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"peer"`
	Window
	archivecalendar.Interval
	AsOfUTC int64 `json:"as_of_utc"`
	Local   struct {
		PeerStatus     string         `json:"peer_status"`
		Counts         SummaryCounts  `json:"counts"`
		AvailableFiles []SummaryFile  `json:"available_files"`
		ImportRecords  SummaryRecords `json:"import_records"`
		ImportedDays   []SummaryDay   `json:"imported_days"`
	} `json:"local"`
	Coverage struct {
		Scope         string         `json:"scope"`
		OwnerID       *string        `json:"owner_id"`
		NetworkAccess string         `json:"network_access"`
		Records       SummaryRecords `json:"records"`
		Days          []SummaryDay   `json:"days"`
		NetworkDays   []SummaryDay   `json:"network_days"`
	} `json:"coverage"`
}

type SummaryCounts struct {
	Messages           int64 `json:"messages"`
	Observations       int64 `json:"observations"`
	StoredObservations int64 `json:"stored_observations"`
	Omitted            int64 `json:"omitted_observations"`
	Missing            int64 `json:"missing_observations"`
	Unsupported        int64 `json:"unsupported_observations"`
	NoFile             int64 `json:"no_file_observations"`
	MissingBlob        int64 `json:"missing_blob_observations"`
	AvailableMessages  int64 `json:"available_messages"`
	AvailableVariants  int64 `json:"available_variants"`
	AvailableFiles     int64 `json:"available_files"`
	AvailableBytes     int64 `json:"available_bytes"`
}

type SummaryFile struct {
	SHA256       string `json:"sha256"`
	Bytes        int64  `json:"bytes"`
	Messages     int64  `json:"messages"`
	Observations int64  `json:"observations"`
}

type SummaryRecords struct {
	Total           int64 `json:"total"`
	Complete        int64 `json:"complete"`
	Empty           int64 `json:"empty"`
	Saved           int64 `json:"saved"`
	Failed          int64 `json:"failed"`
	Cancelled       int64 `json:"cancelled"`
	Running         int64 `json:"running"`
	Absent          int64 `json:"absent"`
	AccessDenied    int64 `json:"access_denied"`
	UnknownOutcome  int64 `json:"unknown_outcome"`
	UnknownInterval int64 `json:"unknown_interval"`
}

type SummaryDay struct {
	Date string `json:"date"`
	archivecalendar.Interval
	WindowState string `json:"window_state"`
	Status      string `json:"status"`
	Recorded    bool   `json:"recorded"`
}

// CoverageSummary reads a single consistent, read-only snapshot. An optional
// account+owner pair filters coverage only. No account is inferred for rows.
func CoverageSummary(ctx context.Context, path string, opts CoverageOptions) (ArchiveSummary, error) {
	return coverageSummaryAt(ctx, path, opts, time.Now().Unix())
}

func coverageSummaryAt(ctx context.Context, path string, opts CoverageOptions, now int64) (ArchiveSummary, error) {
	if strings.TrimSpace(path) == "" || opts.ChannelID <= 0 || opts.DialogID != "" {
		return ArchiveSummary{}, errors.New("archive coverage --summary requires --db FILE and a typed positive channel ID")
	}
	if opts.OwnerID < 0 || (opts.Account == "") != (opts.OwnerID == 0) ||
		(opts.Account != "" && strings.TrimSpace(opts.Account) == "") {
		return ArchiveSummary{}, errors.New("archive coverage --summary requires --account and positive --owner together, or neither")
	}
	dates, err := opts.Window.parse()
	if err != nil {
		return ArchiveSummary{}, err
	}
	r := ArchiveSummary{Format: "tgsh-open.archive-summary", Version: 1, Window: opts.Window,
		Interval: dates.Bounds(), AsOfUTC: now}
	r.Peer.Type, r.Peer.ID = "channel", strconv.FormatInt(opts.ChannelID, 10)
	r.Local.AvailableFiles = []SummaryFile{}
	r.Coverage.Scope, r.Coverage.NetworkAccess = "archive", "unknown"
	if opts.OwnerID > 0 {
		r.Coverage.Scope = "account_owner"
		owner := strconv.FormatInt(opts.OwnerID, 10)
		r.Coverage.OwnerID = &owner
	}
	err = transaction(ctx, path, "ro", false, func(tx *sql.Tx) error {
		version, err := readSchemaVersion(ctx, tx)
		if err != nil {
			return err
		}
		var present bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM channels WHERE id = ?)`, opts.ChannelID).Scan(&present); err != nil {
			return err
		}
		r.Local.PeerStatus = "absent"
		if present {
			r.Local.PeerStatus = "present"
		}
		if err := readSummaryCounts(ctx, tx, opts.ChannelID, version, &r); err != nil {
			return err
		}
		observations, err := readTargetCoverage(ctx, tx, archiveTarget{channel: opts.ChannelID}, r.Interval, version)
		if err != nil {
			return err
		}
		var imports, selected, network []CoverageObservation
		for _, o := range observations {
			if o.Interval != nil && (o.Interval.End <= r.Start || o.Interval.Start >= r.End) {
				continue
			}
			if o.Origin == "import" || o.Origin == "legacy" {
				imports = append(imports, o)
			}
			if opts.OwnerID > 0 && (o.Account != opts.Account || o.OwnerID != opts.OwnerID) {
				continue
			}
			selected = append(selected, o)
			if o.Origin == "live" && o.OwnerID > 0 && o.Account != "" {
				network = append(network, o)
			}
		}
		r.Local.ImportRecords = countSummaryRecords(imports)
		r.Coverage.Records = countSummaryRecords(selected)
		// Reuse the coverage union rules: different accounts and owners cannot
		// jointly complete a day. Imports retain owner zero.
		plain := CoverageOptions{ChannelID: opts.ChannelID, Window: opts.Window}
		if r.Local.ImportedDays, err = summaryDays(ctx, plain, dates, imports, now); err != nil {
			return err
		}
		if r.Coverage.Days, err = summaryDays(ctx, opts, dates, selected, now); err != nil {
			return err
		}
		r.Coverage.NetworkDays, err = summaryDays(ctx, opts, dates, network, now)
		return err
	})
	if err != nil {
		return ArchiveSummary{}, err
	}
	return r, nil
}

func readSummaryCounts(ctx context.Context, tx *sql.Tx, channel, version int64, r *ArchiveSummary) error {
	// The projection excludes text, names, paths, MIME metadata and blob data.
	// length(BLOB) obtains its length without loading its payload into Go.
	const filter = `o.channel_id = ? AND o.date >= ? AND o.date < ?`
	args := []any{channel, r.Start, r.End}
	unsupportedExpr := "0"
	if version >= mediaVersion {
		unsupportedExpr = "(o.unsupported_type <> '')"
	}
	err := tx.QueryRowContext(ctx, `SELECT count(DISTINCT o.message_id), count(*),
		coalesce(sum(o.file_status = 'stored'), 0),
		coalesce(sum(o.file_status = 'omitted'), 0), coalesce(sum(o.file_status = 'missing'), 0),
		coalesce(sum(`+unsupportedExpr+`), 0),
		coalesce(sum(o.file_status = '' AND NOT `+unsupportedExpr+`), 0),
		coalesce(sum(o.file_status = 'stored' AND b.sha256 IS NULL), 0),
		count(DISTINCT CASE WHEN b.sha256 IS NOT NULL AND o.file_status = 'stored' THEN o.message_id END)
		FROM message_observations o LEFT JOIN blobs b ON b.sha256 = o.sha256 WHERE `+filter, args...).Scan(
		&r.Local.Counts.Messages, &r.Local.Counts.Observations, &r.Local.Counts.StoredObservations,
		&r.Local.Counts.Omitted, &r.Local.Counts.Missing, &r.Local.Counts.Unsupported,
		&r.Local.Counts.NoFile, &r.Local.Counts.MissingBlob, &r.Local.Counts.AvailableMessages)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT o.sha256, length(b.data), count(DISTINCT o.message_id), count(*)
		FROM message_observations o JOIN blobs b ON b.sha256 = o.sha256
		WHERE `+filter+` AND o.file_status = 'stored'
		GROUP BY o.sha256 ORDER BY o.sha256`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var f SummaryFile
		if err := rows.Scan(&f.SHA256, &f.Bytes, &f.Messages, &f.Observations); err != nil {
			return err
		}
		r.Local.AvailableFiles = append(r.Local.AvailableFiles, f)
		r.Local.Counts.AvailableFiles++
		r.Local.Counts.AvailableBytes += f.Bytes
		r.Local.Counts.AvailableVariants += f.Messages
	}
	return rows.Err()
}

func countSummaryRecords(observations []CoverageObservation) SummaryRecords {
	var c SummaryRecords
	for _, o := range observations {
		c.Total++
		if o.Interval == nil {
			c.UnknownInterval++
		}
		switch o.Outcome {
		case "complete":
			c.Complete++
		case "empty":
			c.Empty++
		case "saved":
			c.Saved++
		case "failed":
			c.Failed++
		case "cancelled":
			c.Cancelled++
		case "running":
			c.Running++
		case "absent":
			c.Absent++
		case "access_denied":
			c.AccessDenied++
		default:
			c.UnknownOutcome++
		}
	}
	return c
}

func summaryDays(ctx context.Context, opts CoverageOptions, dates archivecalendar.Range, observations []CoverageObservation, now int64) ([]SummaryDay, error) {
	// Copy intervals: legacy live confirmation is capped at attempt start by
	// summarizeCoverage; no evidence may confirm the unfinished current day.
	bounded := make([]CoverageObservation, 0, len(observations))
	for _, o := range observations {
		if o.Interval != nil && (o.Outcome == "complete" || o.Outcome == "empty") {
			interval := *o.Interval
			interval.End = min(interval.End, now)
			if interval.End <= interval.Start {
				continue
			}
			o.Interval = &interval
		}
		bounded = append(bounded, o)
	}
	report, err := summarizeCoverage(ctx, opts, dates, bounded)
	if err != nil {
		return nil, err
	}
	days := make([]SummaryDay, 0, len(report.Days))
	for _, d := range report.Days {
		day := SummaryDay{Date: d.Date, Interval: d.Interval, Status: d.Status, WindowState: "closed"}
		switch {
		case d.Start == d.End:
			day.WindowState = "skipped"
		case d.Start >= now:
			day.WindowState = "future"
		case d.End > now:
			day.WindowState = "open"
		}
		for _, o := range observations {
			if o.Interval != nil && o.Interval.Start < d.End && o.Interval.End > d.Start && d.Start < d.End {
				day.Recorded = true
				break
			}
		}
		if day.Status == "need_check" {
			for _, scope := range report.Scopes {
				for _, interval := range scope.ConfirmedIntervals {
					if interval.Start < d.End && interval.End > d.Start {
						day.Status = "partial"
						break
					}
				}
			}
		}
		days = append(days, day)
	}
	return days, nil
}
