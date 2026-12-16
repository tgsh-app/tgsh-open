// Package archivedb stores and reads message history in a local SQLite archive.
package archivedb

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	MaxExportBytes     = 32 << 20
	MaxAttachmentBytes = 64 << 20
)

const (
	gotd        = "gotd"
	desktop     = "desktop"
	stored      = "stored"
	omitted     = "omitted"
	missing     = "missing"
	unsupported = "unsupported"
)

type ChannelSource struct {
	Source   string `json:"source"`
	Name     string `json:"name"`
	From     string `json:"from,omitempty"`
	To       string `json:"to,omitempty"`
	Timezone string `json:"timezone,omitempty"`
}

type export struct {
	digest  string
	id      int64
	dialog  DialogID
	channel ChannelSource
	rows    []json.RawMessage
}

type Attachment struct {
	Kind            string `json:"kind"`
	Status          string `json:"status"`
	Path            string `json:"path,omitempty"`
	OriginalName    string `json:"original_name,omitempty"`
	MIMEType        string `json:"mime_type,omitempty"`
	Size            *int64 `json:"size,omitempty"`
	Width           *int64 `json:"width,omitempty"`
	Height          *int64 `json:"height,omitempty"`
	SHA256          string `json:"sha256,omitempty"`
	MediaID         string `json:"media_id,omitempty"`
	Rendition       string `json:"rendition,omitempty"`
	UnsupportedType string `json:"unsupported_type,omitempty"`
}

type Observation struct {
	Source     string          `json:"source"`
	Date       int64           `json:"date"`
	Text       string          `json:"text"`
	Media      string          `json:"media,omitempty"`
	Attachment *Attachment     `json:"attachment,omitempty"`
	GroupedID  string          `json:"grouped_id,omitempty"`
	Provenance *UserProvenance `json:"provenance,omitempty"`
}

func readExport(root *os.Root, name, source string, live bool) (export, error) {
	data, _, err := readRegular(root, name, MaxExportBytes, nil)
	if err != nil {
		return export{}, fmt.Errorf("read export JSON (limit %d MiB): %w", MaxExportBytes>>20, err)
	}
	var raw struct {
		Channel   string            `json:"channel"`
		ChannelID int64             `json:"channel_id"`
		DialogID  DialogID          `json:"dialog_id"`
		From      string            `json:"from"`
		To        string            `json:"to"`
		Timezone  string            `json:"timezone"`
		Name      string            `json:"name"`
		Type      string            `json:"type"`
		ID        int64             `json:"id"`
		Messages  []json.RawMessage `json:"messages"`
	}
	if !utf8.Valid(data) || json.Unmarshal(data, &raw) != nil {
		return export{}, errors.New("invalid export JSON")
	}
	e := export{
		digest: digest(data),
		id:     raw.ChannelID,
		dialog: raw.DialogID,
		channel: ChannelSource{
			Source: source, Name: raw.Channel, From: raw.From, To: raw.To, Timezone: raw.Timezone,
		},
		rows: raw.Messages,
	}
	if source == desktop {
		if raw.Type != "public_channel" {
			return export{}, errors.New("desktop export must be a single public_channel")
		}
		e.id = raw.ID
		e.channel = ChannelSource{Source: source, Name: raw.Name}
	}
	if !live && e.dialog != "" {
		return export{}, errors.New("private dialogs require a verified live fetch")
	}
	if !(archiveTarget{channel: e.id, dialog: e.dialog}).valid() || (!live && e.id < 0) ||
		strings.TrimSpace(e.channel.Name) == "" || raw.Messages == nil {
		return export{}, errors.New("export requires a positive channel ID, a channel name and a messages array")
	}
	return e, nil
}

