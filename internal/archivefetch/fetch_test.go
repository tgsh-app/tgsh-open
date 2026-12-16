package archivefetch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

const sampleDayStart = 1767225600

func TestPublicFetchOwnerMismatchLeavesNoLocalWrites(t *testing.T) {
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	t.Setenv("TMP", temp)
	opts := Options{
		DB: filepath.Join(temp, "archive.sqlite"), Account: "example", ExpectedOwner: "101",
		Channel: "sample", From: "2026-01-01", To: "2026-01-01", Timezone: "UTC",
	}
	_, err := fetch(t.Context(), opts, func(ctx context.Context, read func(context.Context, *tg.Client, int64) error) error {
		if entries, err := os.ReadDir(temp); err != nil || len(entries) != 0 {
			t.Fatalf("local writes before owner check: %v, %v", entries, err)
		}
		return read(ctx, nil, 202)
	})
	if !errors.Is(err, gotdconfig.ErrOwnerMismatch) {
		t.Fatalf("fetch = %v, want owner mismatch", err)
	}
	if entries, err := os.ReadDir(temp); err != nil || len(entries) != 0 {
		t.Fatalf("local writes after owner mismatch: %v, %v", entries, err)
	}
}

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
	var cancelRead context.CancelFunc
	scope := archivedb.CoverageOptions{ChannelID: channelID,
		CoverageScope: archivedb.CoverageScope{Account: opts.Account, OwnerID: 101},
		Window:        archivedb.Window{From: opts.From, To: opts.To, Timezone: opts.Timezone}}
	plan := func() archivedb.PlanOptions {
		return archivedb.PlanOptions{CoverageOptions: scope, Mode: "strict", AsOf: time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC), Types: []string{"photo", "document"}}
	}
	api := tg.NewClient(telegram.InvokeFunc(func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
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
				msg.Message = "archived body"
				if scenario == "cancel history" {
					msg.ID, msg.Message = 20, "unpublished body"
				}
				doc := &tg.Document{ID: 1, AccessHash: 2, Size: int64(len(payload)),
					Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeFilename{FileName: "../paper.pdf"}}}
				msg.Media = &tg.MessageMediaDocument{Document: doc}
				if scenario == "oversized attachment" {
					doc.Size = archivedb.MaxAttachmentBytes + 1
				}
				page.Messages = []tg.MessageClass{msg}
			case 2:
				if scenario == "page failure" {
					return failed
				}
				if scenario == "cancel history" {
					report, err := archivedb.Coverage(t.Context(), db, scope)
					if err != nil || len(report.Unfinished) != 1 || report.Unfinished[0].Outcome != "running" ||
						report.Days[0].Status != "confirmed" {
						t.Fatalf("report during history read: %+v, %v", report, err)
					}
					cancelRead()
					return ctx.Err()
				}
			default:
				t.Fatalf("unexpected history page %d", historyCalls)
			}
			out.(*tg.MessagesMessagesBox).Messages = page
		case *tg.UploadGetFileRequest:
			fileCalls++
			if scenario == "page failure" {
				conn, err := sql.Open("sqlite", db)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				var pending int
				err = conn.QueryRow(`SELECT count(*) FROM channel_items i JOIN coverage_observations c ON i.pass_id=c.id
					WHERE c.outcome='running' AND i.kind='document' AND i.message_id=10 AND i.media_id='1'
					AND i.digest IS NULL AND i.feed_token IS NULL AND i.expected_size=4`).Scan(&pending)
				if err != nil || pending != 1 {
					t.Fatalf("before download: %d expectations, %v", pending, err)
				}
				if p := archivedb.PlanHistory(ctx, db, plan()); p.Details == nil || p.Files[1].ExpectedKnown || p.Files[1].Missing != 0 || p.Decision == "satisfied" {
					t.Fatal(p)
				}
			}
			loc, ok := req.Location.(*tg.InputDocumentFileLocation)
			if !ok || loc.ID != 1 || loc.ThumbSize != "" || req.Offset != 0 || req.CDNSupported {
				t.Fatalf("unexpected test download request: %v", req)
			}
			switch scenario {
			case "short attachment":
				out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: payload[:2]}
			case "cancel history":
				out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: []byte{9, 8, 7, 6}}
			default:
				out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: payload}
			}
		default:
			t.Fatalf("unexpected RPC %T", req)
		}
		return nil
	}))
	run := func(ctx context.Context, read func(context.Context, *tg.Client, int64) error) error {
		historyCalls, fileCalls = 0, 0
		if scenario == "no callback" {
			return nil
		}
		if err := read(ctx, api, scope.OwnerID); err != nil {
			return err
		}
		if scenario == "late failure" {
			// A fully staged export still needs confirmed network completion.
			return failed
		}
		if scenario == "missing staged file" || scenario == "swapped bytes" || scenario == "replaced export" {
			dirs, err := os.ReadDir(temp)
			if err != nil || len(dirs) != 1 {
				t.Fatalf("unexpected stage directories: %v %v", dirs, err)
			}
			dir := filepath.Join(temp, dirs[0].Name())
			if scenario == "swapped bytes" {
				return os.WriteFile(filepath.Join(dir, "10.pdf"), []byte("fake"), 0600)
			}
			if scenario == "replaced export" {
				return os.WriteFile(filepath.Join(dir, "export.json"), []byte(`{"channel":"sample","channel_id":725,"from":"2026-01-01","to":"2026-01-01","timezone":"UTC","messages":[]}`), 0600)
			}
			return os.Remove(filepath.Join(dir, "10.pdf"))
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
	checkCounts := func(t *testing.T, wantMessages, wantBlobs int) {
		t.Helper()
		conn, err := sql.Open("sqlite", db)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		var messages, blobs int
		err = conn.QueryRow(`SELECT (SELECT count(*) FROM message_observations), (SELECT count(*) FROM blobs)`).
			Scan(&messages, &blobs)
		if err != nil || messages != wantMessages || blobs != wantBlobs {
			t.Fatalf("archive contains %d observations and %d blobs: %v", messages, blobs, err)
		}
	}

	failedAttempts := 0
	for _, test := range []struct {
		name, wantError string
		fileCalls       int
	}{
		{"no callback", "before the archive fetch completed", 0},
		{"non-broadcast peer", "broadcast channel", 0},
		{"page failure", "synthetic connection failure", 1},
		{"late failure", "synthetic connection failure", 1},
		{"missing staged file", "staged attachment is unavailable", 1},
		{"swapped bytes", "differs from channel history", 1},
		{"replaced export", "differs from completed history", 1},
		{"short attachment", "shorter than its advertised size", 1},
		{"oversized attachment", "exceeds 64 MiB", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			scenario = test.name
			_, err := fetch(t.Context(), opts, run)
			if err == nil || !strings.Contains(err.Error(), test.wantError) || fileCalls != test.fileCalls {
				t.Fatalf("fetch failed with %v and %d file calls, want %q and %d", err, fileCalls, test.wantError, test.fileCalls)
			}
			if scenario == "no callback" || scenario == "non-broadcast peer" {
				if _, err := os.Stat(db); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("archive exists before target verification: %v", err)
				}
			} else {
				failedAttempts++
				report, err := archivedb.Coverage(t.Context(), db, scope)
				if err != nil || len(report.Interrupted) != failedAttempts ||
					report.Interrupted[failedAttempts-1].Outcome != "failed" ||
					len(report.Unfinished) != 0 || report.Days[0].Status != "need_check" {
					t.Fatalf("failed fetch coverage: %+v, %v", report, err)
				}
				checkCounts(t, 0, 0)
				if p := archivedb.PlanHistory(t.Context(), db, plan()); p.Details == nil || p.Files[1].ExpectedKnown || p.Files[1].Verified != 0 || p.Decision == "satisfied" {
					t.Fatal(p)
				}
			}
			checkCleanup(t)
		})
	}

	scenario = "empty history"
	if result, err := fetch(t.Context(), opts, run); err != nil || result.ChannelID != channelID ||
		result.Messages != 0 || historyCalls != 1 || fileCalls != 0 {
		t.Fatalf("empty fetch: %+v %v", result, err)
	}
	report, err := archivedb.Coverage(t.Context(), db, scope)
	if err != nil || len(report.Observations) != 1 || report.Observations[0].Outcome != "empty" ||
		report.Days[0].Status != "confirmed" {
		t.Fatalf("empty fetch coverage: %+v, %v", report, err)
	}
	checkCounts(t, 0, 0)

	if p := archivedb.PlanHistory(t.Context(), db, plan()); p.Decision != "satisfied" || !p.Files[1].ExpectedKnown || p.Files[1].Verified != 0 {
		t.Fatal(p)
	}
	scenario = "complete"
	for range 2 {
		res, err := fetch(t.Context(), opts, run)
		if err != nil || res.Messages != 1 || res.StoredFiles != 1 || res.MissingFiles != 0 || res.OmittedFiles != 0 {
			t.Fatalf("complete fetch: %+v %v", res, err)
		}
		checkCleanup(t)
	}
	if p := archivedb.PlanHistory(t.Context(), db, plan()); p.Decision != "satisfied" || !p.Files[0].ExpectedKnown || !p.Files[1].ExpectedKnown || p.Files[1].Verified != 1 {
		t.Fatal(p)
	}
	view, err := archivedb.Show(t.Context(), db, channelID)
	if err != nil || len(view.Messages) != 1 || len(view.ChannelSources) != 1 || view.ChannelSources[0].Name != "sample" {
		t.Fatalf("unexpected archive view: %+v %v", view, err)
	}
	msg := view.Messages[0]
	if msg.Text != "archived body" || len(msg.Observations) != 1 || msg.Attachment == nil || msg.Attachment.Path != "10.pdf" ||
		msg.Attachment.OriginalName != "../paper.pdf" || msg.Attachment.SHA256 != fmt.Sprintf("%x", sha256.Sum256(payload)) {
		t.Fatalf("unexpected message after replay: %+v", msg)
	}
	var extracted bytes.Buffer
	if err := archivedb.Extract(t.Context(), db, channelID, msg.ID, &extracted); err != nil || !bytes.Equal(extracted.Bytes(), payload) {
		t.Fatalf("offline extract: %x %v", extracted.Bytes(), err)
	}

	scenario = "cancel history"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cancelRead = cancel
	if _, err := fetch(ctx, opts, run); !errors.Is(err, context.Canceled) || historyCalls != 2 || fileCalls != 1 {
		t.Fatalf("cancelled fetch: %v (%d history, %d files)", err, historyCalls, fileCalls)
	}
	checkCleanup(t)
	report, err = archivedb.Coverage(t.Context(), db, scope)
	if err != nil || len(report.Interrupted) != failedAttempts+1 || len(report.Unfinished) != 0 ||
		len(report.Observations) != 3 || len(report.Scopes) != 1 ||
		len(report.Scopes[0].ConfirmedIntervals) != 1 || report.Days[0].Status != "confirmed" {
		t.Fatalf("coverage after cancellation: %+v, %v", report, err)
	}
	cancelled := 0
	for _, o := range report.Interrupted {
		if o.Outcome == "cancelled" {
			cancelled++
		}
	}
	if cancelled != 1 {
		t.Fatalf("cancelled attempts = %d, want 1", cancelled)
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
	checkCounts(t, 1, 1)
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
		&tg.PhotoSize{Type: "z", W: 600, H: 600},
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
	row, err := stageMessage(t.Context(), api, dir, msg, nil)
	if err != nil || row.File != "72.jpg" || row.OriginalName != "photo_81.jpg" || row.Media != "photo" {
		t.Fatalf("staged photo: %+v, %v", row, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, row.File))
	if err != nil || !bytes.Equal(data, payload) {
		t.Fatalf("staged photo bytes = %x: %v", data, err)
	}
}
