package archivedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const incrementalSchema = `
CREATE TABLE observation_feed_identity (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    identity TEXT NOT NULL DEFAULT (lower(hex(randomblob(16))))
) STRICT;
INSERT INTO observation_feed_identity(singleton) VALUES (1);

CREATE TABLE observation_feed (
    sequence INTEGER PRIMARY KEY,
    token TEXT NOT NULL DEFAULT (lower(hex(randomblob(16)))),
    channel_id ANY NOT NULL,
    owner_id INTEGER NOT NULL CHECK (owner_id >= 0),
    message_id INTEGER NOT NULL,
    source TEXT NOT NULL,
    digest TEXT NOT NULL,
    CHECK ((typeof(channel_id) = 'integer' AND (channel_id > 0 OR owner_id > 0)) OR
           (typeof(channel_id) = 'text' AND owner_id > 0 AND
            channel_id GLOB ('user:' || owner_id || ':*'))),
    UNIQUE (channel_id, owner_id, message_id, source, digest),
    FOREIGN KEY (channel_id, message_id, source, digest)
        REFERENCES message_observations(channel_id, message_id, source, digest)
) STRICT;
CREATE INDEX observation_feed_scope ON observation_feed(channel_id, owner_id, sequence);
`

// Old channel rows have no per-observation owner. Old basic group IDs
// cannot be attributed safely at all. Private keys already include the owner.
const incrementalBootstrap = `
INSERT INTO observation_feed(channel_id, owner_id, message_id, source, digest)
SELECT channel_id, CASE WHEN typeof(channel_id) = 'text' THEN CAST(substr(channel_id, 6) AS INTEGER) ELSE 0 END,
       message_id, source, digest
FROM message_observations
WHERE typeof(channel_id) = 'text' OR (typeof(channel_id) = 'integer' AND channel_id > 0)
ORDER BY channel_id, message_id, source DESC, digest;
`

const (
	DefaultIncrementalLimit = 100
	maxIncrementalLimit     = 1000
)

type IncrementalOptions struct {
	ChannelID int64
	DialogID  DialogID
	OwnerID   int64 // Zero selects only unattributed channel observations.
	Cursor    string
	Limit     int
	Bootstrap bool
}

type IncrementalExport struct {
	Format       string                   `json:"format"`
	Version      int                      `json:"version"`
	DatabaseID   string                   `json:"database_id"`
	Scope        IncrementalScope         `json:"scope"`
	Observations []IncrementalObservation `json:"observations"`
	NextCursor   string                   `json:"next_cursor"`
	HasMore      bool                     `json:"has_more"`
}

type IncrementalScope struct {
	ChannelID string   `json:"channel_id,omitempty"`
	DialogID  DialogID `json:"dialog_id,omitempty"`
	OwnerID   *string  `json:"owner_id"`
}

type IncrementalObservation struct {
	Key       string `json:"key"`
	MessageID string `json:"message_id"`
	Digest    string `json:"digest"`
	Observation
}

