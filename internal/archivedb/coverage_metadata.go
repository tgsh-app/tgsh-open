package archivedb

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
)

const coverageSchema = `CREATE TABLE coverage_observations (` + coverageID + numericArchiveFK +
	coverageFields + legacyCoverageFields + coverageConstraints + coverageIndex

const coverageID = `
    id TEXT PRIMARY KEY NOT NULL,
`

const coverageFields = `
    source TEXT NOT NULL CHECK (source IN ('gotd', 'desktop')),
    account TEXT NOT NULL,
    owner_id INTEGER NOT NULL CHECK (owner_id >= 0),
    origin TEXT NOT NULL CHECK (origin IN ('live', 'import', 'legacy')),
    range_origin TEXT NOT NULL CHECK (range_origin IN ('request', 'declared', 'export_header', 'legacy_metadata', 'unknown')),
    date_from TEXT NOT NULL,
    date_to TEXT NOT NULL,
    timezone TEXT NOT NULL,
    start_utc INTEGER,
    end_utc INTEGER,
    outcome TEXT NOT NULL,
    started_at INTEGER NOT NULL DEFAULT 0,
    finished_at INTEGER NOT NULL DEFAULT 0,
`

const legacyCoverageFields = `
    CHECK (outcome IN ('saved', 'running', 'cancelled', 'failed', 'complete', 'empty')),
`

const dialogCoverageFields = `
    CHECK (outcome IN ('saved', 'running', 'cancelled', 'failed', 'complete', 'empty') OR
           (typeof(channel_id) = 'text' AND outcome IN ('absent', 'access_denied'))),
    CHECK (typeof(channel_id) = 'integer' OR
           (origin = 'live' AND channel_id GLOB ('user:' || owner_id || ':*'))),
`

const coverageConstraints = `
    CHECK ((start_utc IS NULL AND end_utc IS NULL AND range_origin = 'unknown') OR
           (start_utc IS NOT NULL AND end_utc IS NOT NULL AND start_utc < end_utc AND range_origin <> 'unknown')),
    CHECK ((origin = 'live') = (owner_id > 0) AND (origin <> 'live' OR
           (source = 'gotd' AND account <> '' AND range_origin = 'request'))),
    CHECK (outcome NOT IN ('complete', 'empty') OR
           (account <> '' AND range_origin IN ('request', 'declared'))),
    CHECK (outcome NOT IN ('running', 'failed', 'cancelled') OR origin = 'live')
) STRICT;
`

const coverageIndex = `
CREATE INDEX coverage_channel ON coverage_observations(channel_id);
`

type Window struct {
	From     string `json:"from,omitempty"`
	To       string `json:"to,omitempty"`
	Timezone string `json:"timezone,omitempty"`
}

func (w Window) parse() (archivecalendar.Range, error) {
	return archivecalendar.Parse(w.From, w.To, w.Timezone)
}

type CoverageScope struct {
	Account string `json:"account,omitempty"`
	OwnerID int64  `json:"owner_id,omitempty"`
}

type CoverageObservation struct {
	ID        string   `json:"id,omitempty"`
	ChannelID int64    `json:"channel_id,omitempty"`
	DialogID  DialogID `json:"dialog_id,omitempty"`
	Source    string   `json:"source"`
	CoverageScope
	Origin      string `json:"origin"`
	RangeOrigin string `json:"range_origin"`
	Window
	Interval   *archivecalendar.Interval `json:"interval,omitempty"`
	Outcome    string                    `json:"outcome"`
	StartedAt  int64                     `json:"started_at,omitempty"`
	FinishedAt int64                     `json:"finished_at,omitempty"`
}

func setSavedWindow(o *CoverageObservation, window Window, origin string) {
	o.RangeOrigin = "unknown"
	if dates, err := window.parse(); err == nil {
		bounds := dates.Bounds()
		o.RangeOrigin, o.Window, o.Interval = origin, window, &bounds
	}
}

// Imports and legacy rows with the same coverage metadata represent the same
// fact. Live attempts always have separate IDs, including exact replays.
func setSavedID(o *CoverageObservation) error {
	data, err := json.Marshal(o)
	if err != nil {
		return err
	}
	o.ID = digest(data)
	return nil
}

func writeCoverage(ctx context.Context, tx *sql.Tx, o CoverageObservation) error {
	var start, end any
	if o.Interval != nil {
		start, end = o.Interval.Start, o.Interval.End
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO coverage_observations
		    (id, channel_id, source, account, owner_id, origin, range_origin, date_from, date_to, timezone,
		     start_utc, end_utc, outcome, started_at, finished_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		o.ID, (archiveTarget{channel: o.ChannelID, dialog: o.DialogID}).key(), o.Source, o.Account, o.OwnerID, o.Origin, o.RangeOrigin, o.From, o.To, o.Timezone,
		start, end, o.Outcome, o.StartedAt, o.FinishedAt)
	if err == nil && o.Origin == "live" {
		return requireOne(res)
	}
	return err
}

func readLegacyCoverage(ctx context.Context, tx *sql.Tx, channel int64) ([]CoverageObservation, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT DISTINCT channel_id, source, date_from, date_to, timezone FROM channel_sources
		WHERE (? = 0 OR channel_id = ?)
		ORDER BY channel_id, source, date_from, date_to, timezone`, channel, channel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var observations []CoverageObservation
	seen := make(map[string]bool)
	for rows.Next() {
		o := CoverageObservation{Origin: "legacy", Outcome: "saved"}
		var window Window
		if err := rows.Scan(&o.ChannelID, &o.Source, &window.From, &window.To, &window.Timezone); err != nil {
			return nil, err
		}
		setSavedWindow(&o, window, "legacy_metadata")
		if err := setSavedID(&o); err != nil {
			return nil, err
		}
		if !seen[o.ID] {
			observations = append(observations, o)
			seen[o.ID] = true
		}
	}
	return observations, rows.Err()
}

func migrateCoverage(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, coverageSchema); err != nil {
		return err
	}
	observations, err := readLegacyCoverage(ctx, tx, 0)
	if err != nil {
		return err
	}
	for _, o := range observations {
		if err := writeCoverage(ctx, tx, o); err != nil {
			return err
		}
	}
	return nil
}
