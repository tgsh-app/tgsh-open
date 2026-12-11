package archivefetch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

const sampleDayStart = 1767225600

func TestFetchPublication(t *testing.T) {
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	t.Setenv("TMP", temp)
	db := filepath.Join(t.TempDir(), "archive.sqlite")
	opts := Options{DB: db, Account: "default", Channel: "@sample", From: "2026-01-01", To: "2026-01-01", Timezone: "UTC"}
	payload := []byte{0, 1, 2, 255}
	failed := errors.New("synthetic connection failure")
	var historyCalls, fileCalls int
	var scenario string
	api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		switch req := in.(type) {
		case *tg.ContactsResolveUsernameRequest:
			if req.Username != "sample" {
				t.Fatalf("unexpected username %q", req.Username)
			}
			channel := &tg.Channel{ID: channelID, Username: "Sample", Broadcast: true, AccessHash: 1}
			if scenario == "non-broadcast peer" {
				channel.Broadcast, channel.Megagroup = false, true
			}
			*out.(*tg.ContactsResolvedPeer) = tg.ContactsResolvedPeer{
				Peer: &tg.PeerChannel{ChannelID: channelID}, Chats: []tg.ChatClass{channel},
			}
		case *tg.MessagesGetHistoryRequest:
			historyCalls++
			page := &tg.MessagesChannelMessages{}
			switch historyCalls {
			case 1:
				if scenario == "empty history" {
					break
				}
				msg := post(10, sampleDayStart)
				doc := &tg.Document{ID: 1, AccessHash: 2, Size: int64(len(payload)),
					Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeFilename{FileName: "../paper.pdf"}}}
				msg.Media = &tg.MessageMediaDocument{Document: doc}
				switch scenario {
				case "oversized attachment":
					doc.Size = archivedb.MaxAttachmentBytes + 1
				case "unsupported media":
					msg.Media = &tg.MessageMediaContact{}
				}
				page.Messages = []tg.MessageClass{msg}
			case 2:
				if scenario == "page failure" {
					return failed
				}
			default:
				t.Fatalf("unexpected history page %d", historyCalls)
			}
			out.(*tg.MessagesMessagesBox).Messages = page
		case *tg.UploadGetFileRequest:
			fileCalls++
			loc, ok := req.Location.(*tg.InputDocumentFileLocation)
			if !ok || loc.ID != 1 || loc.ThumbSize != "" || req.Offset != 0 || req.CDNSupported {
				t.Fatalf("unexpected test download request: %v", req)
			}
			switch scenario {
			case "expired attachment":
				return tgerr.New(400, "FILE_REFERENCE_EXPIRED")
			case "short attachment":
				out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: payload[:2]}
			default:
				out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: payload}
			}
		default:
			t.Fatalf("unexpected RPC %T", req)
		}
		return nil
	}))
	run := func(ctx context.Context, read func(context.Context, *tg.Client) error) error {
		historyCalls, fileCalls = 0, 0
		if scenario == "no callback" {
			return nil
		}
		if err := read(ctx, api); err != nil {
			return err
		}
		if scenario == "late failure" {
			// A fully staged export still needs confirmed network completion.
			return failed
		}
		if scenario == "missing staged file" {
			dirs, err := os.ReadDir(temp)
			if err != nil || len(dirs) != 1 {
				t.Fatalf("unexpected stage directories: %v %v", dirs, err)
			}
			return os.Remove(filepath.Join(temp, dirs[0].Name(), "10.pdf"))
		}
		return nil
	}
	checkCleanup := func(t *testing.T) {
		t.Helper()
		dirs, err := os.ReadDir(temp)
		if err != nil || len(dirs) != 0 {
			t.Fatalf("staging files left behind: %v %v", dirs, err)
		}
	}

	for _, test := range []struct {
		name, wantError string
		fileCalls       int
	}{
		{"no callback", "before the archive fetch completed", 0},
		{"non-broadcast peer", "broadcast channel", 0},
		{"page failure", "synthetic connection failure", 1},
		{"late failure", "synthetic connection failure", 1},
		{"missing staged file", "staged attachment is unavailable", 1},
		{"short attachment", "shorter than its advertised size", 1},
		{"expired attachment", "FILE_REFERENCE_EXPIRED", 1},
		{"oversized attachment", "exceeds 64 MiB", 0},
		{"unsupported media", "unsupported media", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			scenario = test.name
			_, err := fetch(t.Context(), opts, run)
			if err == nil || !strings.Contains(err.Error(), test.wantError) || fileCalls != test.fileCalls {
				t.Fatalf("fetch failed with %v and %d file calls, want %q and %d", err, fileCalls, test.wantError, test.fileCalls)
			}
			if _, err := os.Stat(db); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("archive exists after failed fetch: %v", err)
			}
			checkCleanup(t)
		})
	}

	scenario = "complete"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err := fetch(ctx, opts, func(ctx context.Context, read func(context.Context, *tg.Client) error) error {
		err := run(ctx, read)
		cancel()
		return err
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("fetch after cancellation: %v", err)
	}
	if _, err := os.Stat(db); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("archive exists after cancellation: %v", err)
	}
	checkCleanup(t)

	scenario = "empty history"
	if result, err := fetch(t.Context(), opts, run); err != nil || result.ChannelID != channelID ||
		result.Messages != 0 || historyCalls != 1 || fileCalls != 0 {
		t.Fatalf("empty fetch: %+v %v", result, err)
	}

	scenario = "complete"
	for range 2 {
		res, err := fetch(t.Context(), opts, run)
		if err != nil || res.Messages != 1 || res.StoredFiles != 1 || res.MissingFiles != 0 || res.OmittedFiles != 0 {
			t.Fatalf("complete fetch: %+v %v", res, err)
		}
		checkCleanup(t)
	}
	view, err := archivedb.Show(t.Context(), db, channelID)
	if err != nil || len(view.Messages) != 1 || len(view.ChannelSources) != 1 || view.ChannelSources[0].Name != "sample" {
		t.Fatalf("unexpected archive view: %+v %v", view, err)
	}
	msg := view.Messages[0]
	if msg.Text != "" || len(msg.Observations) != 1 || msg.Attachment == nil || msg.Attachment.Path != "10.pdf" ||
		msg.Attachment.OriginalName != "../paper.pdf" || msg.Attachment.SHA256 != fmt.Sprintf("%x", sha256.Sum256(payload)) {
		t.Fatalf("unexpected message after replay: %+v", msg)
	}
	var extracted bytes.Buffer
	if err := archivedb.Extract(t.Context(), db, channelID, msg.ID, &extracted); err != nil || !bytes.Equal(extracted.Bytes(), payload) {
		t.Fatalf("offline extract: %x %v", extracted.Bytes(), err)
	}

	scenario = "missing staged file"
	if _, err := fetch(t.Context(), opts, run); err == nil {
		t.Fatal("published incomplete export to an existing archive")
	}
	checkCleanup(t)
	after, err := archivedb.Show(t.Context(), db, channelID)
	if err != nil || !reflect.DeepEqual(view, after) {
		t.Fatalf("failed fetch changed the existing archive: %+v %v", after, err)
	}
}

