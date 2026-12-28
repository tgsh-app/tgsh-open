package archivedb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"os"
	"strconv"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
	"github.com/tgsh-app/tgsh-open/internal/archiveplan"
)

// FileTarget pins a public route and an exact revision, including the
// edit date, caption, media ID, rendition and declared size.
type FileTarget struct {
	Message  int64
	Username string
	revision string
	ref      string
}

func (t FileTarget) Match(edit int64, o Observation) error {
	item, err := historyItem(t.Message, edit, o)
	if err != nil || item.Revision != t.revision {
		return ErrAttachmentConflict
	}
	return nil
}

// A pass, including one with no primary files, is the unit of proof.
// The owner feed by itself cannot identify a pass, account or cutoff.
func readPlanFiles(ctx context.Context, tx *sql.Tx, path string, opts PlanOptions, bounds archivecalendar.Interval, coverage []CoverageObservation, targets map[string]FileTarget) (map[string]*archiveplan.Catalog, error) {
	catalogs := make(map[string]*archiveplan.Catalog)
	for _, kind := range opts.Types {
		if kind != "video" {
			catalogs[kind] = &archiveplan.Catalog{Items: make(map[string]archiveplan.FileCheck)}
		}
	}
	version, err := readSchemaVersion(ctx, tx)
	if err != nil || version < manifestVersion || len(catalogs) == 0 {
		return catalogs, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return catalogs, err
	}
	binding, err := manifestBinding(ctx, tx, path, info)
	if err != nil || binding == "" {
		return catalogs, err
	}
	columns, err := observationColumns(ctx, tx, "text")
	if err != nil {
		return nil, err
	}
	lookup, err := tx.PrepareContext(ctx, `SELECT `+columns+`
		FROM observation_feed JOIN message_observations USING(channel_id,message_id,source,digest)
		WHERE channel_id=? AND owner_id=? AND message_id=? AND source='gotd' AND digest=? AND token=? AND user_direction=''`)
	if err != nil {
		return nil, err
	}
	defer lookup.Close()
	var proof []archivecalendar.Interval
	uncertain := make(map[string]bool)
	versions := make(map[int64]channelItem)
	conflicts := make(map[int64]bool)
	files := make(map[string]*plannedFile)
	for _, pass := range coverage {
		if pass.Origin != "live" || pass.Source != gotd || pass.CoverageScope != opts.CoverageScope ||
			pass.FinishedAt == 0 || pass.FinishedAt > opts.AsOf.Unix() || pass.StartedAt > opts.AsOf.Unix() ||
			(pass.Outcome != "complete" && pass.Outcome != "empty" && pass.Outcome != "saved") {
			continue
		}
		window := confirmedInterval(pass)
		if window == nil || window.End <= bounds.Start {
			continue
		}
		var name string
		items, valid, err := readManifest(ctx, tx, pass, binding, &name)
		if errors.Is(err, errManifestChanged) {
			// A damaged list could hide a newer version even when an
			// overlapping intact pass covers every requested second.
			uncertain["photo"], uncertain["document"] = true, true
			continue
		}
		if err != nil {
			return nil, err
		}
		if !valid {
			continue
		}
		proof = append(proof, *window)
		for _, item := range items {
			if item.Date < bounds.Start || item.Date >= bounds.End || item.Date >= window.End {
				continue
			}
			kind := item.fileKind()
			if prev, ok := versions[item.Message]; ok && prev.Revision != item.Revision {
				// Neither publication order nor the preferred message picks
				// the correct revision for an overlapping history request.
				uncertain[prev.fileKind()], uncertain[kind] = true, true
				conflicts[item.Message] = true
			}
			versions[item.Message] = item
			switch item.Kind {
			case "", "webpage":
				// A zero-file claim still needs the original post.
				_, intact, err := boundObservation(ctx, lookup, opts, item)
				if err != nil {
					return nil, err
				}
				if !intact {
					uncertain["photo"], uncertain["document"] = true, true
				}
				continue
			case "photo", "document":
			case "messageMediaPhoto", "messageMediaDocument":
				uncertain[kind] = true
			default:
				// The reader did not enumerate any nested primary media.
				uncertain["photo"], uncertain["document"] = true, true
				continue
			}
			c := catalogs[kind]
			if c == nil {
				continue
			}
			key, err := item.fileKey(binding, opts.CoverageScope, opts.ChannelID)
			if err != nil {
				return nil, err
			}
			f := files[key]
			if f == nil {
				f = &plannedFile{item: item, name: name}
				files[key] = f
			} else if f.name != name {
				f.name = ""
			}
			if err := f.observe(ctx, tx, lookup, opts, item, pass.ID, pass.FinishedAt); err != nil {
				return nil, err
			}
		}
	}
	var deliveries bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type='table' AND name='channel_backfills')`).Scan(&deliveries); err != nil {
		return nil, err
	}
	for key, f := range files {
		if deliveries && f.missingSince != 0 {
			if err := f.backfills(ctx, tx, lookup, opts, key); err != nil {
				return nil, err
			}
		}
		// An edit timestamp alone can distinguish two revisions sharing
		// one public observation. Backfill addresses only a message ID.
		if conflicts[f.item.Message] {
			f.check.Fetchable = false
		}
		if targets != nil && f.check.Fetchable && f.name != "" && f.item.Size != nil &&
			(f.item.Kind != "photo" || f.item.Rendition != "") {
			targets[key] = FileTarget{Message: f.item.Message, Username: f.name, revision: f.item.Revision, ref: key}
		}
		catalogs[f.item.fileKind()].Items[key] = f.check
	}
	_, gaps := archivecalendar.Coverage(bounds, proof)
	for kind, c := range catalogs {
		c.ExpectedKnown = bounds.Start < bounds.End && len(gaps) == 0 && !uncertain[kind]
	}
	return catalogs, nil
}

// Fold deliveries independently of pass order. A successful read can
// satisfy an earlier or later omission. Conflicting stored hashes or a
// broken observation binding cannot be resolved by choosing a winner.
type plannedFile struct {
	name         string
	item         channelItem
	missingSince int64
	hash         string
	check        archiveplan.FileCheck
}

func (f *plannedFile) observe(ctx context.Context, tx *sql.Tx, lookup *sql.Stmt, opts PlanOptions, item channelItem, pass string, finished int64) error {
	if f.check.State == "unverified" {
		return nil
	}
	o, intact, err := boundObservation(ctx, lookup, opts, item)
	if err != nil {
		return err
	}
	a := o.Attachment
	if !intact || a == nil || pass == "" && a.Status != stored {
		f.check = archiveplan.FileCheck{State: "unverified"}
		return nil
	}
	if a.Status == stored {
		if f.hash != "" {
			if f.hash != a.SHA256 {
				f.check = archiveplan.FileCheck{State: "unverified"}
			}
			// The same hash and revision share one blob in this snapshot.
			return nil
		}
		f.hash = a.SHA256
	} else if a.Status == missing || a.Status == omitted {
		if f.missingSince == 0 || f.missingSince > finished {
			f.missingSince = finished
		}
		if f.hash != "" || f.check.State == missing && !f.check.Fetchable {
			return nil
		}
	}
	f.check, err = checkPlanFile(ctx, tx, opts, pass, item.Message, o)
	return err
}

func (f *plannedFile) backfills(ctx context.Context, tx *sql.Tx, lookup *sql.Stmt, opts PlanOptions, key string) error {
	deliveries, err := readDeliveries(ctx, tx, key, f.missingSince, opts.AsOf.Unix())
	if errors.Is(err, errManifestChanged) {
		f.check = archiveplan.FileCheck{State: "unverified"}
		return nil
	}
	if err != nil {
		return err
	}
	for _, d := range deliveries {
		item := f.item
		item.Digest, item.Token = d.Digest, d.Token
		if err := f.observe(ctx, tx, lookup, opts, item, "", 0); err != nil {
			return err
		}
	}
	return nil
}

func (item channelItem) fileKind() string {
	switch item.Kind {
	case "messageMediaPhoto":
		return "photo"
	case "messageMediaDocument":
		return "document"
	}
	return item.Kind
}

var errManifestChanged = errors.New("channel manifest changed")

func readManifest(ctx context.Context, tx *sql.Tx, pass CoverageObservation, binding string, sourceName *string) ([]channelItem, bool, error) {
	var name, checksum string
	err := tx.QueryRowContext(ctx, `SELECT source_name,checksum FROM channel_manifests
		WHERE pass_id=? AND binding=?`, pass.ID, binding).Scan(&name, &checksum)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT message_id,sent_at,edit_date,kind,media_id,rendition,expected_size,revision,digest,feed_token
		FROM channel_items WHERE pass_id=? ORDER BY message_id DESC`, pass.ID)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var items []channelItem
	for rows.Next() {
		var i channelItem
		if err := rows.Scan(&i.Message, &i.Date, &i.EditDate, &i.Kind, &i.MediaID, &i.Rendition, &i.Size, &i.Revision, &i.Digest, &i.Token); err != nil {
			return nil, false, err
		}
		items = append(items, i)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	got, err := manifestChecksum(pass, name, binding, items)
	if err != nil {
		return nil, false, err
	}
	if got != checksum {
		return nil, false, errManifestChanged
	}
	*sourceName = name
	return items, true, nil
}

