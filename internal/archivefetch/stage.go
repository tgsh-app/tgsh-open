package archivefetch

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

type exportHeader struct {
	Channel   string `json:"channel"`
	ChannelID int64  `json:"channel_id"`
	From      string `json:"from"`
	To        string `json:"to"`
	Timezone  string `json:"timezone"`
}

type exportMessage struct {
	ID           int    `json:"id"`
	Date         int    `json:"date"`
	Text         string `json:"text"`
	Media        string `json:"media,omitempty"`
	File         string `json:"file,omitempty"`
	OriginalName string `json:"original_name,omitempty"`
	Size         *int64 `json:"size,omitempty"`
}

func stageExport(ctx context.Context, api *tg.Client, channel *tg.InputPeerChannel, opts Options, username string,
	dates dateRange, path string) (skipped int, err error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()

	w := &limitWriter{w: file, remaining: archivedb.MaxExportBytes, tooLarge: "archive JSON exceeds 32 MiB"}
	header, err := json.Marshal(exportHeader{Channel: username, ChannelID: channel.ChannelID,
		From: opts.From, To: opts.To, Timezone: opts.Timezone})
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
	skipped, err = readHistory(ctx, api, channel, dates, func(msg *tg.Message) error {
		row, err := stageMessage(ctx, api, dir, msg)
		if err != nil {
			return err
		}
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
