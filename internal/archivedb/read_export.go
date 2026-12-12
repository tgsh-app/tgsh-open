package archivedb

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
)

const exportSourceType = "channel"

type ArchiveExport struct {
	Format         string              `json:"format"`
	Version        int                 `json:"version"`
	ChannelID      string              `json:"channel_id"`
	ChannelSources []ChannelSource     `json:"channel_sources"`
	Coverage       CoverageReport      `json:"coverage"`
	Observations   []ExportObservation `json:"observations"`
}

type ExportObservation struct {
	Key        string `json:"key"`
	SourceType string `json:"source_type"`
	ChannelID  string `json:"channel_id"`
	MessageID  string `json:"message_id"`
	Digest     string `json:"digest"`
	Observation
}

// Export reads the observations and coverage for a channel from one snapshot.
func Export(ctx context.Context, path string, channel int64, window Window) (ArchiveExport, error) {
	if strings.TrimSpace(path) == "" || !ValidArchiveID(channel) {
		return ArchiveExport{}, errors.New("archive export requires --db FILE and an archive ID in --channel")
	}
	dates, err := window.parse()
	if err != nil {
		return ArchiveExport{}, err
	}
	result := ArchiveExport{Format: "tgsh-open.archive-export", Version: 1, ChannelID: strconv.FormatInt(channel, 10)}
	bounds := dates.Bounds()
	var coverage []CoverageObservation
	err = transaction(ctx, path, "ro", false, func(tx *sql.Tx) error {
		if err := requireChannel(ctx, tx, channel); err != nil {
			return err
		}
		var err error
		result.ChannelSources, err = readChannelSources(ctx, tx, channel)
		if err != nil {
			return err
		}
		result.Observations, err = exportObservations(ctx, tx, channel, bounds)
		if err != nil {
			return err
		}
		coverage, err = readCoverageForRange(ctx, tx, channel, bounds)
		return err
	})
	if err != nil {
		return ArchiveExport{}, err
	}
	result.Coverage, err = summarizeCoverage(ctx, CoverageOptions{ChannelID: channel, Window: window}, dates, coverage)
	if err != nil {
		return ArchiveExport{}, err
	}
	return result, nil
}

func exportObservations(ctx context.Context, tx *sql.Tx, channel int64, bounds archivecalendar.Interval) ([]ExportObservation, error) {
	columns, err := observationColumns(ctx, tx, "text")
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT message_id, digest, file_status = 'stored' AND NOT EXISTS (
			SELECT 1 FROM blobs WHERE blobs.sha256 = message_observations.sha256
		), `+columns+`
		FROM message_observations WHERE channel_id = ? AND date >= ? AND date < ?
		ORDER BY message_id, `+observationOrder, channel, bounds.Start, bounds.End)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	observations := []ExportObservation{}
	channelID := strconv.FormatInt(channel, 10)
	for rows.Next() {
		var message int64
		var digest string
		var missingBlob bool
		o, err := scanObservation(rows, &message, &digest, &missingBlob)
		if err != nil {
			return nil, err
		}
		key := observationKey{channel: channel, message: message, source: o.Source, digest: digest}
		if missingBlob {
			return nil, fmt.Errorf("archive is corrupt: stored attachment bytes are missing for %s", key)
		}
		observations = append(observations, ExportObservation{
			Key: key.String(), SourceType: exportSourceType, ChannelID: channelID,
			MessageID: strconv.FormatInt(message, 10), Digest: digest, Observation: o,
		})
	}
	return observations, rows.Err()
}

type observationKey struct {
	channel, message int64
	source, digest   string
}

func (k observationKey) String() string {
	return fmt.Sprintf("%s:%d:%d:%s:%s", exportSourceType, k.channel, k.message, k.source, k.digest)
}

func parseObservationKey(value string) (observationKey, error) {
	invalid := errors.New("--observation must be a key from archive export")
	parts := strings.Split(value, ":")
	if len(parts) != 5 || parts[0] != exportSourceType || (parts[3] != gotd && parts[3] != desktop) || len(parts[4]) != sha256.Size*2 {
		return observationKey{}, invalid
	}
	channel, channelErr := strconv.ParseInt(parts[1], 10, 64)
	message, messageErr := strconv.ParseInt(parts[2], 10, 64)
	key := observationKey{channel: channel, message: message, source: parts[3], digest: parts[4]}
	if _, err := hex.DecodeString(key.digest); err != nil || key.digest != strings.ToLower(key.digest) ||
		channelErr != nil || messageErr != nil || !ValidArchiveID(channel) || message <= 0 || key.String() != value {
		return observationKey{}, invalid
	}
	return key, nil
}