func parseGotd(raw json.RawMessage, dialog DialogID) (int64, Observation, error) {
	var row struct {
		ID              int64       `json:"id"`
		Date            *int64      `json:"date"`
		Text            *string     `json:"text"`
		Media           string      `json:"media"`
		File            string      `json:"file"`
		Size            *int64      `json:"size"`
		OriginalName    string      `json:"original_name"`
		GroupedID       json.Number `json:"grouped_id"`
		MediaID         json.Number `json:"media_id"`
		Rendition       string      `json:"rendition"`
		FileStatus      string      `json:"file_status"`
		UnsupportedType string      `json:"unsupported_type"`
		Direction       string      `json:"direction"`
	}
	if json.Unmarshal(raw, &row) != nil || row.ID <= 0 || row.Date == nil || row.Text == nil {
		return 0, Observation{}, errors.New("invalid gotd message ID, date, text or media fields")
	}
	if row.GroupedID == "0" {
		row.GroupedID = ""
	}
	if row.MediaID == "0" {
		row.MediaID = ""
	}
	for _, value := range []json.Number{row.GroupedID, row.MediaID} {
		if value != "" {
			id, err := value.Int64()
			if err != nil || id == 0 || strconv.FormatInt(id, 10) != value.String() {
				return 0, Observation{}, errors.New("invalid gotd grouped_id or media_id")
			}
		}
	}
	if row.FileStatus != "" && (row.FileStatus != missing || row.File != "" ||
		(row.Media != "photo" && row.Media != "document")) {
		return 0, Observation{}, errors.New("invalid gotd file_status")
	}
	o := Observation{Source: gotd, Date: *row.Date, Text: *row.Text, Media: row.Media, GroupedID: row.GroupedID.String()}
	if dialog != "" {
		p, err := dialog.provenance(row.Direction)
		if err != nil {
			return 0, Observation{}, err
		}
		o.Provenance = p
	}
	switch row.Media {
	case "photo", "document":
		o.Attachment = &Attachment{Kind: row.Media, Path: row.File, Size: row.Size, OriginalName: row.OriginalName,
			Status: row.FileStatus, MediaID: row.MediaID.String(), Rendition: row.Rendition}
	case unsupported:
		if row.File != "" || row.UnsupportedType == "" {
			return 0, Observation{}, errors.New("unsupported gotd media requires unsupported_type and no file")
		}
		o.Attachment = &Attachment{Kind: unsupported, Status: unsupported, UnsupportedType: row.UnsupportedType}
	case "", "webpage":
		if row.File != "" {
			return 0, Observation{}, errors.New("gotd file requires photo or document media")
		}
	default:
		return 0, Observation{}, errors.New("unsupported gotd media type")
	}
	return row.ID, o, nil
}

func parseDesktop(raw json.RawMessage) (int64, Observation, error) {
	var header struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &header) != nil {
		return 0, Observation{}, errors.New("invalid desktop message")
	}
	switch header.Type {
	case "service":
		return 0, Observation{}, nil
	case "message":
	default:
		return 0, Observation{}, errors.New("unsupported desktop message type")
	}
	var row struct {
		ID           int64           `json:"id"`
		Date         string          `json:"date_unixtime"`
		Text         json.RawMessage `json:"text"`
		Photo        *string         `json:"photo"`
		PhotoSize    *int64          `json:"photo_file_size"`
		Width        *int64          `json:"width"`
		Height       *int64          `json:"height"`
		File         *string         `json:"file"`
		OriginalName string          `json:"file_name"`
		FileSize     *int64          `json:"file_size"`
		MIMEType     string          `json:"mime_type"`
	}
	if json.Unmarshal(raw, &row) != nil || row.ID <= 0 {
		return 0, Observation{}, errors.New("invalid desktop message ID or fields")
	}
	date, err := strconv.ParseInt(row.Date, 10, 64)
	if err != nil {
		return 0, Observation{}, errors.New("invalid desktop date_unixtime")
	}
	value, err := desktopText(row.Text)
	if err != nil {
		return 0, Observation{}, err
	}
	o := Observation{Source: desktop, Date: date, Text: value}
	photo := row.Photo != nil || row.PhotoSize != nil
	file := row.File != nil || row.FileSize != nil || row.OriginalName != "" || row.MIMEType != ""
	if photo && file {
		return 0, Observation{}, errors.New("multiple primary attachments on a desktop message")
	}
	switch {
	case photo:
		o.Media = "photo"
		o.Attachment = &Attachment{Kind: o.Media, Path: desktopPath(row.Photo), Size: row.PhotoSize, Width: row.Width, Height: row.Height}
	case file:
		o.Media = "document"
		o.Attachment = &Attachment{Kind: o.Media, Path: desktopPath(row.File), Size: row.FileSize, OriginalName: row.OriginalName, MIMEType: row.MIMEType}
	}
	return row.ID, o, nil
}

