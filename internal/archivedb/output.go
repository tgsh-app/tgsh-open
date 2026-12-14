package archivedb

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tgsh-app/tgsh-open/internal/outputview"
)

// OutputMatch identifies the observation that actually matched, which can
// differ from the preferred observation shown by an unqualified context read.
// Owners are verified per-observation bindings only; imports may be unattributed.
type OutputMatch struct {
	ObservationKey string               `json:"observation_key"`
	OwnerIDs       []int64              `json:"owner_ids"`
	Unattributed   bool                 `json:"unattributed"`
	Snippet        *outputview.Fragment `json:"snippet,omitempty"`
}

type OutputRow struct {
	ChannelID     int64        `json:"channel_id,omitempty"`
	DialogID      DialogID     `json:"dialog_id,omitempty"`
	MessageID     int64        `json:"message_id"`
	TextMatch     *OutputMatch `json:"text_match,omitempty"`
	FilenameMatch *OutputMatch `json:"filename_match,omitempty"`
	PDFMatch      *OutputMatch `json:"pdf_match,omitempty"`
}

type SearchOutput = outputview.Result[OutputRow]

// SearchReduced scans the same local observations and preserves post grouping
// and ordering. Only the bounded page is retained. No attachment bytes or
// display metadata are loaded, and no archive migration is performed.
func SearchReduced(ctx context.Context, dbPath string, opts SearchOptions, output outputview.Options) (SearchOutput, error) {
	if err := output.Validate(); err != nil {
		return SearchOutput{}, err
	}
	if strings.TrimSpace(dbPath) == "" || opts.Query == "" {
		return SearchOutput{}, errors.New("archive search requires --db FILE and a nonempty --query")
	}
	target := archiveTarget{channel: opts.Channel, dialog: opts.DialogID}
	filtered := opts.Channel != 0 || opts.DialogID != ""
	if filtered && !target.valid() {
		return SearchOutput{}, errors.New("archive search accepts one archive ID in --channel or --dialog")
	}
	if opts.Kind != "" && opts.Kind != "photo" && opts.Kind != "document" {
		return SearchOutput{}, errors.New("--kind must be photo or document")
	}
	dates, err := parseSearchDates(opts.From, opts.To, opts.Timezone)
	if err != nil {
		return SearchOutput{}, err
	}
	pattern, err := regexp.Compile("(?i)" + regexp.QuoteMeta(opts.Query))
	if err != nil {
		return SearchOutput{}, errors.New("invalid --query")
	}
	scope := outputview.Scope{Kind: "archive_messages", ChannelID: opts.Channel, DialogID: string(opts.DialogID)}
	result := outputview.New[OutputRow](output, scope, "unknown")
	err = transaction(ctx, dbPath, "ro", false, func(tx *sql.Tx) error {
		if filtered {
			if err := requireTarget(ctx, tx, target); err != nil {
				return err
			}
		}
		if err := scanSearchOutput(ctx, tx, opts, dates, pattern, output, &result); err != nil {
			return err
		}
		return bindOutputOwners(ctx, tx, result.Items)
	})
	if err != nil {
		return SearchOutput{}, err
	}
	return result, nil
}

