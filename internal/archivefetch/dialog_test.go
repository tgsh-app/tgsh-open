package archivefetch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

func TestTypedFetchOffline(t *testing.T) {
	ctx := t.Context()
	db := filepath.Join(t.TempDir(), "archive.sqlite")
	chat := &tg.PeerChat{ChatID: channelID}
	channel := &tg.PeerChannel{ChannelID: channelID}
	chatEntity := &tg.Chat{ID: channelID, Title: "Same title"}
	channelEntity := &tg.Channel{ID: channelID, Title: "Same title", Broadcast: true, AccessHash: 47}
	window := archivedb.Window{From: "2026-01-01", To: "2026-01-01", Timezone: "UTC"}
	for _, tc := range []struct {
		kind       string
		id         int64
		telegram   tg.PeerClass
		payload    string
		attachment string
	}{
		{"channel", channelID, channel, "synthetic photo bytes", "photo"},
		{"chat", -channelID, chat, "synthetic document bytes", "document"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			pinnedFolders := []int{}
			var dialogFolders, historyOffsets []int
			api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
				switch req := in.(type) {
				case *tg.MessagesGetPinnedDialogsRequest:
					pinnedFolders = append(pinnedFolders, req.FolderID)
					if req.FolderID == 0 {
						page := out.(*tg.MessagesPeerDialogs)
						page.Dialogs = []tg.DialogClass{&tg.Dialog{Peer: chat, Pinned: true}}
						page.Chats = []tg.ChatClass{chatEntity}
					}
				case *tg.MessagesGetDialogsRequest:
					folder, present := req.GetFolderID()
					if !present || !req.ExcludePinned || req.Limit != pageSize || tc.kind != "channel" {
						t.Fatalf("unexpected dialogs request: %v", req)
					}
					dialogFolders = append(dialogFolders, folder)
					box := out.(*tg.MessagesDialogsBox)
					switch len(dialogFolders) {
					case 1:
						box.Dialogs = &tg.MessagesDialogsSlice{Count: 1}
					case 2:
						cursor := &tg.PeerChat{ChatID: 901}
						box.Dialogs = &tg.MessagesDialogsSlice{
							Count:   2,
							Dialogs: []tg.DialogClass{&tg.Dialog{Peer: cursor, TopMessage: 51}},
							Chats:   []tg.ChatClass{&tg.Chat{ID: cursor.ChatID}, channelEntity}, // Mentioned entity alone is insufficient.
							Messages: []tg.MessageClass{
								&tg.Message{ID: 51, PeerID: channel, Date: sampleDayStart + 10},
								&tg.Message{ID: 51, PeerID: cursor, Date: sampleDayStart + 20},
							},
						}
					case 3:
						p, ok := req.OffsetPeer.(*tg.InputPeerChat)
						if !ok || p.ChatID != 901 || req.OffsetID != 51 || req.OffsetDate != sampleDayStart+20 {
							t.Fatalf("wrong archive dialog cursor: %v", req)
						}
						box.Dialogs = &tg.MessagesDialogs{Dialogs: []tg.DialogClass{&tg.Dialog{Peer: channel}},
							Chats: []tg.ChatClass{chatEntity, channelEntity}}
					default:
						t.Fatalf("unexpected dialogs request: %v", req)
					}
				case *tg.MessagesGetHistoryRequest:
					historyOffsets = append(historyOffsets, req.OffsetID)
					switch p := req.Peer.(type) {
					case *tg.InputPeerChannel:
						if tc.kind != "channel" || p.ChannelID != channelID || p.AccessHash != channelEntity.AccessHash {
							t.Fatalf("wrong channel history peer: %v", p)
						}
					case *tg.InputPeerChat:
						if tc.kind != "chat" || p.ChatID != channelID {
							t.Fatalf("wrong chat history peer: %v", p)
						}
					default:
						t.Fatalf("wrong history peer: %T", req.Peer)
					}
					var rows []tg.MessageClass
					switch req.OffsetID {
					case 0:
						if req.OffsetDate != sampleDayStart+86400 {
							t.Fatalf("wrong end date: %d", req.OffsetDate)
						}
						msg := &tg.Message{ID: 42, Date: sampleDayStart + 15, PeerID: tc.telegram, Message: tc.kind + " fixture"}
						if tc.kind == "channel" {
							msg.Media = &tg.MessageMediaPhoto{Photo: &tg.Photo{ID: 81, AccessHash: 82,
								Sizes: []tg.PhotoSizeClass{&tg.PhotoSize{Type: "x", W: 250, H: 250, Size: len(tc.payload)}}}}
						} else {
							msg.Media = &tg.MessageMediaDocument{Document: &tg.Document{ID: 91, AccessHash: 92, Size: int64(len(tc.payload))}}
						}
						rows = []tg.MessageClass{msg}
					case 42:
						rows = []tg.MessageClass{
							&tg.Message{ID: 41, Date: sampleDayStart + 15, PeerID: tc.telegram},
							&tg.Message{ID: 40, Date: sampleDayStart - 1, PeerID: tc.telegram},
						}
					default:
						t.Fatalf("unexpected history page: %v", req)
					}
					box := out.(*tg.MessagesMessagesBox)
					if tc.kind == "channel" {
						box.Messages = &tg.MessagesChannelMessages{Count: 3, Messages: rows}
					} else {
						box.Messages = &tg.MessagesMessagesSlice{Count: 3, Messages: rows}
					}
				case *tg.UploadGetFileRequest:
					switch p := req.Location.(type) {
					case *tg.InputPhotoFileLocation:
						if tc.attachment != "photo" || p.ID != 81 || p.ThumbSize != "x" {
							t.Fatalf("wrong photo location: %v", p)
						}
					case *tg.InputDocumentFileLocation:
						if tc.attachment != "document" || p.ID != 91 {
							t.Fatalf("wrong document location: %v", p)
						}
					default:
						t.Fatalf("wrong file location: %T", req.Location)
					}
					out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: []byte(tc.payload)}
				default:
					t.Fatalf("unexpected RPC %T", req)
				}
				return nil
			}))
			opts := Options{DB: db, Account: "sample", ExpectedOwner: "101", PeerType: tc.kind, PeerID: "725",
				From: window.From, To: window.To, Timezone: window.Timezone}
			result, err := fetch(ctx, opts, fakeArchiveSession(api, 101))
			wantPinned, wantDialogs := []int{0}, []int(nil)
			if tc.kind == "channel" {
				wantPinned, wantDialogs = []int{0, 1}, []int{0, 1, 1}
			}
			if err != nil || result.ChannelID != tc.id || result.Messages != 2 || result.StoredFiles != 1 ||
				!slices.Equal(pinnedFolders, wantPinned) || !slices.Equal(dialogFolders, wantDialogs) ||
				!slices.Equal(historyOffsets, []int{0, 42}) {
				t.Fatalf("fetch = %+v, %v; pins %v, dialogs %v, history %v", result, err, pinnedFolders, dialogFolders, historyOffsets)
			}
		})
	}

	for _, tc := range []struct {
		id                       int64
		kind, payload, mediaKind string
	}{
		{725, "channel", "synthetic photo bytes", "photo"},
		{-725, "chat", "synthetic document bytes", "document"},
	} {
		view, err := archivedb.Show(ctx, db, tc.id)
		if err != nil || len(view.ChannelSources) != 1 || view.ChannelSources[0].Name != tc.kind+":725" ||
			len(view.Messages) != 2 || view.Messages[0].ID != 41 || view.Messages[0].Date != 1767225615 ||
			view.Messages[1].ID != 42 || view.Messages[1].Date != 1767225615 || view.Messages[1].Text != tc.kind+" fixture" {
			t.Fatalf("offline view for %d = %+v, %v", tc.id, view, err)
		}
		a := view.Messages[1].Attachment
		if a == nil || a.Kind != tc.mediaKind || a.SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(tc.payload))) {
			t.Fatalf("attachment for %d = %+v", tc.id, a)
		}
		report, err := archivedb.Coverage(ctx, db, archivedb.CoverageOptions{ChannelID: tc.id, Window: window,
			CoverageScope: archivedb.CoverageScope{Account: "sample", OwnerID: 101}})
		if err != nil || len(report.Observations) != 1 || report.Observations[0].Origin != "live" ||
			report.Observations[0].OwnerID != 101 || report.Observations[0].Account != "sample" ||
			report.Observations[0].Outcome != "complete" || report.Days[0].Status != "confirmed" {
			t.Fatalf("coverage for %d = %+v, %v", tc.id, report, err)
		}
		export, err := archivedb.Export(ctx, db, tc.id, window)
		if err != nil || len(export.Observations) != 2 || export.Observations[1].ChannelID != fmt.Sprint(tc.id) {
			t.Fatalf("export for %d = %+v, %v", tc.id, export, err)
		}
		var data bytes.Buffer
		if err := archivedb.ExtractObservation(ctx, db, export.Observations[1].Key, &data); err != nil || data.String() != tc.payload {
			t.Fatalf("exact offline attachment for %d = %q, %v", tc.id, data.String(), err)
		}
	}
	if _, err := archivedb.BeginFetch(ctx, db, archivedb.CoverageOptions{ChannelID: -725, Window: window,
		CoverageScope: archivedb.CoverageScope{Account: "another", OwnerID: 102}}); err == nil || !strings.Contains(err.Error(), "another owner") {
		t.Fatalf("basic chat accepted another owner in the same archive: %v", err)
	}
}

