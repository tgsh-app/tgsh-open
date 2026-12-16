package archivedb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strconv"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
	"github.com/tgsh-app/tgsh-open/internal/archiveplan"
)

// The feed identifies an owner, but has no account, pass ID or observation
// time. Limit the inventory to dates with a matching published pass. Exclude
// dates where another label or a later publication could explain the row.
func planFileWindows(opts PlanOptions, bounds archivecalendar.Interval, rows []CoverageObservation) (eligible, excluded []archivecalendar.Interval, knownEmpty bool) {
	var empty []archivecalendar.Interval
	for _, o := range rows {
		if o.Origin != "live" || o.OwnerID != opts.OwnerID || o.Source != gotd ||
			(o.Outcome != "complete" && o.Outcome != "saved" && o.Outcome != "empty") {
			continue
		}
		i := confirmedInterval(o)
		if i == nil {
			continue
		}
		if o.Account != opts.Account || o.FinishedAt == 0 || o.FinishedAt > opts.AsOf.Unix() || o.StartedAt > opts.AsOf.Unix() {
			if o.Outcome != "empty" {
				excluded = append(excluded, *i)
			}
			continue
		}
		if o.Outcome == "empty" {
			empty = append(empty, *i)
		} else {
			eligible = append(eligible, *i)
		}
	}
	eligible, _ = archivecalendar.Coverage(bounds, eligible)
	excluded, _ = archivecalendar.Coverage(bounds, excluded)
	_, gaps := archivecalendar.Coverage(bounds, empty)
	// No manifest ties a nonempty history pass to an exhaustive list of
	// attachments. Only a proven empty window can establish a known zero.
	return eligible, excluded, bounds.Start < bounds.End && len(gaps) == 0 && len(eligible) == 0
}

func containsDate(windows []archivecalendar.Interval, date int64) bool {
	i := sort.Search(len(windows), func(i int) bool { return windows[i].End > date })
	return i < len(windows) && windows[i].Start <= date
}

func readPlanFiles(ctx context.Context, tx *sql.Tx, opts PlanOptions, bounds archivecalendar.Interval, coverage []CoverageObservation) (map[string]*archiveplan.Catalog, error) {
	eligible, excluded, empty := planFileWindows(opts, bounds, coverage)
	catalogs := make(map[string]*archiveplan.Catalog)
	for _, kind := range opts.Types {
		if kind != "video" {
			catalogs[kind] = &archiveplan.Catalog{ExpectedKnown: empty, Items: make(map[string]archiveplan.FileCheck)}
		}
	}
	if len(catalogs) == 0 || len(eligible) == 0 {
		return catalogs, nil
	}
	version, err := readSchemaVersion(ctx, tx)
	if err != nil || version < incrementalVersion {
		return catalogs, err
	}
	columns, err := observationColumns(ctx, tx, "text")
	if err != nil {
		return nil, err
	}
	// No preferred-message projection, path lookup or join on blob hash.
	// Each feed key has exactly one primary attachment at most.
	rows, err := tx.QueryContext(ctx, `
		SELECT message_id, digest, token, `+columns+`
		FROM observation_feed JOIN message_observations USING (channel_id, message_id, source, digest)
		WHERE channel_id = ? AND owner_id = ? AND source = 'gotd'
		  AND date >= ? AND date < ? AND user_direction = ''
		  AND (((media = 'photo' OR unsupported_type = 'messageMediaPhoto') AND ?)
		    OR ((media = 'document' OR unsupported_type = 'messageMediaDocument') AND ?))
		ORDER BY sequence`, opts.ChannelID, opts.OwnerID, bounds.Start, bounds.End, catalogs["photo"] != nil, catalogs["document"] != nil)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var message int64
		var hash, token string
		o, err := scanObservation(rows, &message, &hash, &token)
		if err != nil {
			return nil, err
		}
		if o.Attachment == nil || !containsDate(eligible, o.Date) || containsDate(excluded, o.Date) {
			continue
		}
		kind := o.Media
		switch o.Attachment.UnsupportedType {
		case "messageMediaPhoto":
			kind = "photo"
		case "messageMediaDocument":
			kind = "document"
		}
		c := catalogs[kind]
		if c == nil {
			continue
		}
		// writeMessage hashes the complete normalized observation (including
		// the attachment identity and SHA). A swapped pointer cannot prove it.
		normalized, err := json.Marshal(o)
		if err != nil {
			return nil, err
		}
		check, err := checkPlanFile(ctx, tx, opts, message, o, digest(normalized) == hash)
		if err != nil {
			return nil, err
		}
		key := observationKey{target: archiveTarget{channel: opts.ChannelID}, message: message, source: o.Source, digest: hash}
		ref, err := json.Marshal([]string{opts.Account, strconv.FormatInt(opts.OwnerID, 10), key.String(), token,
			o.Media, o.Attachment.MediaID, o.Attachment.Rendition})
		if err != nil {
			return nil, err
		}
		c.Items[digest(ref)] = check
	}
	return catalogs, rows.Err()
}

