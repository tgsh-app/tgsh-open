package archivedb

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type ImportResult struct {
	ChannelID      int64  `json:"channel_id"`
	Source         string `json:"source"`
	Messages       int    `json:"messages"`
	SkippedService int    `json:"skipped_service_messages"`
	StoredFiles    int    `json:"stored_files"`
	OmittedFiles   int    `json:"omitted_files"`
	MissingFiles   int    `json:"missing_files"`
}

type Message struct {
	ID           int64         `json:"id"`
	Date         int64         `json:"date"`
	Text         string        `json:"text"`
	Media        string        `json:"media,omitempty"`
	Attachment   *Attachment   `json:"attachment,omitempty"`
	Observations []Observation `json:"observations"`
}

type View struct {
	ChannelID      int64           `json:"channel_id"`
	ChannelSources []ChannelSource `json:"channel_sources"`
	Messages       []Message       `json:"messages"`
}

func Import(ctx context.Context, path, source, exportPath string) (ImportResult, error) {
	return ImportWithOptions(ctx, path, source, exportPath, ImportOptions{})
}

type ImportOptions struct {
	Account string
	Window
	ConfirmComplete bool
}

func ImportWithOptions(ctx context.Context, path, source, exportPath string, opts ImportOptions) (ImportResult, error) {
	o := CoverageObservation{Source: source, Origin: "import", Outcome: "saved",
		CoverageScope: CoverageScope{Account: opts.Account}, RangeOrigin: "unknown"}
	if opts.Window != (Window{}) {
		dates, err := opts.Window.parse()
		if err != nil {
			return ImportResult{}, err
		}
		bounds := dates.Bounds()
		o.Window, o.RangeOrigin, o.Interval = opts.Window, "declared", &bounds
	}
	if opts.ConfirmComplete && (o.Interval == nil || strings.TrimSpace(opts.Account) == "") {
		return ImportResult{}, errors.New("--confirm-complete requires --account, --from, --to and --timezone")
	}
	return importExport(ctx, path, exportPath, o, opts.ConfirmComplete)
}

func importExport(ctx context.Context, path, exportPath string, coverage CoverageObservation, confirm bool) (ImportResult, error) {
	if strings.TrimSpace(path) == "" || strings.TrimSpace(exportPath) == "" {
		return ImportResult{}, errors.New("archive import requires --db FILE and one export JSON file")
	}
	var parse func(json.RawMessage) (int64, Observation, error)
	switch coverage.Source {
	case gotd:
		parse = parseGotd
	case desktop:
		parse = parseDesktop
	default:
		return ImportResult{}, errors.New("--source must be gotd or desktop")
	}

	root, err := os.OpenRoot(filepath.Dir(exportPath))
	if err != nil {
		return ImportResult{}, fmt.Errorf("open export directory: %w", err)
	}
	defer root.Close()
	e, err := readExport(root, filepath.Base(exportPath), coverage.Source)
	if err != nil {
		return ImportResult{}, err
	}
	header := Window{From: e.channel.From, To: e.channel.To, Timezone: e.channel.Timezone}
	live := coverage.Origin == "live"
	if live && (coverage.ChannelID != e.id || coverage.Window != header) {
		return ImportResult{}, errors.New("staged export does not match the verified fetch scope")
	}
	if coverage.Interval == nil {
		setSavedWindow(&coverage, header, "export_header")
	}
	coverage.ChannelID = e.id
	var result ImportResult
	err = importTransaction(ctx, path, func(tx *sql.Tx) error {
		// This callback may run again if another import first publishes the
		// archive at the requested path.
		result = ImportResult{ChannelID: e.id, Source: coverage.Source}
		if err := writeChannel(ctx, tx, e.id, e.channel); err != nil {
			return err
		}
		seen := make(map[int64]struct{})
		for i, raw := range e.rows {
			if err := ctx.Err(); err != nil {
				return err
			}
			id, observation, err := parse(raw)
			if err != nil {
				return fmt.Errorf("messages row %d: %w", i+1, err)
			}
			if id == 0 {
				result.SkippedService++
				continue
			}
			if (live || coverage.RangeOrigin == "declared") &&
				(observation.Date < coverage.Interval.Start || observation.Date >= coverage.Interval.End) {
				return fmt.Errorf("messages row %d: timestamp falls outside the archive date range", i+1)
			}
			if _, duplicate := seen[id]; duplicate {
				return fmt.Errorf("messages row %d: duplicate message ID", i+1)
			}
			seen[id] = struct{}{}
			data, err := readAttachment(root, observation.Attachment)
			if err != nil {
				return fmt.Errorf("messages row %d: %w", i+1, err)
			}
			if a := observation.Attachment; live && a != nil && a.Status != stored {
				return fmt.Errorf("messages row %d: staged attachment is unavailable", i+1)
			}
			if err := writeMessage(ctx, tx, e.id, id, observation, data); err != nil {
				return fmt.Errorf("store messages row %d: %w", i+1, err)
			}
			result.Messages++
			if a := observation.Attachment; a != nil {
				switch a.Status {
				case stored:
					result.StoredFiles++
				case omitted:
					result.OmittedFiles++
				case missing:
					result.MissingFiles++
				}
			}
		}
		o := coverage
		if confirm {
			o.Outcome = "complete"
			if result.Messages == 0 {
				o.Outcome = "empty"
			}
		}
		if live {
			return finishFetch(ctx, tx, o.ID, o.Outcome)
		}
		if err := setSavedID(&o); err != nil {
			return err
		}
		return writeCoverage(ctx, tx, o)
	})
	if err != nil {
		return ImportResult{}, err
	}
	return result, nil
}