func boundObservation(ctx context.Context, lookup *sql.Stmt, opts PlanOptions, item channelItem) (Observation, bool, error) {
	rows, err := lookup.QueryContext(ctx, opts.ChannelID, opts.OwnerID, item.Message, item.Digest, item.Token)
	if err != nil {
		return Observation{}, false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return Observation{}, false, rows.Err()
	}
	o, err := scanObservation(rows)
	if err != nil {
		return Observation{}, false, err
	}
	raw, err := json.Marshal(o)
	if err != nil {
		return Observation{}, false, err
	}
	got, err := historyItem(item.Message, item.EditDate, o)
	if err != nil {
		return Observation{}, false, err
	}
	return o, digest(raw) == item.Digest && got.Revision == item.Revision, nil
}

func checkPlanFile(ctx context.Context, tx *sql.Tx, opts PlanOptions, pass string, message int64, o Observation) (archiveplan.FileCheck, error) {
	a := o.Attachment
	check := archiveplan.FileCheck{State: "unverified"}
	switch a.Status {
	case unsupported:
		check.State = unsupported
	case missing, omitted:
		check.State = missing
		ok, err := canPlanBackfill(ctx, tx, opts, pass, message, o)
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
		default:
			check.State = classifyStoredBlob(a.SHA256, a.Size, size, data)
		}
	}
	// readAttachmentTarget verifies stored blobs before doing anything
	// online. It cannot replace corrupt or lost stored bytes.
	check.NoRoute = a.Status == stored && (check.State == missing || check.State == "damaged")
	return check, nil
}

