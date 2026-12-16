package archivefetch

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

var fileExtension = regexp.MustCompile(`^\.[A-Za-z0-9]{1,12}$`)

func stageMessage(ctx context.Context, api *tg.Client, dir string, msg *tg.Message, history *archivedb.ChannelHistory, types ...string) (exportMessage, error) {
	o, location := messageMedia(msg)
	if history != nil {
		if err := history.Observe(ctx, int64(msg.ID), int64(msg.EditDate), o); err != nil {
			return exportMessage{}, err
		}
	}
	row := exportMessage{ID: msg.ID, Date: msg.Date, Text: msg.Message, Media: o.Media, GroupedID: o.GroupedID}
	a := o.Attachment
	if a == nil {
		return row, nil
	}
	row.OriginalName, row.Size = a.OriginalName, a.Size
	row.MediaID, row.Rendition, row.UnsupportedType = a.MediaID, a.Rendition, a.UnsupportedType
	// Preserve the observed metadata even when the caller did not
	// authorize this download. Publication records it as omitted.
	if len(types) > 0 && !slices.Contains(types, a.Kind) {
		return row, nil
	}
	if location == nil {
		if a.Status == "missing" {
			row.FileStatus = a.Status
		}
		return row, nil
	}
	if *a.Size > archivedb.MaxAttachmentBytes {
		return row, errors.New("attachment exceeds 64 MiB")
	}
	row.File = attachmentPath(msg.ID, a.OriginalName)
	path := filepath.Join(dir, row.File)
	hash := sha256.New()
	if err := stageAttachment(ctx, api, path, location, *a.Size, hash); err != nil {
		if !tgerr.Is(err, "FILE_REFERENCE_EXPIRED") {
			return row, err
		}
		if err := os.Remove(path); err != nil {
			return row, err
		}
		row.File, row.FileStatus = "", "missing"
	} else if history != nil {
		history.Downloaded(int64(msg.ID), fmt.Sprintf("%x", hash.Sum(nil)))
	}
	return row, nil
}

func messageMedia(msg *tg.Message) (archivedb.Observation, tg.InputFileLocationClass) {
	o := archivedb.Observation{Date: int64(msg.Date), Text: msg.Message}
	if msg.GroupedID != 0 {
		o.GroupedID = strconv.FormatInt(msg.GroupedID, 10)
	}
	a := &archivedb.Attachment{Status: "missing"}
	var location tg.InputFileLocationClass
	switch media := msg.Media.(type) {
	case nil, *tg.MessageMediaEmpty:
		return o, nil
	case *tg.MessageMediaWebPage:
		o.Media = "webpage"
		return o, nil
	case *tg.MessageMediaPhoto:
		if media == nil || media.LivePhoto || media.Video != nil || media.TTLSeconds != 0 {
			break
		}
		a.Kind = "photo"
		if empty, ok := media.Photo.(*tg.PhotoEmpty); ok && empty != nil && empty.ID != 0 {
			a.MediaID = strconv.FormatInt(empty.ID, 10)
		}
		photo, ok := media.Photo.(*tg.Photo)
		if !ok || photo == nil || photo.ID == 0 {
			break
		}
		a.MediaID, a.OriginalName = strconv.FormatInt(photo.ID, 10), fmt.Sprintf("photo_%d.jpg", photo.ID)
		thumb, size := largestPhoto(photo.Sizes)
		if thumb == "" || size <= 0 {
			break
		}
		a.Rendition, a.Size = thumb, &size
		if photo.AccessHash != 0 {
			location = &tg.InputPhotoFileLocation{
				ID: photo.ID, AccessHash: photo.AccessHash, FileReference: photo.FileReference, ThumbSize: thumb,
			}
		}
	case *tg.MessageMediaDocument:
		if media == nil || media.TTLSeconds != 0 {
			break
		}
		a.Kind = "document"
		if empty, ok := media.Document.(*tg.DocumentEmpty); ok && empty != nil && empty.ID != 0 {
			a.MediaID = strconv.FormatInt(empty.ID, 10)
		}
		doc, ok := media.Document.(*tg.Document)
		if !ok || doc == nil || doc.ID == 0 || doc.Size < 0 {
			break
		}
		a.MediaID, a.OriginalName, a.Size = strconv.FormatInt(doc.ID, 10), documentName(doc), &doc.Size
		if doc.AccessHash != 0 {
			location = doc.AsInputDocumentFileLocation("")
		}
	}
	if a.Kind == "" {
		a.Kind, a.Status, a.UnsupportedType = "unsupported", "unsupported", msg.Media.TypeName()
	} else if location != nil {
		a.Status = ""
	}
	o.Media, o.Attachment = a.Kind, a
	return o, location
}

