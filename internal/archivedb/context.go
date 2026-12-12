package archivedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const DefaultContextCount = 3
const maxContextCount = 50

type ContextResult struct {
	ChannelID int64     `json:"channel_id,omitempty"`
	DialogID  DialogID  `json:"dialog_id,omitempty"`
	PostURL   string    `json:"post_url,omitempty"`
	Target    Message   `json:"target"`
	Before    []Message `json:"before"`
	After     []Message `json:"after"`
}

func Context(ctx context.Context, dbPath string, channel, message int64, before, after int) (ContextResult, error) {
	return messageContext(ctx, dbPath, archiveTarget{channel: channel}, message, before, after, nil)
}

func ContextDialog(ctx context.Context, dbPath string, dialog DialogID, message int64, before, after int) (ContextResult, error) {
	return messageContext(ctx, dbPath, archiveTarget{dialog: dialog}, message, before, after, nil)
}

// ContextObservation selects the exact archived observation as the target.
func ContextObservation(ctx context.Context, dbPath, value string, before, after int) (ContextResult, error) {
	key, err := parseObservationKey(value)
	if err != nil {
		return ContextResult{}, err
	}
	return messageContext(ctx, dbPath, archiveTarget{channel: key.channel}, key.message, before, after, &key)
}

func messageContext(ctx context.Context, dbPath string, target archiveTarget, message int64, before, after int, key *observationKey) (ContextResult, error) {
	if strings.TrimSpace(dbPath) == "" || !target.valid() || message <= 0 {
		if key != nil {
			return ContextResult{}, errors.New("archive context --observation requires --db FILE")
		}
		return ContextResult{}, errors.New("archive context requires --db FILE, --channel or --dialog, and a positive --message ID")
	}
	if before < 0 || before > maxContextCount || after < 0 || after > maxContextCount {
		return ContextResult{}, fmt.Errorf("--before and --after must be between 0 and %d", maxContextCount)
	}
	result := ContextResult{ChannelID: target.channel, DialogID: target.dialog}
	err := transaction(ctx, dbPath, "ro", false, func(tx *sql.Tx) error {
		if err := requireTarget(ctx, tx, target); err != nil {
			return err
		}
		channel := target.key()
		args := []any{channel, message, before, channel, message, after, channel, message}
		filter := ""
		if key != nil {
			filter = " AND (message_id <> ? OR (source = ? AND digest = ?))"
			args = append(args, message, key.source, key.digest)
		}
		columns, err := observationColumns(ctx, tx, "text")
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `
			WITH earlier AS (
				SELECT DISTINCT message_id FROM message_observations
				WHERE channel_id = ? AND message_id < ? ORDER BY message_id DESC LIMIT ?
			), later AS (
				SELECT DISTINCT message_id FROM message_observations
				WHERE channel_id = ? AND message_id > ? ORDER BY message_id LIMIT ?
			)
			SELECT message_id, `+columns+`
			FROM message_observations
			WHERE channel_id = ? AND message_id IN (
				SELECT message_id FROM earlier UNION ALL SELECT ? UNION ALL SELECT message_id FROM later
			)`+filter+`
			ORDER BY message_id, `+observationOrder, args...)
		if err != nil {
			return err
		}
		messages, err := readMessages(rows)
		if err != nil {
			return err
		}
		for i, candidate := range messages {
			if candidate.ID == message {
				result.Target = candidate
				result.Before, result.After = messages[:i], messages[i+1:]
				break
			}
		}
		if result.Target.ID == 0 {
			if key != nil {
				return errors.New("observation is not in the archive")
			}
			if target.dialog != "" {
				return errors.New("message is not in the archive for this private dialog")
			}
			return errors.New("message is not in the archive for this channel")
		}
		for _, candidate := range messages {
			if err := requireStoredAttachment(ctx, tx, candidate.Attachment); err != nil {
				return err
			}
		}
		if target.dialog != "" {
			return nil
		}
		username, err := channelUsername(ctx, tx, target.channel)
		if err != nil {
			return err
		}
		result.PostURL = postURL(username, message)
		return nil
	})
	if err != nil {
		return ContextResult{}, err
	}
	return result, nil
}

func requireTarget(ctx context.Context, tx *sql.Tx, target archiveTarget) error {
	if target.dialog == "" {
		return requireChannel(ctx, tx, target.channel)
	}
	var exists int
	err := tx.QueryRowContext(ctx, "SELECT 1 FROM channel_sources WHERE channel_id = ? LIMIT 1", target.key()).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("private dialog has no saved history in the archive")
	}
	return err
}

func requireChannel(ctx context.Context, tx *sql.Tx, id int64) error {
	var exists int
	err := tx.QueryRowContext(ctx, "SELECT 1 FROM channels WHERE id = ?", id).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("channel is not in the archive")
	}
	return err
}

func requireStoredAttachment(ctx context.Context, tx *sql.Tx, a *Attachment) error {
	if a == nil || a.Status != stored {
		return nil
	}
	var exists int
	err := tx.QueryRowContext(ctx, "SELECT 1 FROM blobs WHERE sha256 = ?", a.SHA256).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("archive is corrupt: stored attachment bytes are missing")
	}
	return err
}

// Gotd exports put the observed public username in channel_sources.name.
// Only use a single, syntactically valid username and ignore Desktop titles.
var publicUsername = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{2,30}[A-Za-z0-9]$`)

func channelUsername(ctx context.Context, tx *sql.Tx, channel int64) (string, error) {
	if channel < 0 {
		return "", nil
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT DISTINCT name FROM channel_sources WHERE channel_id = ? AND source = 'gotd' ORDER BY name`, channel)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var username string
	typedName := fmt.Sprintf("channel:%d", channel)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return "", err
		}
		if name == typedName {
			continue
		}
		name = strings.TrimPrefix(name, "@")
		if !publicUsername.MatchString(name) || (username != "" && !strings.EqualFold(username, name)) {
			return "", nil
		}
		if username == "" {
			username = name
		}
	}
	if err := rows.Err(); err != nil || username == "" {
		return "", err
	}
	var conflict bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM channel_sources WHERE source = 'gotd' AND channel_id <> ?
		AND name COLLATE NOCASE IN (?, ?)
	)`, channel, username, "@"+username).Scan(&conflict)
	if err != nil || conflict {
		return "", err
	}
	return username, nil
}

func postURL(username string, message int64) string {
	if username == "" {
		return ""
	}
	return fmt.Sprintf("https://t.me/%s/%d", username, message)
}
