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
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type ImportResult struct {
	ChannelID        int64    `json:"channel_id,omitempty"`
	DialogID         DialogID `json:"dialog_id,omitempty"`
	Source           string   `json:"source"`
	Messages         int      `json:"messages"`
	SkippedService   int      `json:"skipped_service_messages"`
	StoredFiles      int      `json:"stored_files"`
	OmittedFiles     int      `json:"omitted_files"`
	MissingFiles     int      `json:"missing_files"`
	UnsupportedFiles int      `json:"unsupported_files,omitempty"`
}

func (r ImportResult) HasUnavailableFiles() bool {
	return r.MissingFiles != 0 || r.OmittedFiles != 0 || r.UnsupportedFiles != 0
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
	ChannelID      int64           `json:"channel_id,omitempty"`
	DialogID       DialogID        `json:"dialog_id,omitempty"`
	ChannelSources []ChannelSource `json:"channel_sources,omitempty"`
	DialogSources  []ChannelSource `json:"dialog_sources,omitempty"`
	Messages       []Message       `json:"messages"`
	Albums         []Album         `json:"albums,omitempty"`
}

type Album struct {
	GroupedID    string  `json:"grouped_id"`
	MessageIDs   []int64 `json:"message_ids"`
	Completeness string  `json:"completeness"`
}

// ValidArchiveID reports whether id can identify a channel or basic chat.
func ValidArchiveID(id int64) bool {
	return id != 0 && id != math.MinInt64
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
	return importExport(ctx, path, exportPath, o, opts.ConfirmComplete, nil)
}

