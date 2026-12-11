package archivefetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"

	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

var fileExtension = regexp.MustCompile(`^\.[A-Za-z0-9]{1,12}$`)

func stageMessage(ctx context.Context, api *tg.Client, dir string, msg *tg.Message) (exportMessage, error) {
	row := exportMessage{ID: msg.ID, Date: msg.Date, Text: msg.Message}
	var location tg.InputFileLocationClass
	var expected int64
	switch media := msg.Media.(type) {
	case nil, *tg.MessageMediaEmpty:
		return row, nil
	case *tg.MessageMediaWebPage:
		row.Media = "webpage"
		return row, nil
	case *tg.MessageMediaPhoto:
		if media == nil || media.LivePhoto || media.Video != nil || media.TTLSeconds != 0 {
			return row, errors.New("unsupported photo media in channel history")
		}
		photo, ok := media.Photo.(*tg.Photo)
		if !ok || photo == nil || photo.ID == 0 || photo.AccessHash == 0 {
			return row, errors.New("photo media has no downloadable photo")
		}
		thumb, size := largestPhoto(photo.Sizes)
		if thumb == "" || size <= 0 {
			return row, errors.New("photo media has no downloadable size")
		}
		location = &tg.InputPhotoFileLocation{
			ID: photo.ID, AccessHash: photo.AccessHash, FileReference: photo.FileReference, ThumbSize: thumb,
		}
		expected = size
		row.Media, row.OriginalName = "photo", fmt.Sprintf("photo_%d.jpg", photo.ID)
	case *tg.MessageMediaDocument:
		if media == nil || media.TTLSeconds != 0 {
			return row, errors.New("unsupported document media in channel history")
		}
		doc, ok := media.Document.(*tg.Document)
		if !ok || doc == nil || doc.ID == 0 || doc.AccessHash == 0 || doc.Size < 0 {
			return row, errors.New("document media has no valid downloadable document")
		}
		location, expected = doc.AsInputDocumentFileLocation(""), doc.Size
		row.Media, row.OriginalName = "document", documentName(doc)
	default:
		return row, fmt.Errorf("unsupported media in channel history (%T)", media)
	}

	if expected > archivedb.MaxAttachmentBytes {
		return row, errors.New("attachment exceeds 64 MiB")
	}
	ext := filepath.Ext(row.OriginalName)
	if !fileExtension.MatchString(ext) {
		ext = ".bin"
	}
	row.File = strconv.Itoa(msg.ID) + ext
	if err := stageAttachment(ctx, api, filepath.Join(dir, row.File), location, expected); err != nil {
		return row, err
	}
	row.Size = &expected
	return row, nil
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
				return "", 0
			}
			kind, width, height, bytes = entry.Type, entry.W, entry.H, entry.Size
		case *tg.PhotoSizeProgressive:
			if entry == nil {
				return "", 0
			}
			kind, width, height = entry.Type, entry.W, entry.H
			// The greatest prefix is the full progressive JPEG.
			for _, prefix := range entry.Sizes {
				bytes = max(bytes, prefix)
			}
		default:
			continue
		}
		if candidate := int64(width) * int64(height); width > 0 && height > 0 && candidate > area {
			thumb, area, size = kind, candidate, int64(bytes)
		}
	}
	return thumb, size
}

func stageAttachment(ctx context.Context, api *tg.Client, path string, location tg.InputFileLocationClass, expected int64) (err error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	// The advertised size was already checked against the archive limit.
	w := &limitWriter{w: file, remaining: expected, tooLarge: "downloaded attachment exceeds its advertised size"}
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
