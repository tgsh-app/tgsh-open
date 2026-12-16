package archivedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

var ErrAttachmentConflict = errors.New("fresh media conflicts with the archived attachment")

// BackfillNeedsOwnerRead means a file is stored for the message and the
// verified owner still needs to read it from the source.
const BackfillNeedsOwnerRead = "needs_owner_read"

type AttachmentTarget struct {
	Status       string
	SHA256       string
	observations []Observation
}

func ReadAttachmentTarget(ctx context.Context, path string, channel, message int64) (AttachmentTarget, error) {
	return readBackfillTarget(ctx, path, channel, message, 0)
}

// ReadAttachmentTargetForOwner checks whether a verified owner has already
// observed a stored attachment for the message.
func ReadAttachmentTargetForOwner(ctx context.Context, path string, channel, message, owner int64) (AttachmentTarget, error) {
	if channel <= 0 || owner <= 0 {
		return AttachmentTarget{}, errors.New("owner-scoped backfill requires a positive channel and verified owner")
	}
	return readBackfillTarget(ctx, path, channel, message, owner)
}

func readBackfillTarget(ctx context.Context, path string, channel, message, owner int64) (AttachmentTarget, error) {
	var target AttachmentTarget
	err := transaction(ctx, path, "ro", false, func(tx *sql.Tx) error {
		if err := requireChannel(ctx, tx, channel); err != nil {
			return err
		}
		var err error
		target, err = readAttachmentTarget(ctx, tx, channel, message, owner)
		return err
	})
	return target, err
}

