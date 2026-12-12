package archivedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
)

type PDFSearchOptions struct {
	Query    string
	Channel  int64
	DialogID DialogID
	Limit    int
}

type PDFSearchResult struct {
	Matches []PDFSearchHit `json:"matches"`
}

type PDFSearchHit struct {
	ObservationKey string   `json:"observation_key"`
	ChannelID      int64    `json:"channel_id,omitempty"`
	DialogID       DialogID `json:"dialog_id,omitempty"`
	MessageID      int64    `json:"message_id"`
	Date           int64    `json:"date"`
	SHA256         string   `json:"sha256"`
	Filename       string   `json:"filename,omitempty"`
	Snippet        string   `json:"snippet"`
	PostURL        string   `json:"post_url,omitempty"`
}

// SearchPDFs searches cached document text in an existing archive.
func SearchPDFs(ctx context.Context, dbPath string, opts PDFSearchOptions) (PDFSearchResult, error) {
	query := pdfNormalizeSpace(opts.Query)
	if strings.TrimSpace(dbPath) == "" || query == "" {
		return PDFSearchResult{}, errors.New("archive search-pdf requires --db FILE and a nonempty --query")
	}
	if opts.Limit < 1 || opts.Limit > maxSearchLimit {
		return PDFSearchResult{}, fmt.Errorf("--limit must be between 1 and %d", maxSearchLimit)
	}
	target := archiveTarget{channel: opts.Channel, dialog: opts.DialogID}
	filtered := opts.Channel != 0 || opts.DialogID != ""
	if filtered && !target.valid() {
		return PDFSearchResult{}, errors.New("archive search-pdf accepts one archive ID in --channel or --dialog")
	}
	pattern, err := regexp.Compile("(?i)" + regexp.QuoteMeta(query))
	if err != nil {
		return PDFSearchResult{}, fmt.Errorf("invalid --query: %w", err)
	}

	result := PDFSearchResult{Matches: []PDFSearchHit{}}
	err = transaction(ctx, dbPath, "ro", false, func(tx *sql.Tx) error {
		if filtered {
			if err := requireTarget(ctx, tx, target); err != nil {
				return err
			}
		}
		var indexed bool
		err := tx.QueryRowContext(ctx, `
			SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = 'pdf_text_cache')
		`).Scan(&indexed)
		if err != nil || !indexed {
			return err
		}
		result.Matches, err = findPDFMatches(ctx, tx, target, opts.Limit, pattern)
		if err != nil {
			return err
		}
		return describePDFMatches(ctx, tx, result.Matches)
	})
	if err != nil {
		return PDFSearchResult{}, err
	}
	return result, nil
}

func findPDFMatches(ctx context.Context, tx *sql.Tx, filter archiveTarget, limit int, pattern *regexp.Regexp) ([]PDFSearchHit, error) {
	query := `
		SELECT o.channel_id, o.message_id, o.source, o.digest, o.date, o.original_name,
		       o.file_path, c.sha256, c.text
		FROM message_observations o JOIN pdf_text_cache c ON c.sha256 = o.sha256
		WHERE o.media = 'document' AND o.file_status = 'stored' AND c.status = 'indexed'`
	var args []any
	if filter != (archiveTarget{}) {
		query += " AND o.channel_id = ?"
		args = append(args, filter.key())
	} else {
		query += " AND typeof(o.channel_id) = 'integer'"
	}
	rows, err := tx.QueryContext(ctx, query+" ORDER BY o.channel_id, o.message_id, "+observationOrder, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	matches := []PDFSearchHit{}
	for len(matches) < limit && rows.Next() {
		var hit PDFSearchHit
		var key observationKey
		var identity any
		var file, content string
		err := rows.Scan(&identity, &key.message, &key.source, &key.digest,
			&hit.Date, &hit.Filename, &file, &hit.SHA256, &content)
		if err != nil {
			return nil, err
		}
		key.target, err = readTarget(identity)
		if err != nil {
			return nil, err
		}
		loc := pattern.FindStringIndex(content)
		if loc == nil {
			continue
		}
		hit.ObservationKey, hit.MessageID = key.String(), key.message
		hit.ChannelID, hit.DialogID = key.target.channel, key.target.dialog
		hit.Snippet = matchSnippet(content, loc[0], loc[1])
		if hit.Filename == "" && file != "" {
			hit.Filename = path.Base(file)
		}
		matches = append(matches, hit)
	}
	return matches, rows.Err()
}

func describePDFMatches(ctx context.Context, tx *sql.Tx, matches []PDFSearchHit) error {
	verified := make(map[string]bool)
	var channel int64
	var username string
	for i := range matches {
		hit := &matches[i]
		if !verified[hit.SHA256] {
			if err := verifyBlob(ctx, tx, hit.SHA256); err != nil {
				return err
			}
			verified[hit.SHA256] = true
		}
		if hit.DialogID != "" {
			continue
		}
		if channel != hit.ChannelID {
			var err error
			username, err = channelUsername(ctx, tx, hit.ChannelID)
			if err != nil {
				return err
			}
			channel = hit.ChannelID
		}
		hit.PostURL = postURL(username, hit.MessageID)
	}
	return nil
}
