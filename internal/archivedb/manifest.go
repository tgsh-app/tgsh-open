package archivedb

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"
)

// One primary slot per post. Until publication only attachment expectations
// exist, without a feed binding or a manifest. Never bootstrap these tables
// from the owner feed, which also contains backfills and shared observations.
const manifestSchema = `
CREATE TABLE channel_items (
    pass_id TEXT NOT NULL REFERENCES coverage_observations(id),
    message_id INTEGER NOT NULL CHECK (message_id > 0),
    sent_at INTEGER NOT NULL,
    edit_date INTEGER NOT NULL,
    kind TEXT NOT NULL,
    media_id TEXT NOT NULL,
    rendition TEXT NOT NULL,
    expected_size INTEGER,
    revision TEXT NOT NULL,
    digest TEXT,
    feed_token TEXT,
    CHECK ((digest IS NULL) = (feed_token IS NULL)),
    PRIMARY KEY (pass_id, message_id)
) STRICT;
CREATE TABLE channel_manifests (
    pass_id TEXT PRIMARY KEY REFERENCES coverage_observations(id),
    source_name TEXT NOT NULL,
    binding TEXT NOT NULL,
    checksum TEXT NOT NULL
) STRICT;
`

type channelItem struct {
	Message, Date, EditDate  int64
	Kind, MediaID, Rendition string
	Size                     *int64
	Revision, Digest, Token  string
}

// ChannelHistory belongs to the validated main-feed reader. Ordinary JSON
// imports and FetchAttempt.Publish have no way to supply these facts in JSON.
type ChannelHistory struct {
	attempt      *FetchAttempt
	now          func() time.Time
	file         os.FileInfo
	items        []channelItem
	downloads    map[int64]string
	exportDigest string
}

func (a *FetchAttempt) ChannelHistory(channel, start, end int64, now func() time.Time) (*ChannelHistory, error) {
	o := a.observation
	if now == nil || channel <= 0 || o.ChannelID != channel || o.DialogID != "" ||
		start != o.Interval.Start || end != o.Interval.End {
		return nil, errors.New("channel history does not match the fetch scope")
	}
	info, err := os.Stat(a.path)
	if err != nil {
		return nil, err
	}
	return &ChannelHistory{attempt: a, now: now, file: info, downloads: make(map[int64]string)}, nil
}

func historyItem(message, edit int64, o Observation) (channelItem, error) {
	item := channelItem{Message: message, Date: o.Date, EditDate: edit, Kind: o.Media}
	o.Source = gotd
	if o.Attachment != nil {
		a := *o.Attachment
		// Retrieval state is not a Telegram revision.
		a.Status, a.Path, a.SHA256 = "", "", ""
		item.MediaID, item.Rendition, item.Size = a.MediaID, a.Rendition, a.Size
		if a.UnsupportedType != "" {
			item.Kind = a.UnsupportedType
		}
		o.Attachment = &a
	}
	data, err := json.Marshal([]any{edit, o})
	if err != nil {
		return channelItem{}, err
	}
	item.Revision = digest(data)
	return item, nil
}

// Observe is called before attempting the download. Commit just the metadata,
// without holding a SQLite write lock across Telegram calls.
func (h *ChannelHistory) Observe(ctx context.Context, message, edit int64, o Observation) error {
	item, err := historyItem(message, edit, o)
	if err != nil {
		return err
	}
	pass := h.attempt.observation
	if message <= 0 || o.Date < pass.Interval.Start || o.Date >= pass.Interval.End || o.Date > pass.StartedAt ||
		len(h.items) > 0 && h.items[len(h.items)-1].Message <= message {
		return errors.New("invalid channel observation order or bounds")
	}
	if o.Attachment != nil {
		err = transaction(ctx, h.attempt.path, "rw", false, func(tx *sql.Tx) error {
			return item.insert(ctx, tx, pass.ID)
		})
		if err != nil {
			return err
		}
	}
	h.items = append(h.items, item)
	return nil
}

func (i channelItem) insert(ctx context.Context, tx *sql.Tx, pass string) error {
	res, err := tx.ExecContext(ctx, `
		INSERT INTO channel_items(pass_id,message_id,sent_at,edit_date,kind,media_id,rendition,expected_size,revision)
		SELECT id,?,?,?,?,?,?,?,? FROM coverage_observations WHERE id=? AND outcome='running'`,
		i.Message, i.Date, i.EditDate, i.Kind, i.MediaID, i.Rendition, i.Size, i.Revision, pass)
	if err != nil {
		return err
	}
	return requireOne(res)
}

func (h *ChannelHistory) Downloaded(message int64, hash string) {
	h.downloads[message] = hash
}

