package archivefetch

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

func TestRestoreViaBackfill(t *testing.T) {
	for _, scenario := range []string{"missing", "damaged", "source_unavailable", "version_mismatch", "size_mismatch", "hash_mismatch"} {
		t.Run(scenario, func(t *testing.T) {
			original := []byte("original")
			calls := 0
			fetching := true
			opts := BackfillOptions{Options: Options{DB: filepath.Join(t.TempDir(), "archive.sqlite"), Account: "example", ExpectedOwner: "101", Channel: "@sample", From: "2026-01-01", To: "2026-01-01", Timezone: "UTC", clock: func() time.Time { return time.Unix(sampleDayStart+86400, 0) }}, ChannelID: channelID, MessageIDs: []int64{12}}
			api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
				switch req := in.(type) {
				case *tg.ContactsResolveUsernameRequest:
					resolveBackfillFixture(out, channelID)
				case *tg.MessagesGetHistoryRequest:
					out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{Messages: []tg.MessageClass{backfillFixtureDocument(12, 112, int64(len(original)), "ref"), post(11, sampleDayStart-1)}}
				case *tg.ChannelsGetMessagesRequest:
					checkBackfillRequest(t, req)
					if scenario == "source_unavailable" {
						return errors.New("offline")
					}
					msg := backfillFixtureDocument(12, 112, int64(len(original)), "ref")
					if scenario == "version_mismatch" {
						msg.EditDate++
					}
					out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{Messages: []tg.MessageClass{msg}}
				case *tg.UploadGetFileRequest:
					calls++
					data := original
					if !fetching && scenario == "size_mismatch" {
						data = []byte("short")
					}
					if !fetching && scenario == "hash_mismatch" {
						data = []byte("badbytes")
					}
					out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: data}
				default:
					t.Fatalf("unexpected RPC %T", in)
				}
				return nil
			}))
			run := backfillFixtureSession(api, 101)
			if _, err := fetch(t.Context(), opts.Options, run); err != nil {
				t.Fatal(err)
			}
			fetching = false
			db, err := sql.Open("sqlite", opts.DB)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if scenario == "missing" {
				_, err = db.Exec(`PRAGMA foreign_keys=OFF; DELETE FROM blobs`)
			} else {
				_, err = db.Exec(`UPDATE blobs SET data=?`, []byte("damaged!"))
			}
			if err != nil {
				t.Fatal(err)
			}
			beforeCalls := calls
			result, err := backfill(t.Context(), opts, run)
			if result == nil || len(result.Files) != 1 {
				t.Fatalf("result %+v %v", result, err)
			}
			f := result.Files[0]
			if scenario == "missing" || scenario == "damaged" {
				if err != nil || f.Status != "restored" || f.Before != scenario || f.After != "verified" || f.Reason != "restored" {
					t.Fatalf("%+v %v", f, err)
				}
				var out bytes.Buffer
				if e := archivedb.Extract(t.Context(), opts.DB, channelID, 12, &out); e != nil || !bytes.Equal(out.Bytes(), original) {
					t.Fatalf("extract %q %v", out.Bytes(), e)
				}
				_, err = backfill(t.Context(), opts, run)
				if err != nil || calls != beforeCalls+1 {
					t.Fatalf("repeat: %v calls=%d", err, calls)
				}
			} else {
				if err == nil || f.Reason != scenario || f.After != "damaged" {
					t.Fatalf("%+v %v", f, err)
				}
				var got []byte
				if e := db.QueryRow(`SELECT data FROM blobs`).Scan(&got); e != nil || string(got) != "damaged!" {
					t.Fatalf("blob %q %v", got, e)
				}
			}
		})
	}
}