func readAttachmentTarget(ctx context.Context, tx *sql.Tx, channel, message, owner int64) (AttachmentTarget, error) {
	columns, err := observationColumns(ctx, tx, "''")
	if err != nil {
		return AttachmentTarget{}, err
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT message_id, `+columns+`
		FROM message_observations WHERE channel_id = ? AND message_id = ?
		ORDER BY `+observationOrder, channel, message)
	if err != nil {
		return AttachmentTarget{}, err
	}
	messages, err := readMessages(rows)
	if err != nil {
		return AttachmentTarget{}, err
	}
	if len(messages) == 0 {
		return AttachmentTarget{Status: "not_archived"}, nil
	}
	m := messages[0]
	if m.Attachment == nil {
		return AttachmentTarget{Status: "no_attachment"}, nil
	}
	if a := m.Attachment; a.Status == stored {
		hash := a.SHA256
		if owner > 0 {
			hash, err = backfillOwnerHash(ctx, tx, channel, message, owner)
			if err != nil {
				return AttachmentTarget{}, err
			}
			if hash == "" {
				return AttachmentTarget{Status: BackfillNeedsOwnerRead}, nil
			}
		}
		if err := verifyBlob(ctx, tx, hash); err != nil {
			return AttachmentTarget{}, err
		}
		return AttachmentTarget{Status: "already_stored", SHA256: hash}, nil
	}
	status := unsupported
	for _, o := range m.Observations {
		if a := o.Attachment; a != nil {
			if a.Status == missing {
				status = missing
				break
			}
			if a.Status == omitted {
				status = omitted
			}
		}
	}
	return AttachmentTarget{Status: status, observations: m.Observations}, nil
}

func backfillOwnerHash(ctx context.Context, tx *sql.Tx, channel, message, owner int64) (string, error) {
	version, err := readSchemaVersion(ctx, tx)
	if err != nil || version < incrementalVersion {
		return "", err
	}
	var hash string
	err = tx.QueryRowContext(ctx, `
		SELECT sha256 FROM observation_feed
		JOIN message_observations USING (channel_id, message_id, source, digest)
		WHERE channel_id = ? AND message_id = ? AND owner_id = ? AND file_status = 'stored'
		ORDER BY `+observationOrder+` LIMIT 1`, channel, message, owner).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return hash, err
}

// Match checks the available evidence. Legacy imports can have no Telegram
// media ID. Their metadata remains a distinct observation after a backfill.
func (t AttachmentTarget) Match(fresh Observation) error {
	got := fresh.Attachment
	for _, o := range t.observations {
		want := o.Attachment
		if want == nil || (want.Status != missing && want.Status != omitted) {
			continue
		}
		if got == nil || o.Date != fresh.Date || want.Kind != got.Kind ||
			(o.GroupedID != "" && o.GroupedID != fresh.GroupedID) ||
			(want.MediaID != "" && want.MediaID != got.MediaID) ||
			(want.Rendition != "" && want.Rendition != got.Rendition) ||
			(want.Size != nil && (got.Size == nil || *want.Size != *got.Size)) ||
			(want.MediaID == "" && want.Kind == "document" && want.OriginalName != "" && want.OriginalName != got.OriginalName) {
			return ErrAttachmentConflict
		}
	}
	return nil
}

// StoreBackfilledAttachment rechecks the target in the write transaction.
// The old observations and coverage remain intact.
func StoreBackfilledAttachment(ctx context.Context, path string, channel, message int64, fresh Observation, data []byte) (AttachmentTarget, error) {
	return storeBackfilledAttachment(ctx, path, channel, message, 0, fresh, data, BackfillRead{})
}

// StoreBackfilledAttachmentForOwner records a fresh message and bytes read by
// the verified owner. A matching archived blob still needs that fresh evidence.
func StoreBackfilledAttachmentForOwner(ctx context.Context, path string, channel, message, owner int64, fresh Observation, data []byte) (AttachmentTarget, error) {
	return StoreBackfilledRead(ctx, path, channel, message, owner, fresh, data, BackfillRead{})
}

// StoreBackfilledRead additionally binds a fresh channel read to the
// account that performed it. An owner alone does not identify a profile.
func StoreBackfilledRead(ctx context.Context, path string, channel, message, owner int64, fresh Observation, data []byte, read BackfillRead) (AttachmentTarget, error) {
	if channel <= 0 || owner <= 0 {
		return AttachmentTarget{}, errors.New("owner-scoped backfill requires a positive channel and verified owner")
	}
	return storeBackfilledAttachment(ctx, path, channel, message, owner, fresh, data, read)
}

func storeBackfilledAttachment(ctx context.Context, path string, channel, message, owner int64, fresh Observation, data []byte, read BackfillRead) (AttachmentTarget, error) {
	if fresh.Attachment == nil {
		return AttachmentTarget{}, errors.New("backfill requires an attachment")
	}
	a := *fresh.Attachment
	if (a.Kind != "photo" && a.Kind != "document") || a.MediaID == "" ||
		a.Size == nil || *a.Size != int64(len(data)) || len(data) > MaxAttachmentBytes {
		return AttachmentTarget{}, errors.New("invalid backfilled attachment identity or size")
	}
	a.Status, a.SHA256 = stored, digest(data)
	fresh.Source, fresh.Attachment = gotd, &a
	var result AttachmentTarget
	err := transaction(ctx, path, "rw", false, func(tx *sql.Tx) error {
		current, err := readAttachmentTarget(ctx, tx, channel, message, 0)
		if err != nil {
			return err
		}
		if read.Planned != nil && (read.Planned.Message != message || current.Status != missing && current.Status != omitted) {
			return ErrAttachmentConflict
		}
		status := stored
		switch current.Status {
		case "already_stored":
			if current.SHA256 != a.SHA256 {
				return fmt.Errorf("%w: stored SHA-256 differs", ErrAttachmentConflict)
			}
			if owner == 0 {
				result = current
				return nil
			}
			status = current.Status
		case missing, omitted:
			if err := current.Match(fresh); err != nil {
				return err
			}
		default:
			return ErrAttachmentConflict
		}
		if err := writeMessage(ctx, tx, archiveTarget{channel: channel}, owner, message, fresh, data); err != nil {
			return err
		}
		if err := verifyBlob(ctx, tx, a.SHA256); err != nil {
			return err
		}
		if err := read.record(ctx, tx, path, channel, message, owner, fresh); err != nil {
			return err
		}
		result = AttachmentTarget{Status: status, SHA256: a.SHA256}
		return nil
	})
	return result, err
}

func verifyBlob(ctx context.Context, tx *sql.Tx, hash string) error {
	var data []byte
	err := tx.QueryRowContext(ctx, "SELECT data FROM blobs WHERE sha256 = ?", hash).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("archive is corrupt: stored attachment bytes are missing")
	}
	if err != nil {
		return err
	}
	if digest(data) != hash {
		return errors.New("archive is corrupt: attachment SHA-256 mismatch")
	}
	return nil
}