func scanSearchOutput(ctx context.Context, tx *sql.Tx, opts SearchOptions, dates searchDates, pattern *regexp.Regexp, output outputview.Options, result *SearchOutput) error {
	where := []string{"typeof(channel_id) = 'integer'"}
	var args []any
	if opts.Channel != 0 || opts.DialogID != "" {
		where = []string{"channel_id = ?"}
		args = append(args, (archiveTarget{channel: opts.Channel, dialog: opts.DialogID}).key())
	}
	if opts.Kind != "" {
		where = append(where, "media = ?")
		args = append(args, opts.Kind)
	}
	var margin time.Duration
	if dates.location != time.UTC {
		margin = 24 * time.Hour
	}
	if dates.from != nil {
		where = append(where, "date >= ?")
		args = append(args, dates.from.Add(-margin).Unix())
	}
	if dates.until != nil {
		where = append(where, "date < ?")
		args = append(args, dates.until.Add(margin).Unix())
	}
	rows, err := tx.QueryContext(ctx, `SELECT channel_id, message_id, source, digest, date, text, file_status, original_name, file_path
		FROM message_observations WHERE `+strings.Join(where, " AND ")+" ORDER BY channel_id, message_id, "+observationOrder, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var hit OutputRow
	flush := func() {
		if hit.TextMatch != nil || hit.FilenameMatch != nil {
			result.Add(output, func() OutputRow { return hit })
		}
	}
	for rows.Next() {
		var identity any
		var key observationKey
		var date int64
		var text, status, name, file string
		if err := rows.Scan(&identity, &key.message, &key.source, &key.digest, &date, &text, &status, &name, &file); err != nil {
			return err
		}
		key.target, err = readTarget(identity)
		if err != nil {
			return err
		}
		if hit.ChannelID != key.target.channel || hit.DialogID != key.target.dialog || hit.MessageID != key.message {
			flush()
			hit = OutputRow{ChannelID: key.target.channel, DialogID: key.target.dialog, MessageID: key.message}
		}
		if !dates.includes(date) {
			continue
		}
		keepText := output.Mode == "compact" && result.Returned < output.Limit
		if hit.TextMatch == nil {
			if loc := pattern.FindStringIndex(text); loc != nil {
				hit.TextMatch = newOutputMatch(key, text, loc[0], output, keepText)
			}
		}
		if status != "" && hit.FilenameMatch == nil {
			if matched := matchedFilename(pattern, name, file); matched != "" {
				hit.FilenameMatch = newOutputMatch(key, matched, 0, output, keepText)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	flush()
	return nil
}

func newOutputMatch(key observationKey, text string, first int, output outputview.Options, keepText bool) *OutputMatch {
	m := &OutputMatch{ObservationKey: key.String(), OwnerIDs: []int64{}}
	if keepText {
		start := first
		for range min(40, output.SnippetChars/4) {
			if start == 0 {
				break
			}
			_, size := utf8.DecodeLastRuneInString(text[:start])
			start -= size
		}
		s := text[start:]
		if start > 0 {
			s = "…" + s
		}
		fragment := outputview.Text(s, output.SnippetChars)
		fragment.Truncated = fragment.Truncated || start > 0
		m.Snippet = &fragment
	}
	return m
}

func bindOutputOwners(ctx context.Context, tx *sql.Tx, rows []OutputRow) error {
	if len(rows) == 0 {
		return nil
	}
	version, err := readSchemaVersion(ctx, tx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		for _, match := range []*OutputMatch{row.TextMatch, row.FilenameMatch, row.PDFMatch} {
			if match == nil {
				continue
			}
			key, err := parseObservationKey(match.ObservationKey)
			if err != nil {
				return err
			}
			if key.target.dialog != "" {
				owner, _, _ := key.target.dialog.users()
				match.OwnerIDs = []int64{owner}
				continue
			}
			match.Unattributed = true
			if version < incrementalVersion {
				continue
			}
			owners, err := tx.QueryContext(ctx, `SELECT owner_id FROM observation_feed
				WHERE channel_id = ? AND message_id = ? AND source = ? AND digest = ? ORDER BY owner_id`,
				key.target.key(), key.message, key.source, key.digest)
			if err != nil {
				return err
			}
			unknown := false
			for owners.Next() {
				var id int64
				if err := owners.Scan(&id); err != nil {
					owners.Close()
					return err
				}
				if id == 0 {
					unknown = true
				} else {
					match.OwnerIDs = append(match.OwnerIDs, id)
				}
			}
			err = owners.Err()
			owners.Close()
			if err != nil {
				return err
			}
			match.Unattributed = unknown || len(match.OwnerIDs) == 0
		}
	}
	return nil
}

// SearchPDFsReduced searches only already indexed text, without Poppler or
// loading blobs. Totals count observations, as in the default PDF search.
func SearchPDFsReduced(ctx context.Context, dbPath string, opts PDFSearchOptions, output outputview.Options) (SearchOutput, error) {
	if err := output.Validate(); err != nil {
		return SearchOutput{}, err
	}
	query := pdfNormalizeSpace(opts.Query)
	if strings.TrimSpace(dbPath) == "" || query == "" {
		return SearchOutput{}, errors.New("archive search-pdf requires --db FILE and a nonempty --query")
	}
	target := archiveTarget{channel: opts.Channel, dialog: opts.DialogID}
	filtered := opts.Channel != 0 || opts.DialogID != ""
	if filtered && !target.valid() {
		return SearchOutput{}, errors.New("archive search-pdf accepts one archive ID in --channel or --dialog")
	}
	pattern, err := regexp.Compile("(?i)" + regexp.QuoteMeta(query))
	if err != nil {
		return SearchOutput{}, errors.New("invalid --query")
	}
	scope := outputview.Scope{Kind: "archive_pdf_text", ChannelID: opts.Channel, DialogID: string(opts.DialogID), IndexStatus: "absent"}
	result := outputview.New[OutputRow](output, scope, "unknown")
	err = transaction(ctx, dbPath, "ro", false, func(tx *sql.Tx) error {
		if filtered {
			if err := requireTarget(ctx, tx, target); err != nil {
				return err
			}
		}
		var indexed bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = 'pdf_text_cache')`).Scan(&indexed); err != nil {
			return err
		}
		if !indexed {
			return nil
		}
		result.Scope.IndexStatus = "present"
		if err := scanPDFOutput(ctx, tx, target, pattern, output, &result); err != nil {
			return err
		}
		return bindOutputOwners(ctx, tx, result.Items)
	})
	if err != nil {
		return SearchOutput{}, err
	}
	return result, nil
}

func scanPDFOutput(ctx context.Context, tx *sql.Tx, target archiveTarget, pattern *regexp.Regexp, output outputview.Options, result *SearchOutput) error {
	query := `SELECT o.channel_id, o.message_id, o.source, o.digest, c.text
		FROM message_observations o JOIN pdf_text_cache c ON c.sha256 = o.sha256
		WHERE o.media = 'document' AND o.file_status = 'stored' AND c.status = 'indexed'`
	var args []any
	if target != (archiveTarget{}) {
		query += " AND o.channel_id = ?"
		args = append(args, target.key())
	} else {
		query += " AND typeof(o.channel_id) = 'integer'"
	}
	rows, err := tx.QueryContext(ctx, query+" ORDER BY o.channel_id, o.message_id, "+observationOrder, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var identity any
		var key observationKey
		var content string
		if err := rows.Scan(&identity, &key.message, &key.source, &key.digest, &content); err != nil {
			return err
		}
		key.target, err = readTarget(identity)
		if err != nil {
			return err
		}
		loc := pattern.FindStringIndex(content)
		if loc == nil {
			continue
		}
		result.Add(output, func() OutputRow {
			return OutputRow{ChannelID: key.target.channel, DialogID: key.target.dialog, MessageID: key.message,
				PDFMatch: newOutputMatch(key, content, loc[0], output, output.Mode == "compact")}
		})
	}
	return rows.Err()
}
