package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/archivefetch"
)

func recoverFixture(t *testing.T) string {
	t.Helper()
	ctx := t.Context()
	dir := os.Getenv("TGSH_RECOVERY_FIXTURE_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	path := filepath.Join(dir, "archive.sqlite")
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	end := start + 86400
	scope := archivedb.CoverageOptions{ChannelID: 725, CoverageScope: archivedb.CoverageScope{Account: "example", OwnerID: 101}, Window: archivedb.Window{From: "2026-01-01", To: "2026-01-01", Timezone: "UTC"}}
	a, e := archivedb.BeginFetchAt(ctx, path, scope, time.Unix(end, 0))
	if e != nil {
		t.Fatal(e)
	}
	h, e := a.ChannelHistory(725, start, end, func() time.Time { return time.Unix(end+1, 0) })
	if e != nil {
		t.Fatal(e)
	}
	rows := []map[string]any{}
	for _, id := range []int64{12, 11} {
		data := []byte(fmt.Sprintf("bytes-%d", id))
		size := int64(len(data))
		name := fmt.Sprintf("%d.bin", id)
		media := fmt.Sprint(id + 100)
		o := archivedb.Observation{Date: start, Media: "document", Attachment: &archivedb.Attachment{Kind: "document", Status: "stored", OriginalName: "example.bin", MediaID: media, Size: &size}}
		if e = h.Observe(ctx, id, 0, o); e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(filepath.Join(dir, name), data, 0600); e != nil {
			t.Fatal(e)
		}
		hash := sha256.Sum256(data)
		h.Downloaded(id, fmt.Sprintf("%x", hash))
		rows = append(rows, map[string]any{"id": id, "date": start, "text": "", "media": "document", "original_name": "example.bin", "media_id": media, "size": size, "file": name})
	}
	raw, e := json.Marshal(map[string]any{"channel": "sample", "channel_id": 725, "from": "2026-01-01", "to": "2026-01-01", "timezone": "UTC", "messages": rows})
	if e != nil {
		t.Fatal(e)
	}
	input := filepath.Join(dir, "input.json")
	if e = os.WriteFile(input, raw, 0600); e != nil {
		t.Fatal(e)
	}
	hash := sha256.Sum256(raw)
	if _, e = h.Publish(ctx, input, fmt.Sprintf("%x", hash)); e != nil {
		t.Fatal(e)
	}
	return path
}

func TestArchiveRecover(t *testing.T) {
	for _, scenario := range []string{"missing", "damaged", "source_unavailable", "version_mismatch", "size_mismatch", "hash_mismatch", "rolled_back"} {
		t.Run(scenario, func(t *testing.T) {
			path := recoverFixture(t)
			db, e := sql.Open("sqlite", path)
			if e != nil {
				t.Fatal(e)
			}
			defer db.Close()
			hash := sha256.Sum256([]byte("bytes-12"))
			if scenario == "missing" {
				_, e = db.Exec(`PRAGMA foreign_keys=OFF; DELETE FROM blobs WHERE sha256=?`, fmt.Sprintf("%x", hash))
			} else {
				_, e = db.Exec(`UPDATE blobs SET data=? WHERE sha256=?`, []byte("damaged!"), fmt.Sprintf("%x", hash))
			}
			if e != nil {
				t.Fatal(e)
			}
			if scenario == "rolled_back" {
				if _, e = db.Exec(`CREATE TRIGGER stop_recovery BEFORE UPDATE ON blobs BEGIN SELECT RAISE(ABORT,'secret failure'); END`); e != nil {
					t.Fatal(e)
				}
			}
			api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
				switch in.(type) {
				case *tg.ContactsResolveUsernameRequest:
					*out.(*tg.ContactsResolvedPeer) = tg.ContactsResolvedPeer{Peer: &tg.PeerChannel{ChannelID: 725}, Chats: []tg.ChatClass{&tg.Channel{ID: 725, Username: "sample", Broadcast: true, AccessHash: 1}}}
				case *tg.ChannelsGetMessagesRequest:
					if scenario == "source_unavailable" {
						return errors.New("secret source")
					}
					msg := &tg.Message{ID: 12, PeerID: &tg.PeerChannel{ChannelID: 725}, Date: int(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Unix()), Media: &tg.MessageMediaDocument{Document: &tg.Document{ID: 112, AccessHash: 1, Size: 8, Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeFilename{FileName: "example.bin"}}}}}
					if scenario == "version_mismatch" {
						msg.EditDate = 1
					}
					out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{Messages: []tg.MessageClass{msg}}
				case *tg.UploadGetFileRequest:
					data := []byte("bytes-12")
					if scenario == "size_mismatch" {
						data = []byte("short")
					}
					if scenario == "hash_mismatch" {
						data = []byte("badbytes")
					}
					out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: data}
				default:
					t.Fatalf("unexpected %T", in)
				}
				return nil
			}))
			old := archiveRecover
			defer func() { archiveRecover = old }()
			archiveRecover = func(ctx context.Context, opts archivefetch.BackfillOptions, _ io.Writer) (*archivefetch.RecoveryResult, error) {
				return archivefetch.RecoverWithSession(ctx, opts, func(ctx context.Context, read func(context.Context, *tg.Client, int64) error) error {
					return read(ctx, api, 101)
				})
			}
			args := []string{"archive", "recover", "--db", path, "--account", "example", "--expect-owner", "101", "--channel", "@sample", "--channel-id", "725", "--message", "11", "--message", "12"}
			var out, diag bytes.Buffer
			code, err := run(t.Context(), args, &out, &diag)
			if scenario == "missing" {
				t.Logf("offline CLI JSON: %s", out.String())
			}
			var report archivefetch.RecoveryResult
			if e = json.Unmarshal(out.Bytes(), &report); e != nil {
				t.Fatalf("JSON %s: %v", out.String(), e)
			}
			if len(report.Results) != 2 || report.Results[0].Reason != "already_restored" || report.Results[0].Action != "none" {
				t.Fatalf("%+v", report)
			}
			f := report.Results[1]
			want := scenario
			if scenario == "missing" || scenario == "damaged" {
				want = "restored"
			}
			if f.Reason != want {
				t.Fatalf("%+v err=%v", f, err)
			}
			if strings.Contains(out.String(), "secret") || strings.Contains(out.String(), path) || strings.Contains(out.String(), "bytes-12") {
				t.Fatal(out.String())
			}
			if want == "restored" {
				if code != 0 || err != nil || f.After.State != "verified" {
					t.Fatalf("%+v %d %v", f, code, err)
				}
				out.Reset()
				code, err = run(t.Context(), args, &out, &diag)
				if code != 0 || err != nil || !strings.Contains(out.String(), "already_restored") {
					t.Fatalf("repeat %s %v", out.String(), err)
				}
			} else if code == 0 || err == nil || f.Before.State != f.After.State {
				t.Fatalf("%+v %d %v", f, code, err)
			}
		})
	}
}

func TestArchiveRecoverManualFixture(t *testing.T) {
	if os.Getenv("TGSH_RECOVERY_FIXTURE_DIR") == "" {
		t.Skip("manual fixture only")
	}
	recoverFixture(t)
}