// ExportIncremental reads one page from a consistent archive snapshot.
// Bootstrap permits an atomic offline upgrade of an older archive.
func ExportIncremental(ctx context.Context, path string, opts IncrementalOptions) (IncrementalExport, error) {
	target := archiveTarget{channel: opts.ChannelID, dialog: opts.DialogID}
	if strings.TrimSpace(path) == "" || !target.valid() {
		return IncrementalExport{}, errors.New("archive export-incremental requires --db FILE and --channel or --dialog")
	}
	if opts.Limit < 1 || opts.Limit > maxIncrementalLimit {
		return IncrementalExport{}, fmt.Errorf("--limit must be between 1 and %d", maxIncrementalLimit)
	}
	owner := opts.OwnerID
	if target.channel < 0 && owner <= 0 {
		return IncrementalExport{}, errors.New("basic groups require a positive --owner")
	}
	if target.dialog != "" && owner != 0 {
		return IncrementalExport{}, errors.New("--dialog already specifies the owner")
	}
	if owner < 0 {
		return IncrementalExport{}, errors.New("--owner must be a positive decimal ID")
	}
	if opts.Bootstrap && opts.Cursor != "" {
		return IncrementalExport{}, errors.New("--bootstrap requires a new read without --cursor")
	}
	scope := IncrementalScope{DialogID: target.dialog}
	var peer string
	if target.dialog != "" {
		owner, _, _ = target.dialog.users()
		peer = string(target.dialog)
	} else {
		scope.ChannelID = strconv.FormatInt(target.channel, 10)
		peer = "channel:" + scope.ChannelID
	}
	ownerText := strconv.FormatInt(owner, 10)
	if owner > 0 {
		scope.OwnerID = &ownerText
	}
	result := IncrementalExport{
		Format: "tgsh-open.archive-incremental", Version: 1, Scope: scope,
		Observations: []IncrementalObservation{},
	}
	mode := "ro"
	if opts.Bootstrap {
		mode = "rw"
	}
	err := transaction(ctx, path, mode, false, func(tx *sql.Tx) error {
		version, err := readSchemaVersion(ctx, tx)
		if err != nil {
			return err
		}
		if version < incrementalVersion {
			return errors.New("archive has no incremental history; initialize it with --bootstrap")
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM channels WHERE id = ?)`, target.key()).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return errors.New("requested peer is not in the archive")
		}
		if err := tx.QueryRowContext(ctx, `SELECT identity FROM observation_feed_identity WHERE singleton = 1`).Scan(&result.DatabaseID); err != nil {
			return err
		}
		prefix := "v1." + result.DatabaseID + "." + peer + "." + ownerText + "."
		after, err := readIncrementalCursor(ctx, tx, prefix, opts.Cursor, target, owner)
		if err != nil {
			return err
		}
		result.NextCursor = opts.Cursor
		if result.NextCursor == "" {
			result.NextCursor = prefix + "0.-"
		}
		return readIncrementalPage(ctx, tx, &result, prefix, target, owner, after, opts.Limit)
	})
	if err != nil {
		return IncrementalExport{}, err
	}
	return result, nil
}

func readIncrementalCursor(ctx context.Context, tx *sql.Tx, prefix, cursor string, target archiveTarget, owner int64) (int64, error) {
	if cursor == "" || cursor == prefix+"0.-" {
		return 0, nil
	}
	position, match := strings.CutPrefix(cursor, prefix)
	if !match {
		return 0, errors.New("incremental cursor does not match the archive or scope")
	}
	number, token, match := strings.Cut(position, ".")
	after, err := strconv.ParseInt(number, 10, 64)
	if !match || err != nil || after <= 0 || strconv.FormatInt(after, 10) != number || len(token) != 32 {
		return 0, errors.New("invalid incremental cursor position")
	}
	var saved string
	// A restored database can allocate the same sequence to a different
	// observation. The random token identifies the original position.
	err = tx.QueryRowContext(ctx, `
		SELECT token FROM observation_feed WHERE sequence = ? AND channel_id = ? AND owner_id = ?`,
		after, target.key(), owner).Scan(&saved)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && saved != token) {
		return 0, errors.New("incremental cursor position is not in this archive scope")
	}
	return after, err
}

func readIncrementalPage(ctx context.Context, tx *sql.Tx, result *IncrementalExport, prefix string, target archiveTarget, owner, after int64, limit int) error {
	columns, err := observationColumns(ctx, tx, "text")
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `
		WITH page AS (
			SELECT sequence, token, channel_id, message_id, source, digest FROM observation_feed
			WHERE channel_id = ? AND owner_id = ? AND sequence > ?
			ORDER BY sequence LIMIT ?
		)
		SELECT sequence, token, message_id, digest, file_status = 'stored' AND NOT EXISTS (
			SELECT 1 FROM blobs WHERE blobs.sha256 = message_observations.sha256
		), `+columns+`
		FROM page LEFT JOIN message_observations USING (channel_id, message_id, source, digest)
		ORDER BY sequence`, target.key(), owner, after, limit+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if len(result.Observations) == limit {
			result.HasMore = true
			break
		}
		var sequence, message int64
		var token, hash string
		var missingBlob bool
		o, err := scanObservation(rows, &sequence, &token, &message, &hash, &missingBlob)
		if err != nil {
			return err
		}
		key := observationKey{target: target, message: message, source: o.Source, digest: hash}
		if missingBlob {
			return fmt.Errorf("archive is corrupt: stored attachment bytes are missing for %s", key)
		}
		result.Observations = append(result.Observations, IncrementalObservation{
			Key: key.String(), MessageID: strconv.FormatInt(message, 10), Digest: hash, Observation: o,
		})
		result.NextCursor = prefix + strconv.FormatInt(sequence, 10) + "." + token
	}
	return rows.Err()
}