func TestDownloadCapChecksActualBytes(t *testing.T) {
	var file bytes.Buffer
	writer := &limitWriter{w: &file, remaining: 3, tooLarge: "over cap"}
	calls := 0
	api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, _ bin.Encoder, out bin.Decoder) error {
		calls++
		out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: []byte{1, 2, 3, 4}}
		return nil
	}))
	err := download(t.Context(), api, &tg.InputDocumentFileLocation{}, writer)
	if err == nil || err.Error() != "over cap" || calls != 1 || file.Len() != 0 {
		t.Fatalf("oversized download: calls=%d, wrote=%d, error=%v", calls, file.Len(), err)
	}
}

func TestDownloadStopsAtKnownSize(t *testing.T) {
	writer := &limitWriter{w: io.Discard, remaining: filePartSize}
	calls := 0
	api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		req := in.(*tg.UploadGetFileRequest)
		calls++
		if req.Offset != 0 || req.Limit != filePartSize {
			t.Fatalf("unexpected request after the last file chunk: %+v", req)
		}
		out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: make([]byte, filePartSize)}
		return nil
	}))
	err := download(t.Context(), api, &tg.InputDocumentFileLocation{}, writer)
	if err != nil || calls != 1 || writer.remaining != 0 {
		t.Fatalf("download: calls=%d, remaining=%d, error=%v", calls, writer.remaining, err)
	}
}

func TestLargestPhoto(t *testing.T) {
	thumb, size := largestPhoto([]tg.PhotoSizeClass{
		&tg.PhotoSize{Type: "m", W: 250, H: 250, Size: 512},
		&tg.PhotoSizeProgressive{Type: "x", W: 500, H: 500, Sizes: []int{1024, 4096}},
		&tg.PhotoStrippedSize{Type: "i"},
		&tg.PhotoSize{Type: "s", W: 100, H: 100, Size: 256},
	})
	if thumb != "x" || size != 4096 {
		t.Fatalf("photo size = (%q, %d)", thumb, size)
	}
}

func TestStagePhoto(t *testing.T) {
	ref, payload := []byte{1, 2}, []byte{0, 1, 2}
	api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		req := in.(*tg.UploadGetFileRequest)
		loc, ok := req.Location.(*tg.InputPhotoFileLocation)
		if !ok || loc.ID != 81 || loc.AccessHash != 13 || loc.ThumbSize != "x" || !bytes.Equal(ref, loc.FileReference) {
			t.Fatalf("unexpected photo location: %+v", loc)
		}
		out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: payload}
		return nil
	}))
	msg := post(72, sampleDayStart)
	msg.Media = &tg.MessageMediaPhoto{Photo: &tg.Photo{ID: 81, AccessHash: 13, FileReference: ref,
		Sizes: []tg.PhotoSizeClass{&tg.PhotoSize{Type: "x", W: 250, H: 250, Size: len(payload)}},
	}}
	dir := t.TempDir()
	row, err := stageMessage(t.Context(), api, dir, msg)
	if err != nil || row.File != "72.jpg" || row.OriginalName != "photo_81.jpg" || row.Media != "photo" {
		t.Fatalf("staged photo: %+v, %v", row, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, row.File))
	if err != nil || !bytes.Equal(data, payload) {
		t.Fatalf("staged photo bytes = %x: %v", data, err)
	}
}
