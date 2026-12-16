package archivedb

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
	"github.com/tgsh-app/tgsh-open/internal/archiveplan"
)

type PlanOptions struct {
	CoverageOptions
	Types                              []string
	AsOf                               time.Time
	Mode                               string
	ExpectedOwner                      int64
	LocalForbidden, ExecutionForbidden bool
}

// PlanHistory reads coverage and any requested files in one snapshot. A channel
// can have many owners under one label. Only an independent owner expectation
// can conflict.
func PlanHistory(ctx context.Context, path string, opts PlanOptions) archiveplan.Plan {
	return planHistory(ctx, path, opts, nil)
}

// PlanWithTargets keeps the private routing data in the same snapshot as
// the opaque references. Only the plan itself is suitable for output.
func PlanWithTargets(ctx context.Context, path string, opts PlanOptions) (archiveplan.Plan, map[string]FileTarget) {
	targets := make(map[string]FileTarget)
	p := planHistory(ctx, path, opts, targets)
	if p.Decision != "work" {
		return p, nil
	}
	return p, targets
}

func planHistory(ctx context.Context, path string, opts PlanOptions, targets map[string]FileTarget) archiveplan.Plan {
	if opts.LocalForbidden {
		return archiveplan.Refuse("forbidden")
	}
	dates, err := archivecalendar.ParseForPlan(opts.From, opts.To, opts.Timezone)
	if err != nil || !archiveplan.ValidTypes(opts.Types) || strings.TrimSpace(path) == "" || opts.ChannelID <= 0 || opts.DialogID != "" ||
		strings.TrimSpace(opts.Account) == "" || !utf8.ValidString(opts.Account) || opts.OwnerID <= 0 ||
		opts.ExpectedOwner < 0 || opts.AsOf.IsZero() || (opts.Mode != "strict" && opts.Mode != "repeat") {
		return archiveplan.Refuse("invalid_input")
	}
	if opts.ExpectedOwner != 0 && opts.OwnerID != opts.ExpectedOwner {
		return archiveplan.Refuse("wrong_owner")
	}
	req := archiveplan.Request{Scope: archiveplan.Scope{Owner: strconv.FormatInt(opts.OwnerID, 10),
		Account: opts.Account, PeerType: "channel", PeerID: strconv.FormatInt(opts.ChannelID, 10), Feed: "main"},
		First: opts.From, Last: opts.To, Timezone: opts.Timezone, AsOf: opts.AsOf.UTC(), Mode: opts.Mode, Types: opts.Types}
	// SQLite mode=ro can still create -wal and -shm files in WAL mode.
	// Require the rollback-journal format used by the archive writer.
	if !rollbackArchive(path) {
		return archiveplan.Refuse("unavailable_store")
	}
	bounds := dates.Bounds()
	facts := archiveplan.Facts{ExecutionForbidden: opts.ExecutionForbidden}
	err = transaction(ctx, path, "ro", false, func(tx *sql.Tx) error {
		rows, err := readCoverageForRange(ctx, tx, opts.ChannelID, bounds)
		if err != nil {
			return err
		}
		for _, o := range rows {
			if err := addPlanObservation(&facts, opts, bounds, o); err != nil {
				return err
			}
		}
		if len(opts.Types) > 0 {
			facts.Catalogs, err = readPlanFiles(ctx, tx, path, opts, bounds, rows, targets)
			if err != nil {
				return err
			}
		}
		return ctx.Err()
	})
	if err != nil {
		return archiveplan.Refuse("unavailable_store")
	}
	return archiveplan.History(req, dates, facts)
}

func rollbackArchive(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var format [2]byte
	_, err = f.ReadAt(format[:], 18)
	return err == nil && format == [2]byte{1, 1}
}

func addPlanObservation(facts *archiveplan.Facts, opts PlanOptions, bounds archivecalendar.Interval, o CoverageObservation) error {
	if o.Account != "" && o.Account != opts.Account || o.OwnerID != 0 && o.OwnerID != opts.OwnerID {
		return nil
	}
	if o.Interval != nil {
		if o.Interval.Start >= o.Interval.End {
			return errors.New("invalid coverage interval")
		}
		if o.Interval.End <= bounds.Start || o.Interval.Start >= bounds.End {
			return nil
		}
	}
	if o.Origin == "import" || o.Origin == "legacy" {
		claim := o.Outcome == "complete" || o.Outcome == "empty"
		if o.OwnerID != 0 || o.Outcome != "saved" && !claim ||
			claim && (o.Origin != "import" || o.Account == "" || o.RangeOrigin != "declared" || o.Interval == nil) {
			return errors.New("invalid import observation")
		}
		facts.Unattributed = true
		// Neither form records an import timestamp or a verified owner.
		// A declared window alone does not imply --confirm-complete.
		if claim {
			facts.Claims = append(facts.Claims, *o.Interval)
		}
		return nil
	}
	if o.Origin != "live" || o.Source != gotd || o.RangeOrigin != "request" || o.CoverageScope != opts.CoverageScope ||
		o.Interval == nil || o.ID == "" || o.StartedAt == 0 ||
		(o.FinishedAt != 0 && o.FinishedAt < o.StartedAt) {
		return errors.New("invalid live observation")
	}
	if o.StartedAt > opts.AsOf.Unix() {
		return nil
	}
	if o.FinishedAt != 0 && o.FinishedAt > opts.AsOf.Unix() {
		o.Outcome = "running"
	}
	e := archiveplan.Evidence{ID: digest([]byte(o.ID)), Method: "history", At: time.Unix(o.StartedAt, 0).UTC(), Window: archiveplan.UTC(*o.Interval)}
	switch o.Outcome {
	case "complete", "empty":
		i := confirmedInterval(o)
		if i == nil || i.End <= bounds.Start {
			return nil
		}
		e.Window = archiveplan.UTC(*i)
		e.Quality = "proven"
		if o.Outcome == "empty" {
			e.Quality = "empty"
		}
	case "saved":
		e.Quality = "unknown"
	case "failed", "cancelled":
		e.Quality = "interrupted"
	case "running":
		e.Quality = "pending"
	default:
		return errors.New("invalid history outcome")
	}
	facts.Evidence = append(facts.Evidence, e)
	return nil
}