func attachmentPath(message int, name string) string {
	ext := filepath.Ext(name)
	if !fileExtension.MatchString(ext) {
		ext = ".bin"
	}
	return strconv.Itoa(message) + ext
}

func documentName(doc *tg.Document) string {
	for _, attr := range doc.Attributes {
		if name, ok := attr.(*tg.DocumentAttributeFilename); ok && name != nil && name.FileName != "" {
			return name.FileName
		}
	}
	return fmt.Sprintf("document_%d", doc.ID)
}

func largestPhoto(sizes []tg.PhotoSizeClass) (string, int64) {
	var thumb string
	var area, size int64
	for _, entry := range sizes {
		var kind string
		var width, height, bytes int
		switch entry := entry.(type) {
		case *tg.PhotoSize:
			if entry == nil {
				continue
			}
			kind, width, height, bytes = entry.Type, entry.W, entry.H, entry.Size
		case *tg.PhotoSizeProgressive:
			if entry == nil {
				continue
			}
			kind, width, height = entry.Type, entry.W, entry.H
			// The greatest prefix is the full progressive JPEG.
			for _, prefix := range entry.Sizes {
				bytes = max(bytes, prefix)
			}
		default:
			continue
		}
		if candidate := int64(width) * int64(height); kind != "" && bytes > 0 && width > 0 && height > 0 && candidate > area {
			thumb, area, size = kind, candidate, int64(bytes)
		}
	}
	return thumb, size
}

func stageAttachment(ctx context.Context, api *tg.Client, path string, location tg.InputFileLocationClass, expected int64, hash io.Writer) (err error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	return downloadAttachment(ctx, api, io.MultiWriter(file, hash), location, expected)
}

func downloadAttachment(ctx context.Context, api *tg.Client, out io.Writer, location tg.InputFileLocationClass, expected int64) error {
	// The advertised size was already checked against the archive limit.
	w := &limitWriter{w: out, remaining: expected, tooLarge: "downloaded attachment exceeds its advertised size"}
	if err := download(ctx, api, location, w); err != nil {
		return err
	}
	if w.remaining != 0 {
		return errors.New("downloaded attachment is shorter than its advertised size")
	}
	return nil
}

const filePartSize = 512 << 10

func download(ctx context.Context, api *tg.Client, location tg.InputFileLocationClass, out *limitWriter) error {
	// Aligned parts fit in a single 1 MiB Telegram file window. Stop
	// at the advertised size, even if the last chunk filled the window.
	for offset := int64(0); out.remaining > 0 && ctx.Err() == nil; offset += filePartSize {
		result, err := api.UploadGetFile(ctx, &tg.UploadGetFileRequest{Location: location, Offset: offset, Limit: filePartSize})
		if err != nil {
			return fmt.Errorf("upload.getFile: %w", err)
		}
		chunk, ok := result.(*tg.UploadFile)
		if !ok || chunk == nil || len(chunk.Bytes) > filePartSize {
			return errors.New("unexpected upload.getFile response")
		}
		n, err := out.Write(chunk.Bytes)
		if err != nil {
			return err
		}
		if n != len(chunk.Bytes) {
			return io.ErrShortWrite
		}
		if n < filePartSize {
			return ctx.Err()
		}
	}
	return ctx.Err()
}