func importExport(ctx context.Context, path, exportPath string, coverage CoverageObservation, confirm bool, history *ChannelHistory) (ImportResult, error) {
	if strings.TrimSpace(path) == "" || strings.TrimSpace(exportPath) == "" {
		return ImportResult{}, errors.New("archive import requires --db FILE and one export JSON file")
	}
	var parse func(json.RawMessage) (int64, Observation, error)
	switch coverage.Source {
	case gotd:
		parse = func(raw json.RawMessage) (int64, Observation, error) {
			return parseGotd(raw, coverage.DialogID)
		}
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
	live := coverage.Origin == "live"
	e, err := readExport(root, filepath.Base(exportPath), coverage.Source, live)
	if err != nil {
		return ImportResult{}, err
	}
	if history != nil && (history.exportDigest != e.digest || len(history.items) != len(e.rows)) {
		return ImportResult{}, errors.New("staged export differs from completed history")
	}
	header := Window{From: e.channel.From, To: e.channel.To, Timezone: e.channel.Timezone}
	if live && (coverage.ChannelID != e.id || coverage.DialogID != e.dialog || coverage.Window != header) {
		return ImportResult{}, errors.New("staged export does not match the verified fetch scope")
	}
	if coverage.Interval == nil {
		setSavedWindow(&coverage, header, "export_header")
	}
	coverage.ChannelID = e.id
	target := archiveTarget{channel: e.id, dialog: e.dialog}
	var owner int64
	if live {
		owner = coverage.OwnerID
	}
	var result ImportResult
	err = importTransaction(ctx, path, func(tx *sql.Tx) error {
		// This callback may run again if another import first publishes the
		// archive at the requested path.
		result = ImportResult{ChannelID: e.id, DialogID: e.dialog, Source: coverage.Source}
		if err := writeChannel(ctx, tx, target.key(), e.channel); err != nil {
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
			a := observation.Attachment
			// A live staging row may explicitly report unavailable media.
			// A file that disappears from staging still invalidates the run.
			unavailable := a != nil && (a.Status == missing || a.Status == unsupported || history != nil && a.Path == "")
			data, err := readAttachment(root, a)
			if err != nil {
				return fmt.Errorf("messages row %d: %w", i+1, err)
			}
			if live && a != nil && a.Status != stored && !unavailable {
				return fmt.Errorf("messages row %d: staged attachment is unavailable", i+1)
			}
			if err := writeMessage(ctx, tx, target, owner, id, observation, data); err != nil {
				return fmt.Errorf("store messages row %d: %w", i+1, err)
			}
			if history != nil {
				if err := history.bind(ctx, tx, i, id, observation); err != nil {
					return err
				}
			}
			result.Messages++
			if a != nil {
				switch a.Status {
				case stored:
					result.StoredFiles++
				case omitted:
					result.OmittedFiles++
				case missing:
					result.MissingFiles++
				case unsupported:
					result.UnsupportedFiles++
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
			if result.HasUnavailableFiles() {
				o.Outcome = "saved"
			}
			if history != nil {
				return history.publish(ctx, tx, o, e.channel.Name)
			}
			return finishFetch(ctx, tx, o, o.Outcome, time.Now().Unix())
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

func writeChannel(ctx context.Context, tx *sql.Tx, id any, c ChannelSource) error {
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

func writeMessage(ctx context.Context, tx *sql.Tx, target archiveTarget, owner, id int64, o Observation, data []byte) error {
	normalized, err := json.Marshal(o)
	if err != nil {
		return err
	}
	var a Attachment
	media := o.Media
	if o.Attachment != nil {
		a = *o.Attachment
	}
	if a.Status == unsupported {
		media, a.Status = "", ""
	}
	channel := target.key()
	direction := ""
	if o.Provenance != nil {
		direction = o.Provenance.Direction
		var conflict bool
		if err := tx.QueryRowContext(ctx, `
			SELECT EXISTS (SELECT 1 FROM message_observations
				WHERE channel_id = ? AND message_id = ? AND user_direction <> ?)`, channel, id, direction).Scan(&conflict); err != nil {
			return err
		}
		if conflict {
			return errors.New("private message sender conflicts with an earlier observation")
		}
	}
	if a.Status == stored {
		if _, err := tx.ExecContext(ctx, `INSERT INTO blobs(sha256, data)
			VALUES (?, coalesce(?, X'')) ON CONFLICT DO NOTHING`, a.SHA256, data); err != nil {
			return err
		}
	}
	hash := digest(normalized)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO message_observations(channel_id, message_id, source, digest, date, text, media,
			file_status, file_path, original_name, mime_type, size, width, height, sha256,
			grouped_id, media_id, rendition, unsupported_type, user_direction)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		channel, id, o.Source, hash, o.Date, o.Text, media,
		a.Status, a.Path, a.OriginalName, a.MIMEType, a.Size, a.Width, a.Height, a.SHA256,
		o.GroupedID, a.MediaID, a.Rendition, a.UnsupportedType, direction)
	// A basic group observation needs a verified owner to enter the feed.
	if err != nil || (target.channel < 0 && owner == 0) {
		return err
	}
	// A deduplicated observation can still be new to this owner.
	_, err = tx.ExecContext(ctx, `
		INSERT INTO observation_feed(channel_id, owner_id, message_id, source, digest)
		VALUES (?, ?, ?, ?, ?) ON CONFLICT(channel_id, owner_id, message_id, source, digest) DO NOTHING`,
		channel, owner, id, o.Source, hash)
	return err
}

func Show(ctx context.Context, path string, channel int64) (View, error) {
	return show(ctx, path, archiveTarget{channel: channel})
}

func ShowDialog(ctx context.Context, path string, dialog DialogID) (View, error) {
	return show(ctx, path, archiveTarget{dialog: dialog})
}

func show(ctx context.Context, path string, target archiveTarget) (View, error) {
	if strings.TrimSpace(path) == "" || !target.valid() {
		return View{}, errors.New("archive show requires --db FILE and --channel or --dialog")
	}
	view := View{ChannelID: target.channel, DialogID: target.dialog, Messages: []Message{}}
	err := transaction(ctx, path, "ro", false, func(tx *sql.Tx) error {
		sources, err := readChannelSources(ctx, tx, target.key())
		if err != nil {
			return err
		}
		if len(sources) == 0 {
			if target.dialog != "" {
				return errors.New("private dialog has no saved history in the archive")
			}
			return errors.New("channel is not in the archive")
		}
		if target.dialog != "" {
			view.DialogSources = sources
		} else {
			view.ChannelSources = sources
		}
		columns, err := observationColumns(ctx, tx, "text")
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT message_id, `+columns+`
			FROM message_observations WHERE channel_id = ? ORDER BY message_id, `+observationOrder, target.key())
		if err != nil {
			return err
		}
		view.Messages, err = readMessages(rows)
		return err
	})
	if err != nil {
		return View{}, err
	}
	view.Albums = observedAlbums(view.Messages)
	return view, nil
}

// Message IDs give the order of the observed members. History reads and
// imports can stop at window boundaries, so even a multi-item group is partial evidence.
func observedAlbums(messages []Message) []Album {
	var albums []Album
	index := make(map[string]int)
	for _, message := range messages {
		for _, o := range message.Observations {
			if o.GroupedID == "" {
				continue
			}
			i, exists := index[o.GroupedID]
			if !exists {
				i = len(albums)
				index[o.GroupedID] = i
				albums = append(albums, Album{GroupedID: o.GroupedID, Completeness: "unknown"})
			}
			members := albums[i].MessageIDs
			if len(members) == 0 || members[len(members)-1] != message.ID {
				albums[i].MessageIDs = append(members, message.ID)
			}
		}
	}
	return albums
}

func readChannelSources(ctx context.Context, tx *sql.Tx, channel any) ([]ChannelSource, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT source, name, date_from, date_to, timezone FROM channel_sources WHERE channel_id = ?
		ORDER BY source DESC, name, date_from, date_to, timezone`, channel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sources := []ChannelSource{}
	for rows.Next() {
		var c ChannelSource
		if err := rows.Scan(&c.Source, &c.Name, &c.From, &c.To, &c.Timezone); err != nil {
			return nil, err
		}
		sources = append(sources, c)
	}
	return sources, rows.Err()
}

// Within a message, descending source order puts gotd first. The digest is
// a stable tie breaker for distinct observations from the same source.
const observationOrder = "source DESC, digest"

const attachmentColumns = `media, file_status, file_path, original_name,
	mime_type, size, width, height, coalesce(sha256, '')`

func observationColumns(ctx context.Context, tx *sql.Tx, textColumn string) (string, error) {
	version, err := readSchemaVersion(ctx, tx)
	if err != nil {
		return "", err
	}
	media := "grouped_id, media_id, rendition, unsupported_type"
	if version < mediaVersion {
		media = "'', '', '', ''"
	}
	direction := "user_direction"
	if version < dialogVersion {
		direction = "''"
	}
	return "source, date, " + textColumn + ", " + attachmentColumns + ", " + media + ", channel_id, " + direction, nil
}

func readMessages(rows *sql.Rows) ([]Message, error) {
	defer rows.Close()
	messages := []Message{}
	var message *Message
	for rows.Next() {
		var id int64
		o, err := scanObservation(rows, &id)
		if err != nil {
			return nil, err
		}
		if message == nil || message.ID != id {
			messages = append(messages, Message{ID: id, Date: o.Date, Text: o.Text, Media: o.Media})
			message = &messages[len(messages)-1]
		}
		message.Observations = append(message.Observations, o)
		if o.Attachment != nil && (message.Attachment == nil ||
			(message.Attachment.Status != stored && o.Attachment.Status == stored)) {
			message.Attachment = o.Attachment
		}
	}
	return messages, rows.Err()
}

// scanObservation reads observationColumns after any leading columns.
func scanObservation(rows *sql.Rows, leading ...any) (Observation, error) {
	var o Observation
	var a Attachment
	var key any
	var direction string
	if err := rows.Scan(append(leading, &o.Source, &o.Date, &o.Text, &o.Media, &a.Status,
		&a.Path, &a.OriginalName, &a.MIMEType, &a.Size, &a.Width, &a.Height, &a.SHA256,
		&o.GroupedID, &a.MediaID, &a.Rendition, &a.UnsupportedType, &key, &direction)...); err != nil {
		return Observation{}, err
	}
	target, err := readTarget(key)
	if err != nil {
		return Observation{}, err
	}
	if target.dialog != "" {
		o.Provenance, err = target.dialog.provenance(direction)
		if err != nil {
			return Observation{}, err
		}
	}
	if a.UnsupportedType != "" {
		o.Media, a.Status = unsupported, unsupported
	}
	if a.Status != "" {
		a.Kind = o.Media
		o.Attachment = &a
	}
	return o, nil
}

// Extract writes the preferred stored attachment to out without consulting
// the source directory or constructing an output name from export metadata.
func Extract(ctx context.Context, path string, channel, message int64, out io.Writer) error {
	return extract(ctx, path, archiveTarget{channel: channel}, message, nil, out)
}

func ExtractDialog(ctx context.Context, path string, dialog DialogID, message int64, out io.Writer) error {
	return extract(ctx, path, archiveTarget{dialog: dialog}, message, nil, out)
}

// ExtractObservation writes the exact observation's stored attachment.
func ExtractObservation(ctx context.Context, path, value string, out io.Writer) error {
	key, err := parseObservationKey(value)
	if err != nil {
		return err
	}
	return extract(ctx, path, key.target, key.message, &key, out)
}

func extract(ctx context.Context, path string, target archiveTarget, message int64, key *observationKey, out io.Writer) error {
	if strings.TrimSpace(path) == "" || !target.valid() || message <= 0 {
		if key != nil {
			return errors.New("archive extract --observation requires --db FILE")
		}
		return errors.New("archive extract requires --db FILE, --channel or --dialog, and a positive --message ID")
	}
	args := []any{target.key(), message}
	filter := ""
	if key != nil {
		filter = " AND source = ? AND digest = ?"
		args = append(args, key.source, key.digest)
	}
	var data []byte
	var hash string
	err := transaction(ctx, path, "ro", false, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `
			SELECT sha256, data FROM blobs WHERE sha256 = (
				SELECT sha256 FROM message_observations
				WHERE channel_id = ? AND message_id = ? AND file_status = 'stored'`+filter+`
				ORDER BY `+observationOrder+` LIMIT 1
			)`, args...).Scan(&hash, &data)
	})
	if errors.Is(err, sql.ErrNoRows) {
		if key != nil {
			return errors.New("no stored attachment for archive observation")
		}
		if target.dialog != "" {
			return errors.New("no stored attachment for private dialog and message")
		}
		return errors.New("no stored attachment for channel and message")
	}
	if err != nil {
		return err
	}
	if (key != nil || target.dialog != "") && digest(data) != hash {
		return errors.New("archive is corrupt: attachment SHA-256 mismatch")
	}
	_, err = bytes.NewReader(data).WriteTo(out)
	return err
}
