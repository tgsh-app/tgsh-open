package archivefetch

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

type stagedFetch struct {
	types      []string
	dir        string
	attempt    *archivedb.FetchAttempt
	dialog     archivedb.DialogID
	skipped    int
	history    *archivedb.ChannelHistory
	exportHash hash.Hash
}

func newStagedFetch() (*stagedFetch, error) {
	dir, err := os.MkdirTemp("", "tgsh-archive-fetch-")
	if err != nil {
		return nil, fmt.Errorf("create archive staging directory: %w", err)
	}
	return &stagedFetch{dir: dir}, nil
}

func (s *stagedFetch) begin(ctx context.Context, db string, scope archivedb.CoverageOptions, startedAt time.Time) error {
	var err error
	s.dialog = scope.DialogID
	s.attempt, err = archivedb.BeginFetchAt(ctx, db, scope, startedAt)
	return err
}

func (s *stagedFetch) read(ctx context.Context, api *tg.Client, peer tg.InputPeerClass,
	db string, scope archivedb.CoverageOptions, name string, dates dateRange, now func() time.Time) error {
	if s.attempt == nil {
		if err := s.begin(ctx, db, scope, now()); err != nil {
			return err
		}
	}
	if scope.ChannelID > 0 {
		channel, ok := peer.(*tg.InputPeerChannel)
		if !ok || channel == nil || channel.ChannelID != scope.ChannelID {
			return errHistoryPeerMismatch
		}
		var err error
		s.history, err = s.attempt.ChannelHistory(channel.ChannelID, int64(dates.start), int64(dates.end), now)
		if err != nil {
			return err
		}
		s.exportHash = sha256.New()
	}
	// Include posts stamped in the starting second. Coverage uses the more
	// conservative exclusive boundary at the start of that second.
	if startedAt := s.attempt.StartedAt(); startedAt < int64(dates.end) {
		dates.end = int(startedAt + 1)
	}
	var err error
	s.skipped, err = s.stageExport(ctx, api, peer, scope, name, dates, filepath.Join(s.dir, "export.json"))
	if err != nil {
		return err
	}
	return ctx.Err()
}

func (s *stagedFetch) publish(ctx context.Context) (archivedb.ImportResult, error) {
	if err := ctx.Err(); err != nil {
		return archivedb.ImportResult{}, err
	}
	var result archivedb.ImportResult
	var err error
	path := filepath.Join(s.dir, "export.json")
	if s.history != nil {
		result, err = s.history.Publish(ctx, path, fmt.Sprintf("%x", s.exportHash.Sum(nil)))
	} else {
		result, err = s.attempt.Publish(ctx, path)
	}
	if err != nil {
		return archivedb.ImportResult{}, err
	}
	result.SkippedService = s.skipped
	return result, nil
}

func (s *stagedFetch) cleanup(ctx context.Context, err error) error {
	defer os.RemoveAll(s.dir)
	if s.attempt == nil || err == nil {
		return err
	}
	cancelled := ctx.Err() != nil
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var finishErr error
	if !cancelled && s.dialog != "" && errors.Is(err, ErrAccessDenied) {
		finishErr = s.attempt.Unavailable(cleanup, errors.Is(err, errDialogAbsent))
	} else {
		finishErr = s.attempt.Abort(cleanup, cancelled)
	}
	if finishErr != nil {
		return errors.Join(err, fmt.Errorf("record unsuccessful archive fetch: %w", finishErr))
	}
	return err
}

type exportHeader struct {
	Channel   string             `json:"channel"`
	ChannelID int64              `json:"channel_id,omitempty"`
	DialogID  archivedb.DialogID `json:"dialog_id,omitempty"`
	From      string             `json:"from"`
	To        string             `json:"to"`
	Timezone  string             `json:"timezone"`
}

type exportMessage struct {
	ID              int    `json:"id"`
	Date            int    `json:"date"`
	Text            string `json:"text"`
	Media           string `json:"media,omitempty"`
	File            string `json:"file,omitempty"`
	OriginalName    string `json:"original_name,omitempty"`
	Size            *int64 `json:"size,omitempty"`
	GroupedID       string `json:"grouped_id,omitempty"`
	MediaID         string `json:"media_id,omitempty"`
	Rendition       string `json:"rendition,omitempty"`
	FileStatus      string `json:"file_status,omitempty"`
	UnsupportedType string `json:"unsupported_type,omitempty"`
	Direction       string `json:"direction,omitempty"`
}

func (s *stagedFetch) stageExport(ctx context.Context, api *tg.Client, peer tg.InputPeerClass, scope archivedb.CoverageOptions, name string,
	dates dateRange, path string) (skipped int, err error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()

	var out io.Writer = file
	if s.history != nil {
		out = io.MultiWriter(file, s.exportHash)
	}
	w := &limitWriter{w: out, remaining: archivedb.MaxExportBytes, tooLarge: "archive JSON exceeds 32 MiB"}
	header, err := json.Marshal(exportHeader{Channel: name, ChannelID: scope.ChannelID, DialogID: scope.DialogID,
		From: scope.From, To: scope.To, Timezone: scope.Timezone})
	if err != nil {
		return 0, err
	}
	if _, err := w.Write(header[:len(header)-1]); err != nil {
		return 0, err
	}
	if _, err := io.WriteString(w, ",\"messages\":["); err != nil {
		return 0, err
	}
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	dir := filepath.Dir(path)
	first := true
	skipped, err = readHistory(ctx, api, peer, scope.OwnerID, scope.DialogID, dates, func(msg *tg.Message, direction string) error {
		row, err := stageMessage(ctx, api, dir, msg, s.history, s.types...)
		if err != nil {
			return err
		}
		row.Direction = direction
		if !first {
			if _, err := io.WriteString(w, ","); err != nil {
				return err
			}
		}
		first = false
		return encoder.Encode(row)
	})
	if err != nil {
		return 0, err
	}
	_, err = io.WriteString(w, "]}\n")
	return skipped, err
}

type limitWriter struct {
	w         io.Writer
	remaining int64
	tooLarge  string
}

func (w *limitWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, errors.New(w.tooLarge)
	}
	n, err := w.w.Write(p)
	w.remaining -= int64(n)
	return n, err
}