func desktopText(raw json.RawMessage) (string, error) {
	var plain *string
	if json.Unmarshal(raw, &plain) == nil && plain != nil {
		return *plain, nil
	}
	var parts []json.RawMessage
	if json.Unmarshal(raw, &parts) != nil || parts == nil {
		return "", errors.New("desktop text must be a string or an array of text segments")
	}
	var value strings.Builder
	for _, part := range parts {
		var text *string
		if json.Unmarshal(part, &text) == nil && text != nil {
			value.WriteString(*text)
			continue
		}
		var entity struct {
			Text *string `json:"text"`
		}
		if json.Unmarshal(part, &entity) != nil || entity.Text == nil {
			return "", errors.New("invalid desktop text segment")
		}
		value.WriteString(*entity.Text)
	}
	return value.String(), nil
}

func desktopPath(path *string) string {
	if path == nil {
		return ""
	}
	switch *path {
	case "(File not included. Change data exporting settings to download.)",
		"(File exceeds maximum size. Change data exporting settings to download.)",
		"(File unavailable, please try again later.)":
		return ""
	default:
		return *path
	}
}

func readAttachment(root *os.Root, a *Attachment) ([]byte, error) {
	if a == nil {
		return nil, nil
	}
	for _, n := range []*int64{a.Size, a.Width, a.Height} {
		if n != nil && *n < 0 {
			return nil, errors.New("negative attachment size or dimension")
		}
	}
	if a.Path == "" {
		if a.Status == "" {
			a.Status = omitted
		}
		return nil, nil
	}
	// Export names are slash-separated on every platform. Reject Windows
	// volume and stream syntax even when importing on Unix.
	if !fs.ValidPath(a.Path) || a.Path == "." || strings.ContainsAny(a.Path, "\\:\x00") ||
		!filepath.IsLocal(filepath.FromSlash(a.Path)) {
		return nil, errors.New("invalid relative attachment path")
	}
	data, size, err := readRegular(root, filepath.FromSlash(a.Path), MaxAttachmentBytes, a.Size)
	if errors.Is(err, fs.ErrNotExist) {
		a.Status = missing
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read attachment (limit %d MiB): %w", MaxAttachmentBytes>>20, err)
	}
	a.Status, a.Size, a.SHA256 = stored, &size, digest(data)
	return data, nil
}

func readRegular(root *os.Root, name string, limit int64, expected *int64) ([]byte, int64, error) {
	// Check before opening to avoid blocking on a FIFO in a static export.
	info, err := root.Stat(name)
	if err != nil {
		return nil, 0, fileAccessError(err)
	}
	if !info.Mode().IsRegular() {
		return nil, 0, errors.New("expected a regular file")
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, 0, fileAccessError(err)
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		return nil, 0, fileAccessError(err)
	}
	if !info.Mode().IsRegular() {
		return nil, 0, errors.New("expected a regular file")
	}
	if info.Size() > limit {
		return nil, 0, errors.New("file exceeds size limit")
	}
	if expected != nil && info.Size() != *expected {
		return nil, 0, errors.New("attachment size mismatch")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, 0, fileAccessError(err)
	}
	size := int64(len(data))
	if size > limit {
		return nil, 0, errors.New("file exceeds size limit")
	}
	if size != info.Size() {
		return nil, 0, errors.New("file size changed during the read")
	}
	return data, size, nil
}

func fileAccessError(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return fs.ErrNotExist
	}
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err
	}
	return err
}
