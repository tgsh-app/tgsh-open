package archivedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

var ErrAttachmentConflict = errors.New("fresh media conflicts with the archived attachment")

type AttachmentTarget struct {
	Status       string
	SHA256       string
	observations []Observation
}

func ReadAttachmentTarget(ctx context.Context, path string, channel, message int64) (AttachmentTarget, error) {
	var target AttachmentTarget
	err := transaction(ctx, path, "ro", false, func(tx *sql.Tx) error {
		if err := requireChannel(ctx, tx, channel); err != nil {
			return err
		}
		var err error
		target, err = readAttachmentTarget(ctx, tx, channel, message)
		return err
	})
	return target, err
}

func readAttachmentTarget(ctx context.Context, tx *sql.Tx, channel, message int64) (AttachmentTarget, error) {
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
		if err := verifyBlob(ctx, tx, a.SHA256); err != nil {
			return AttachmentTarget{}, err
		}
		return AttachmentTarget{Status: "already_stored", SHA256: a.SHA256}, nil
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
		current, err := readAttachmentTarget(ctx, tx, channel, message)
		if err != nil {
			return err
		}
		switch current.Status {
		case "already_stored":
			if current.SHA256 != a.SHA256 {
				return fmt.Errorf("%w: stored SHA-256 differs", ErrAttachmentConflict)
			}
			result = current
			return nil
		case missing, omitted:
			if err := current.Match(fresh); err != nil {
				return err
			}
		default:
			return ErrAttachmentConflict
		}
		if err := writeMessage(ctx, tx, channel, message, fresh, data); err != nil {
			return err
		}
		if err := verifyBlob(ctx, tx, a.SHA256); err != nil {
			return err
		}
		result = AttachmentTarget{Status: stored, SHA256: a.SHA256}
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