func TestRecoverScenarios(t *testing.T) {
	for _, scenario := range []string{"missing", "damaged", "source_unavailable", "version_mismatch", "size_mismatch", "hash_mismatch", "rolled_back"} {
		t.Run(scenario, func(t *testing.T) {
			original := []byte("original")
			calls := 0
			fetching := true
			opts := BackfillOptions{Options: Options{DB: filepath.Join(t.TempDir(), "archive.sqlite"), Account: "example", ExpectedOwner: "101", Channel: "@sample", From: "2026-01-01", To: "2026-01-01", Timezone: "UTC", clock: func() time.Time { return time.Unix(sampleDayStart+86400, 0) }}, ChannelID: channelID, MessageIDs: []int64{12}}
			api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
				switch req := in.(type) {
				case *tg.ContactsResolveUsernameRequest:
					resolveBackfillFixture(out, channelID)
				case *tg.MessagesGetHistoryRequest:
					out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{Messages: []tg.MessageClass{backfillFixtureDocument(12, 112, int64(len(original)), "ref"), post(11, sampleDayStart-1)}}
				case *tg.ChannelsGetMessagesRequest:
					checkBackfillRequest(t, req)
					if scenario == "source_unavailable" {
						return errors.New("offline")
					}
					msg := backfillFixtureDocument(12, 112, int64(len(original)), "ref")
					if scenario == "version_mismatch" {
						msg.EditDate++
					}
					out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{Messages: []tg.MessageClass{msg}}
				case *tg.UploadGetFileRequest:
					calls++
					data := original
					if !fetching && scenario == "size_mismatch" {
						data = []byte("short")
					}
					if !fetching && scenario == "hash_mismatch" {
						data = []byte("badbytes")
					}
					out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: data}
				default:
					t.Fatalf("unexpected RPC %T", in)
				}
				return nil
			}))
			run := backfillFixtureSession(api, 101)
			if _, err := fetch(t.Context(), opts.Options, run); err != nil {
				t.Fatal(err)
			}
			fetching = false
			db, err := sql.Open("sqlite", opts.DB)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if scenario == "missing" {
				_, err = db.Exec(`PRAGMA foreign_keys=OFF; DELETE FROM blobs`)
			} else {
				_, err = db.Exec(`UPDATE blobs SET data=?`, []byte("damaged!"))
			}
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "rolled_back" {
				if _, err := db.Exec(`CREATE TRIGGER stop_recovery BEFORE UPDATE ON blobs BEGIN SELECT RAISE(ABORT,'secret error'); END`); err != nil {
					t.Fatal(err)
				}
			}
			beforeCalls := calls
			result, err := RecoverWithSession(t.Context(), opts, RecoverySession(run))
			if result == nil || len(result.Results) != 1 {
				t.Fatalf("result %+v %v", result, err)
			}
			f := result.Results[0]
			if scenario == "missing" || scenario == "damaged" {
				if err != nil || f.Action != "restore" || f.Before.State != scenario || f.After.State != "verified" || f.Reason != "restored" {
					t.Fatalf("%+v %v", f, err)
				}
				var out bytes.Buffer
				if e := archivedb.Extract(t.Context(), opts.DB, channelID, 12, &out); e != nil || !bytes.Equal(out.Bytes(), original) {
					t.Fatalf("extract %q %v", out.Bytes(), e)
				}
				again, repeatErr := RecoverWithSession(t.Context(), opts, RecoverySession(run))
				err = repeatErr
				if again.Results[0].Reason != "already_restored" || again.Results[0].Action != "none" {
					t.Fatalf("repeat %+v", again)
				}
				if err != nil || calls != beforeCalls+1 {
					t.Fatalf("repeat: %v calls=%d", err, calls)
				}
			} else {
				if err == nil || f.Reason != scenario || f.After.State != "damaged" {
					t.Fatalf("%+v %v", f, err)
				}
				var got []byte
				if e := db.QueryRow(`SELECT data FROM blobs`).Scan(&got); e != nil || string(got) != "damaged!" {
					t.Fatalf("blob %q %v", got, e)
				}
			}
		})
	}
}