// classifyStoredBlob compares a stored checksum with local blob bytes,
// reading nothing beyond the archive. A declared size mismatch and byte
// corruption, including a same-length edit, are both damaged: the first
// fails on size, the second on digest. Without a declared size, or when
// the blob exceeds the readable limit, the version data alone cannot
// prove the bytes intact and the state stays unverified.
func classifyStoredBlob(sha256 string, declared *int64, blobSize int64, data []byte) string {
	switch {
	case sha256 == "":
		return "unverified"
	case declared != nil && blobSize != *declared:
		return "damaged"
	case blobSize > MaxAttachmentBytes:
		// The bytes were not read. Size alone cannot prove corruption.
		return "unverified"
	case digest(data) != sha256:
		return "damaged"
	case declared != nil:
		return "verified"
	}
	return "unverified"
}

func validMediaTarget(message int64, a *Attachment) bool {
	id, err := strconv.ParseInt(a.MediaID, 10, 64)
	if err != nil || id == 0 || strconv.FormatInt(id, 10) != a.MediaID || message <= 0 || message > math.MaxInt32 ||
		a.Size != nil && (*a.Size < 0 || *a.Size > MaxAttachmentBytes) ||
		a.Kind == "document" && a.Rendition != "" || a.Kind == "photo" && a.Size != nil && *a.Size == 0 {
		return false
	}
	return true
}

// Backfill targets a public broadcast by username and a 32-bit message,
// not a particular revision. Require an unambiguous local candidate and
// leave public access, owner, peer and media revalidation to execution.
func canPlanBackfill(ctx context.Context, tx *sql.Tx, opts PlanOptions, pass string, message int64, o Observation) (bool, error) {
	a := o.Attachment
	if !validMediaTarget(message, a) {
		return false, nil
	}
	var ok bool
	err := tx.QueryRowContext(ctx, `
		SELECT (SELECT count(*) FROM message_observations WHERE channel_id = ? AND message_id = ?) = 1
		AND EXISTS (
			SELECT 1 FROM coverage_observations c JOIN channel_sources s
				USING (channel_id, source, date_from, date_to, timezone)
			JOIN channel_manifests m ON m.pass_id=c.id AND m.source_name=s.name
			WHERE c.id=? AND c.channel_id = ? AND c.owner_id = ? AND c.account = ? AND c.origin = 'live'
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
		)`, opts.ChannelID, message, pass, opts.ChannelID, opts.OwnerID, opts.Account, o.Date, o.Date, o.Date, opts.AsOf.Unix()).Scan(&ok)
	return ok, err
}
