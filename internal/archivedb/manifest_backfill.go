package archivedb

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"time"
)

// BackfillRead describes the source message actually downloaded. A cache
// hit, an import or a read without this context cannot supply this proof.
type BackfillRead struct {
	Planned  *FileTarget
	Account  string
	EditDate int64
	Now      func() time.Time
}

// Optional on archives without scoped backfills. Do not synthesize rows
// from previous owner reads or extend the incremental observation feed.
const backfillSchema = `
CREATE TABLE IF NOT EXISTS channel_backfills (
    file_key TEXT NOT NULL,
    observed_at INTEGER NOT NULL,
    digest TEXT NOT NULL,
    feed_token TEXT NOT NULL,
    checksum TEXT NOT NULL,
    PRIMARY KEY (file_key, observed_at, digest, feed_token)
) STRICT;`

type fileDelivery struct {
	At            int64
	Digest, Token string
}

func (d fileDelivery) checksum(key string) (string, error) {
	raw, err := json.Marshal([]any{key, d})
	if err != nil {
		return "", err
	}
	return digest(raw), nil
}

func (r BackfillRead) record(ctx context.Context, tx *sql.Tx, path string, channel, message, owner int64, fresh Observation) error {
	if r.Account == "" || r.Now == nil || owner <= 0 {
		return nil
	}
	item, err := historyItem(message, r.EditDate, fresh)
	if err != nil {
		return err
	}
	if !validMediaTarget(message, fresh.Attachment) || item.Kind == "photo" && item.Rendition == "" {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	binding, err := manifestBinding(ctx, tx, path, info)
	if err != nil {
		return err
	}
	if binding == "" {
		if r.Planned != nil {
			return ErrAttachmentConflict
		}
		return nil
	}
	at := r.Now().Unix()
	// Backfill has no pass ID. Match the exact revision in this profile,
	// without choosing a latest pass or changing any published membership.
	var matched bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM coverage_observations c
		JOIN channel_manifests m ON m.pass_id=c.id
		JOIN channel_items i ON i.pass_id=c.id
		JOIN observation_feed f ON f.channel_id=c.channel_id AND f.owner_id=c.owner_id
		  AND f.message_id=i.message_id AND f.source=c.source AND f.digest=i.digest AND f.token=i.feed_token
		JOIN message_observations o ON o.channel_id=f.channel_id AND o.message_id=f.message_id
		  AND o.source=f.source AND o.digest=f.digest
		WHERE c.channel_id=? AND c.account=? AND c.owner_id=? AND c.origin='live'
		  AND c.source='gotd' AND c.outcome='saved' AND c.finished_at>=c.started_at
		  AND c.finished_at>0 AND c.finished_at<=? AND m.binding=?
		  AND i.message_id=? AND i.revision=? AND i.sent_at>=c.start_utc
		  AND i.sent_at<c.end_utc AND i.sent_at<c.started_at
		  AND o.file_status IN ('missing','omitted')
	)`, channel, r.Account, owner, at, binding, message, item.Revision).Scan(&matched)
	if err != nil {
		return err
	}
	if !matched {
		if r.Planned != nil {
			return ErrAttachmentConflict
		}
		return nil
	}
	if err := item.bindObservation(ctx, tx, channel, owner, fresh); err != nil {
		return err
	}
	key, err := item.fileKey(binding, CoverageScope{Account: r.Account, OwnerID: owner}, channel)
	if err != nil {
		return err
	}
	if r.Planned != nil && key != r.Planned.ref {
		return ErrAttachmentConflict
	}
	d := fileDelivery{At: at, Digest: item.Digest, Token: item.Token}
	sum, err := d.checksum(key)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, backfillSchema); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO channel_backfills(file_key,observed_at,digest,feed_token,checksum)
		VALUES (?,?,?,?,?) ON CONFLICT DO NOTHING`, key, d.At, d.Digest, d.Token, sum)
	return err
}

func readDeliveries(ctx context.Context, tx *sql.Tx, key string, start, end int64) ([]fileDelivery, error) {
	rows, err := tx.QueryContext(ctx, `SELECT observed_at,digest,feed_token,checksum FROM channel_backfills
		WHERE file_key=? AND observed_at>=? AND observed_at<=?`, key, start, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []fileDelivery
	for rows.Next() {
		var d fileDelivery
		var sum string
		if err := rows.Scan(&d.At, &d.Digest, &d.Token, &sum); err != nil {
			return nil, err
		}
		want, err := d.checksum(key)
		if err != nil {
			return nil, err
		}
		if sum != want {
			return nil, errManifestChanged
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