func checkPlanFile(ctx context.Context, tx *sql.Tx, opts PlanOptions, message int64, o Observation, intact bool) (archiveplan.FileCheck, error) {
	a := o.Attachment
	check := archiveplan.FileCheck{State: "unverified"}
	switch a.Status {
	case unsupported:
		check.State = unsupported
	case missing, omitted:
		check.State = missing
		if !intact {
			return check, nil
		}
		ok, err := canPlanBackfill(ctx, tx, opts, message, o)
		check.Fetchable = ok
		return check, err
	case stored:
		if a.SHA256 == "" {
			return check, nil
		}
		// Fetch at most one bounded blob at a time, never in the ordered
		// observation query. A zero-byte document is a valid blob.
		var size int64
		var data []byte
		err := tx.QueryRowContext(ctx, `SELECT length(data),
			CASE WHEN length(data) <= ? THEN data END FROM blobs WHERE sha256 = ?`,
			MaxAttachmentBytes, a.SHA256).Scan(&size, &data)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			check.State = missing
		case err != nil:
			return check, err
		case a.Size != nil && size != *a.Size:
			check.State = "damaged"
		case size > MaxAttachmentBytes:
			// The bytes were not read. Size alone cannot prove corruption.
			return check, nil
		case digest(data) != a.SHA256:
			check.State = "damaged"
		case intact && a.Size != nil:
			check.State = "verified"
		}
	}
	// readAttachmentTarget verifies stored blobs before doing anything
	// online. It cannot replace corrupt or lost stored bytes.
	check.NoRoute = a.Status == stored && (check.State == missing || check.State == "damaged")
	return check, nil
}

// Backfill targets a public broadcast by username and a 32-bit message,
// not a particular revision. Require an unambiguous local candidate and
// leave public access, owner, peer and media revalidation to execution.
func canPlanBackfill(ctx context.Context, tx *sql.Tx, opts PlanOptions, message int64, o Observation) (bool, error) {
	a := o.Attachment
	id, err := strconv.ParseInt(a.MediaID, 10, 64)
	if err != nil || id == 0 || strconv.FormatInt(id, 10) != a.MediaID || message <= 0 || message > math.MaxInt32 ||
		a.Size != nil && (*a.Size < 0 || *a.Size > MaxAttachmentBytes) ||
		a.Kind == "document" && a.Rendition != "" || a.Kind == "photo" && a.Size != nil && *a.Size == 0 {
		return false, nil
	}
	var ok bool
	err = tx.QueryRowContext(ctx, `
		SELECT (SELECT count(*) FROM message_observations WHERE channel_id = ? AND message_id = ?) = 1
		AND EXISTS (
			SELECT 1 FROM coverage_observations c JOIN channel_sources s
				USING (channel_id, source, date_from, date_to, timezone)
			WHERE c.channel_id = ? AND c.owner_id = ? AND c.account = ? AND c.origin = 'live'
			  AND c.source = 'gotd' AND c.outcome IN ('complete','saved')
			  AND c.start_utc <= ? AND c.end_utc > ? AND c.started_at > ?
			  AND c.finished_at > 0 AND c.finished_at <= ?
			  AND s.name GLOB '*[A-Za-z]*' AND s.name NOT GLOB '*[^A-Za-z0-9_]*'
			  AND NOT EXISTS (
				SELECT 1 FROM channel_sources other
				WHERE other.channel_id = s.channel_id AND other.source = s.source
				  AND other.date_from = s.date_from AND other.date_to = s.date_to
				  AND other.timezone = s.timezone AND other.name <> s.name
			  )
		)`, opts.ChannelID, message, opts.ChannelID, opts.OwnerID, opts.Account, o.Date, o.Date, o.Date, opts.AsOf.Unix()).Scan(&ok)
	return ok, err
}