func writeChannel(ctx context.Context, tx *sql.Tx, id int64, c ChannelSource) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO channels(id) VALUES (?) ON CONFLICT DO NOTHING`, id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO channel_sources(channel_id, source, name, date_from, date_to, timezone)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		id, c.Source, c.Name, c.From, c.To, c.Timezone)
	return err
}

func digest(data []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func writeMessage(ctx context.Context, tx *sql.Tx, channel, id int64, o Observation, data []byte) error {
	normalized, err := json.Marshal(o)
	if err != nil {
		return err
	}
	var a Attachment
	if o.Attachment != nil {
		a = *o.Attachment
	}
	if a.Status == stored {
		if _, err := tx.ExecContext(ctx, `INSERT INTO blobs(sha256, data)
			VALUES (?, coalesce(?, X'')) ON CONFLICT DO NOTHING`, a.SHA256, data); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO message_observations(channel_id, message_id, source, digest, date, text, media,
			file_status, file_path, original_name, mime_type, size, width, height, sha256)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, '')) ON CONFLICT DO NOTHING`,
		channel, id, o.Source, digest(normalized), o.Date, o.Text, o.Media,
		a.Status, a.Path, a.OriginalName, a.MIMEType, a.Size, a.Width, a.Height, a.SHA256)
	return err
}

func Show(ctx context.Context, path string, channel int64) (View, error) {
	if strings.TrimSpace(path) == "" || channel <= 0 {
		return View{}, errors.New("archive show requires --db FILE and a positive --channel ID")
	}
	view := View{ChannelID: channel, ChannelSources: []ChannelSource{}, Messages: []Message{}}
	err := transaction(ctx, path, "ro", false, func(tx *sql.Tx) error {
		if err := readChannelSources(ctx, tx, &view); err != nil {
			return err
		}
		if len(view.ChannelSources) == 0 {
			return errors.New("channel is not in the archive")
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT message_id, `+observationColumns+`
			FROM message_observations WHERE channel_id = ? ORDER BY message_id, `+observationOrder, channel)
		if err != nil {
			return err
		}
		view.Messages, err = readMessages(rows)
		return err
	})
	if err != nil {
		return View{}, err
	}
	return view, nil
}

func readChannelSources(ctx context.Context, tx *sql.Tx, view *View) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT source, name, date_from, date_to, timezone FROM channel_sources WHERE channel_id = ?
		ORDER BY source DESC, name, date_from, date_to, timezone`, view.ChannelID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var c ChannelSource
		if err := rows.Scan(&c.Source, &c.Name, &c.From, &c.To, &c.Timezone); err != nil {
			return err
		}
		view.ChannelSources = append(view.ChannelSources, c)
	}
	return rows.Err()
}

// Within a message, descending source order puts gotd first. The digest is
// a stable tie breaker for distinct observations from the same source.
const observationOrder = "source DESC, digest"

const attachmentColumns = `media, file_status, file_path, original_name,
	mime_type, size, width, height, coalesce(sha256, '')`
const observationColumns = "source, date, text, " + attachmentColumns

func readMessages(rows *sql.Rows) ([]Message, error) {
	defer rows.Close()
	messages := []Message{}
	var message *Message
	for rows.Next() {
		var id int64
		var o Observation
		var a Attachment
		if err := rows.Scan(&id, &o.Source, &o.Date, &o.Text, &o.Media, &a.Status,
			&a.Path, &a.OriginalName, &a.MIMEType, &a.Size, &a.Width, &a.Height, &a.SHA256); err != nil {
			return nil, err
		}
		if a.Status != "" {
			a.Kind = o.Media
			o.Attachment = &a
		}
		if message == nil || message.ID != id {
			messages = append(messages, Message{ID: id, Date: o.Date, Text: o.Text, Media: o.Media})
			message = &messages[len(messages)-1]
		}
		message.Observations = append(message.Observations, o)
		if o.Attachment != nil && (message.Attachment == nil ||
			(message.Attachment.Status != stored && a.Status == stored)) {
			message.Attachment = o.Attachment
		}
	}
	return messages, rows.Err()
}

// Extract writes the preferred stored attachment to out without consulting
// the source directory or constructing an output name from export metadata.
func Extract(ctx context.Context, path string, channel, message int64, out io.Writer) error {
	if strings.TrimSpace(path) == "" || channel <= 0 || message <= 0 {
		return errors.New("archive extract requires --db FILE and positive --channel and --message IDs")
	}
	var data []byte
	err := transaction(ctx, path, "ro", false, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `
			SELECT data FROM blobs WHERE sha256 = (
				SELECT sha256 FROM message_observations
				WHERE channel_id = ? AND message_id = ? AND file_status = 'stored'
				ORDER BY `+observationOrder+` LIMIT 1
			)`, channel, message).Scan(&data)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("no stored attachment for channel and message")
	}
	if err != nil {
		return err
	}
	_, err = bytes.NewReader(data).WriteTo(out)
	return err
}
