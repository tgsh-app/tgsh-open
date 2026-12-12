package archivedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const DefaultSearchLimit = 50
const maxSearchLimit = 500

type SearchOptions struct {
	Query    string
	Channel  int64
	DialogID DialogID
	From     string
	To       string
	Timezone string
	Kind     string
	Limit    int
}

type SearchResult struct {
	Matches []SearchHit `json:"matches"`
}

type SearchHit struct {
	ChannelID     int64           `json:"channel_id,omitempty"`
	DialogID      DialogID        `json:"dialog_id,omitempty"`
	MessageID     int64           `json:"message_id"`
	Date          int64           `json:"date"`
	Media         string          `json:"media,omitempty"`
	Attachment    *Attachment     `json:"attachment,omitempty"`
	Extractable   bool            `json:"extractable"`
	TextMatch     *TextMatch      `json:"text_match,omitempty"`
	FilenameMatch *FilenameMatch  `json:"filename_match,omitempty"`
	PostURL       string          `json:"post_url,omitempty"`
	Provenance    *UserProvenance `json:"provenance,omitempty"`
}

type TextMatch struct {
	Source  string `json:"source"`
	Date    int64  `json:"date"`
	Snippet string `json:"snippet"`
}

type FilenameMatch struct {
	Source string `json:"source"`
	Date   int64  `json:"date"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Status string `json:"status"`
}

func Search(ctx context.Context, dbPath string, opts SearchOptions) (SearchResult, error) {
	if strings.TrimSpace(dbPath) == "" || opts.Query == "" {
		return SearchResult{}, errors.New("archive search requires --db FILE and a nonempty --query")
	}
	if opts.Limit < 1 || opts.Limit > maxSearchLimit {
		return SearchResult{}, fmt.Errorf("--limit must be between 1 and %d", maxSearchLimit)
	}
	target := archiveTarget{channel: opts.Channel, dialog: opts.DialogID}
	filtered := opts.Channel != 0 || opts.DialogID != ""
	if filtered && !target.valid() {
		return SearchResult{}, errors.New("archive search accepts one archive ID in --channel or --dialog")
	}
	if opts.Kind != "" && opts.Kind != "photo" && opts.Kind != "document" {
		return SearchResult{}, errors.New("--kind must be photo or document")
	}
	dates, err := parseSearchDates(opts.From, opts.To, opts.Timezone)
	if err != nil {
		return SearchResult{}, err
	}
	pattern, err := regexp.Compile("(?i)" + regexp.QuoteMeta(opts.Query))
	if err != nil {
		return SearchResult{}, fmt.Errorf("invalid --query: %w", err)
	}

	var result SearchResult
	err = transaction(ctx, dbPath, "ro", false, func(tx *sql.Tx) error {
		if filtered {
			if err := requireTarget(ctx, tx, target); err != nil {
				return err
			}
		}
		hits, err := findMatches(ctx, tx, opts, dates, pattern)
		result.Matches = hits
		if err != nil || len(result.Matches) == 0 {
			return err
		}
		return describeHits(ctx, tx, result.Matches)
	})
	if err != nil {
		return SearchResult{}, err
	}
	return result, nil
}

func findMatches(ctx context.Context, tx *sql.Tx, opts SearchOptions, dates searchDates, pattern *regexp.Regexp) ([]SearchHit, error) {
	var where []string
	var args []any
	if opts.Channel != 0 || opts.DialogID != "" {
		where = append(where, "channel_id = ?")
		args = append(args, (archiveTarget{channel: opts.Channel, dialog: opts.DialogID}).key())
	} else {
		where = append(where, "typeof(channel_id) = 'integer'")
	}
	if opts.Kind != "" {
		where = append(where, "media = ?")
		args = append(args, opts.Kind)
	}
	// For non-UTC dates, leave room for the zone offset in either direction.
	// The local date check below handles transitions even across midnight.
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
	query := `SELECT channel_id, message_id, source, date, text, media, file_status, original_name, file_path
		FROM message_observations`
	query += " WHERE " + strings.Join(where, " AND ")
	rows, err := tx.QueryContext(ctx, query+" ORDER BY channel_id, message_id, "+observationOrder, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	hits := []SearchHit{}
	var hit SearchHit
	for rows.Next() {
		var key any
		var message, date int64
		var source, text, media, status, name, file string
		if err := rows.Scan(&key, &message, &source, &date, &text, &media, &status, &name, &file); err != nil {
			return nil, err
		}
		target, err := readTarget(key)
		if err != nil {
			return nil, err
		}
		if hit.ChannelID != target.channel || hit.DialogID != target.dialog || hit.MessageID != message {
			if hit.TextMatch != nil || hit.FilenameMatch != nil {
				hits = append(hits, hit)
				if len(hits) == opts.Limit {
					break
				}
			}
			hit = SearchHit{ChannelID: target.channel, DialogID: target.dialog, MessageID: message}
		}
		if !dates.includes(date) {
			continue
		}
		if hit.TextMatch == nil {
			if loc := pattern.FindStringIndex(text); loc != nil {
				hit.TextMatch = &TextMatch{Source: source, Date: date, Snippet: matchSnippet(text, loc[0], loc[1])}
			}
		}
		if status != "" && hit.FilenameMatch == nil {
			if matched := matchedFilename(pattern, name, file); matched != "" {
				hit.FilenameMatch = &FilenameMatch{Source: source, Date: date, Name: matched, Kind: media, Status: status}
			}
		}
	}
	if len(hits) < opts.Limit && (hit.TextMatch != nil || hit.FilenameMatch != nil) {
		hits = append(hits, hit)
	}
	return hits, rows.Err()
}

func matchedFilename(pattern *regexp.Regexp, name, file string) string {
	if pattern.MatchString(name) {
		return name
	}
	if file != "" {
		if base := path.Base(file); pattern.MatchString(base) {
			return base
		}
	}
	return ""
}

func matchSnippet(text string, first, last int) string {
	const maxRunes = 160
	// Reserve two runes for ellipses and include the whole match if it fits.
	leading := min(40, max(0, maxRunes-2-utf8.RuneCountInString(text[first:last])))
	start := first
	for range leading {
		if start == 0 {
			break
		}
		_, size := utf8.DecodeLastRuneInString(text[:start])
		start -= size
	}
	end := start
	for range maxRunes - 2 {
		if end == len(text) {
			break
		}
		_, size := utf8.DecodeRuneInString(text[end:])
		end += size
	}
	snippet := text[start:end]
	if start > 0 {
		snippet = "…" + snippet
	}
	if end < len(text) {
		snippet += "…"
	}
	return snippet
}

func describeHits(ctx context.Context, tx *sql.Tx, hits []SearchHit) error {
	// Use all observations for the displayed metadata, including observations
	// that did not satisfy the search filters. There is no need to reread text.
	columns, err := observationColumns(ctx, tx, "''")
	if err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `
		SELECT message_id, `+columns+`
		FROM message_observations WHERE channel_id = ? AND message_id = ?
		ORDER BY `+observationOrder)
	if err != nil {
		return err
	}
	defer stmt.Close()
	var currentChannel int64
	var username string
	for i := range hits {
		hit := &hits[i]
		target := archiveTarget{channel: hit.ChannelID, dialog: hit.DialogID}
		rows, err := stmt.QueryContext(ctx, target.key(), hit.MessageID)
		if err != nil {
			return err
		}
		messages, err := readMessages(rows)
		if err != nil {
			return err
		}
		if len(messages) == 0 {
			return errors.New("matched message is missing from the archive")
		}
		message := messages[0]
		hit.Date, hit.Media, hit.Attachment = message.Date, message.Media, message.Attachment
		hit.Extractable = message.Attachment != nil && message.Attachment.Status == stored
		if err := requireStoredAttachment(ctx, tx, message.Attachment); err != nil {
			return err
		}
		if hit.DialogID != "" {
			hit.Provenance = message.Observations[0].Provenance
			continue
		}
		if currentChannel != hit.ChannelID {
			username, err = channelUsername(ctx, tx, hit.ChannelID)
			if err != nil {
				return err
			}
			currentChannel = hit.ChannelID
		}
		hit.PostURL = postURL(username, hit.MessageID)
	}
	return nil
}

type searchDates struct {
	from, until *time.Time
	location    *time.Location
}

func parseSearchDates(from, to, zone string) (searchDates, error) {
	dates := searchDates{location: time.UTC}
	if zone != "" {
		location, err := time.LoadLocation(zone)
		if err != nil || zone == "Local" {
			return searchDates{}, errors.New("--timezone must name an IANA time zone")
		}
		dates.location = location
	}
	const layout = "2006-01-02"
	if from != "" {
		day, err := time.Parse(layout, from)
		if err != nil {
			return searchDates{}, errors.New("--from must be a YYYY-MM-DD date")
		}
		dates.from = &day
	}
	if to != "" {
		day, err := time.Parse(layout, to)
		if err != nil {
			return searchDates{}, errors.New("--to must be a YYYY-MM-DD date")
		}
		if dates.from != nil && day.Before(*dates.from) {
			return searchDates{}, errors.New("--to must be on or after --from")
		}
		until := day.AddDate(0, 0, 1)
		dates.until = &until
	}
	return dates, nil
}

func (d searchDates) includes(seconds int64) bool {
	if d.location == time.UTC || (d.from == nil && d.until == nil) {
		return true // SQL applies the exact bounds for UTC.
	}
	y, m, day := time.Unix(seconds, 0).In(d.location).Date()
	date := time.Date(y, m, day, 0, 0, 0, 0, time.UTC)
	return (d.from == nil || !date.Before(*d.from)) && (d.until == nil || date.Before(*d.until))
}