func fakeArchiveSession(api *tg.Client, owner int64) runSession {
	return func(ctx context.Context, read func(context.Context, *tg.Client, int64) error) error {
		return read(ctx, api, owner)
	}
}

func TestTypedFetchRejectsUnusableSources(t *testing.T) {
	for _, tc := range []struct {
		name        string
		wantError   string
		denied      bool
		wantHistory bool
	}{
		{"owner mismatch", "owner does not match", false, false},
		{"absent", "absent from", true, false},
		{"forbidden", "is forbidden", true, false},
		{"wrong entity type", "lacks a usable session entity", false, false},
		{"short dialog scan", "ended before its reported count", false, false},
		{"stalled dialog scan", "no advancing cursor", false, false},
		{"access lost", "CHANNEL_PRIVATE", true, true},
		{"wrong history peer type", "inconsistent message order or identity", false, true},
		{"inexact history", "inexact", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := filepath.Join(t.TempDir(), "archive.sqlite")
			opts := Options{DB: db, Account: "sample", ExpectedOwner: "101", PeerType: "channel", PeerID: "725",
				From: "2026-01-01", To: "2026-01-01", Timezone: "UTC"}
			var historyCalls int
			api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
				if tc.name == "owner mismatch" {
					t.Fatalf("RPC before verifying owner: %T", in)
				}
				switch req := in.(type) {
				case *tg.MessagesGetPinnedDialogsRequest:
				case *tg.MessagesGetDialogsRequest:
					box := out.(*tg.MessagesDialogsBox)
					page := &tg.MessagesDialogs{}
					box.Dialogs = page
					switch tc.name {
					case "absent":
						page.Dialogs = []tg.DialogClass{&tg.Dialog{Peer: &tg.PeerChat{ChatID: channelID}}}
					case "short dialog scan":
						box.Dialogs = &tg.MessagesDialogsSlice{Count: 1}
					case "stalled dialog scan":
						peer := &tg.PeerChat{ChatID: 51}
						box.Dialogs = &tg.MessagesDialogsSlice{Count: 2,
							Dialogs:  []tg.DialogClass{&tg.Dialog{Peer: peer, TopMessage: 13}},
							Chats:    []tg.ChatClass{&tg.Chat{ID: 51}},
							Messages: []tg.MessageClass{&tg.Message{ID: 13, Date: sampleDayStart, PeerID: peer}}}
					default:
						page.Dialogs = []tg.DialogClass{&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: channelID}}}
						switch tc.name {
						case "wrong entity type":
							page.Chats = []tg.ChatClass{&tg.Chat{ID: channelID}}
						case "forbidden":
							page.Chats = []tg.ChatClass{&tg.ChannelForbidden{ID: channelID}}
						default:
							page.Chats = []tg.ChatClass{&tg.Channel{ID: channelID, Megagroup: true, AccessHash: 19}}
						}
					}
				case *tg.MessagesGetHistoryRequest:
					historyCalls++
					box := out.(*tg.MessagesMessagesBox)
					if historyCalls == 1 {
						box.Messages = &tg.MessagesChannelMessages{Messages: []tg.MessageClass{post(42, sampleDayStart+1)}}
						return nil
					}
					switch tc.name {
					case "access lost":
						return tgerr.New(400, "CHANNEL_PRIVATE")
					case "wrong history peer type":
						box.Messages = &tg.MessagesMessages{Messages: []tg.MessageClass{
							&tg.Message{ID: 41, Date: sampleDayStart, PeerID: &tg.PeerChat{ChatID: channelID}},
						}}
					case "inexact history":
						box.Messages = &tg.MessagesChannelMessages{Inexact: true}
					default:
						t.Fatalf("unexpected history request: %v", req)
					}
				default:
					t.Fatalf("unexpected RPC %T", req)
				}
				return nil
			}))
			owner := int64(101)
			if tc.name == "owner mismatch" {
				owner = 102
			}
			_, err := fetch(t.Context(), opts, fakeArchiveSession(api, owner))
			if err == nil || !strings.Contains(err.Error(), tc.wantError) || errors.Is(err, ErrAccessDenied) != tc.denied ||
				(tc.name == "owner mismatch" && !errors.Is(err, gotdconfig.ErrOwnerMismatch)) {
				t.Fatalf("fetch error = %v, want %q (access denied=%v)", err, tc.wantError, tc.denied)
			}
			if !tc.wantHistory {
				if _, err := os.Stat(db); !errors.Is(err, os.ErrNotExist) || historyCalls != 0 {
					t.Fatalf("unresolved peer accessed archive or history: %v, %d", err, historyCalls)
				}
				return
			}
			scope := opts.coverage(channelID, owner)
			report, err := archivedb.Coverage(t.Context(), db, scope)
			if historyCalls != 2 || err != nil || len(report.Observations) != 0 || len(report.Interrupted) != 1 ||
				report.Interrupted[0].Outcome != "failed" || report.Days[0].Status != "need_check" {
				t.Fatalf("unpublished history coverage = %+v, %v; calls=%d", report, err, historyCalls)
			}
		})
	}
}