// Publish checks the bytes produced by the reader, including the empty
// messages array. A valid-looking replacement export is insufficient.
func (h *ChannelHistory) Publish(ctx context.Context, path, exportDigest string) (ImportResult, error) {
	h.exportDigest = exportDigest
	return importExport(ctx, h.attempt.path, path, h.attempt.observation, true, h)
}

func (h *ChannelHistory) bind(ctx context.Context, tx *sql.Tx, index int, id int64, o Observation) error {
	pass := h.attempt.observation
	item := &h.items[index]
	got, err := historyItem(id, item.EditDate, o)
	if err != nil {
		return err
	}
	if item.Message != id || item.Revision != got.Revision || o.Attachment != nil && o.Attachment.SHA256 != h.downloads[id] {
		return errors.New("staged observation differs from channel history")
	}
	if o.Attachment == nil {
		if err := item.insert(ctx, tx, pass.ID); err != nil {
			return err
		}
	}
	if err := item.bindObservation(ctx, tx, pass.ChannelID, pass.OwnerID, o); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE channel_items SET digest=?,feed_token=?
		WHERE pass_id=? AND message_id=? AND sent_at=? AND edit_date=? AND kind=? AND media_id=?
		AND rendition=? AND expected_size IS ? AND revision=? AND digest IS NULL`,
		item.Digest, item.Token, pass.ID, id, item.Date, item.EditDate, item.Kind, item.MediaID, item.Rendition, item.Size, item.Revision)
	if err != nil {
		return err
	}
	return requireOne(res)
}

func (item *channelItem) bindObservation(ctx context.Context, tx *sql.Tx, channel, owner int64, o Observation) error {
	raw, err := json.Marshal(o)
	if err != nil {
		return err
	}
	item.Digest = digest(raw)
	return tx.QueryRowContext(ctx, `SELECT token FROM observation_feed
		WHERE channel_id=? AND owner_id=? AND message_id=? AND source='gotd' AND digest=?`,
		channel, owner, item.Message, item.Digest).Scan(&item.Token)
}

// A delivery may have its own path, status, hash and feed token. Only
// the scoped message revision identifies the expected primary file.
func (item channelItem) fileKey(binding string, scope CoverageScope, channel int64) (string, error) {
	raw, err := json.Marshal([]any{binding, scope, channel, item.Message, item.Revision})
	if err != nil {
		return "", err
	}
	return digest(raw), nil
}

// The feed identity survives a database copy. Bind the new evidence to the
// local file too, without storing a filesystem path or changing cursors.
func manifestBinding(ctx context.Context, tx *sql.Tx, path string, info os.FileInfo) (string, error) {
	fileID := archiveFileID(path, info)
	if fileID == "" {
		return "", nil
	}
	var identity string
	if err := tx.QueryRowContext(ctx, "SELECT identity FROM observation_feed_identity WHERE singleton=1").Scan(&identity); err != nil {
		return "", err
	}
	return digest([]byte(identity + "/" + fileID)), nil
}

// Hash the entire ordered membership, including text-only posts. This catches
// a missing link even if the remaining observations and blobs all verify.
// This checksum detects inconsistencies, not a forged database.
func manifestChecksum(pass CoverageObservation, name, binding string, items []channelItem) (string, error) {
	hash := sha256.New()
	encoder := json.NewEncoder(hash)
	if err := encoder.Encode([]any{pass, name, binding}); err != nil {
		return "", err
	}
	for _, item := range items {
		if err := encoder.Encode(item); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func (h *ChannelHistory) publish(ctx context.Context, tx *sql.Tx, pass CoverageObservation, name string) error {
	info, err := os.Stat(h.attempt.path)
	if err != nil {
		return err
	}
	if !os.SameFile(info, h.file) {
		return errors.New("channel archive changed during fetch")
	}
	binding, err := manifestBinding(ctx, tx, h.attempt.path, info)
	if err != nil {
		return err
	}
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM channel_items WHERE pass_id=?", pass.ID).Scan(&count); err != nil {
		return err
	}
	if count != len(h.items) {
		return errors.New("channel history membership changed")
	}
	pass.FinishedAt = h.now().Unix()
	if pass.FinishedAt < pass.StartedAt || pass.FinishedAt == 0 {
		return errors.New("channel history finished before it started")
	}
	checksum, err := manifestChecksum(pass, name, binding, h.items)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO channel_manifests(pass_id,source_name,binding,checksum)
		VALUES (?,?,?,?)`, pass.ID, name, binding, checksum); err != nil {
		return err
	}
	return finishFetch(ctx, tx, pass, pass.Outcome, pass.FinishedAt)
}
