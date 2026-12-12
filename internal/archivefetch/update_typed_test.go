package archivefetch

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

func TestTypedUpdateReplaysOnlyOpenWindows(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		id         int64
		peer       tg.PeerClass
		entity     tg.ChatClass
	}{
		{"basic_group", "chat", -725, &tg.PeerChat{ChatID: 725}, &tg.Chat{ID: 725}},
		{"supergroup", "channel", 725, &tg.PeerChannel{ChannelID: 725}, &tg.Channel{ID: 725, Megagroup: true, AccessHash: 47}},
		{"private_channel", "channel", 725, &tg.PeerChannel{ChannelID: 725}, &tg.Channel{ID: 725, Broadcast: true, AccessHash: 47}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := typedUpdateOptions(t)
			opts.PeerType = tc.kind
			seedEmptyFetch(t, opts.DB, opts.coverage(tc.id, 101))
			opts.To = "2026-01-02"
			var history []int
			var pinned int
			api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
				switch req := in.(type) {
				case *tg.MessagesGetPinnedDialogsRequest:
					if req.FolderID != 0 {
						t.Fatalf("unexpected pinned lookup: %v", req)
					}
					pinned++
					*out.(*tg.MessagesPeerDialogs) = tg.MessagesPeerDialogs{
						Dialogs: []tg.DialogClass{&tg.Dialog{Peer: tc.peer}}, Chats: []tg.ChatClass{tc.entity},
					}
				case *tg.MessagesGetHistoryRequest:
					switch p := req.Peer.(type) {
					case *tg.InputPeerChat:
						if tc.kind != "chat" || p.ChatID != 725 {
							t.Fatalf("wrong basic group: %v", p)
						}
					case *tg.InputPeerChannel:
						if tc.kind != "channel" || p.ChannelID != 725 || p.AccessHash != 47 {
							t.Fatalf("wrong channel or supergroup: %v", p)
						}
					default:
						t.Fatalf("wrong peer: %T", req.Peer)
					}
					history = append(history, req.OffsetDate)
					out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessages{}
				default:
					t.Fatalf("unexpected RPC %T", req)
				}
				return nil
			}))
			result, err := update(t.Context(), opts, fakeArchiveSession(api, 101), io.Discard)
			if err != nil || result == nil || result.ChannelID != tc.id || result.OwnerID != 101 {
				t.Fatalf("update = %+v, %v", result, err)
			}
			checkUpdateWindows(t, result, []string{opts.To}, []string{opts.To}, nil)
			before, err := os.ReadFile(opts.DB)
			if err != nil {
				t.Fatal(err)
			}
			replay, err := update(t.Context(), opts, fakeArchiveSession(api, 101), io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			checkUpdateWindows(t, replay, nil, nil, nil)
			after, err := os.ReadFile(opts.DB)
			if err != nil || !bytes.Equal(before, after) || pinned != 2 || !slices.Equal(history, []int{sampleDayStart + 2*daySeconds}) {
				t.Fatalf("replay changed archive or RPCs: %v, pins %d, history %v", err, pinned, history)
			}
		})
	}
}

func TestTypedUpdateDoesNotConfirmFailedHistory(t *testing.T) {
	for _, tc := range []struct {
		name     string
		response tg.MessagesMessagesClass
		rpcErr   error
		wantErr  error
	}{
		{"access_lost", nil, tgerr.New(400, "CHANNEL_PRIVATE"), ErrAccessDenied},
		{"different_type", &tg.MessagesMessages{Messages: []tg.MessageClass{
			&tg.Message{ID: 1, Date: sampleDayStart + 1, PeerID: &tg.PeerChat{ChatID: 725}},
		}}, nil, errHistoryPeerMismatch},
		{"different_id", &tg.MessagesMessages{Messages: []tg.MessageClass{
			&tg.Message{ID: 1, Date: sampleDayStart + 1, PeerID: &tg.PeerChannel{ChannelID: 726}},
		}}, nil, errHistoryPeerMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := typedUpdateOptions(t)
			seedEmptyFetch(t, opts.DB, opts.coverage(999, 101))
			var calls int
			api := tg.NewClient(typedUpdateChannelRPC(func(req *tg.MessagesGetHistoryRequest, out bin.Decoder) error {
				calls++
				out.(*tg.MessagesMessagesBox).Messages = tc.response
				return tc.rpcErr
			}))
			result, err := update(t.Context(), opts, fakeArchiveSession(api, 101), io.Discard)
			if !errors.Is(err, tc.wantErr) || calls != 1 {
				t.Fatalf("update error = %v, history calls = %d", err, calls)
			}
			checkUpdateWindows(t, result, []string{opts.From}, nil, []string{opts.From})
			report, err := archivedb.Coverage(t.Context(), opts.DB, opts.coverage(725, 101))
			if err != nil || len(report.Interrupted) != 1 || report.Interrupted[0].Outcome != "failed" ||
				len(report.Observations) != 0 || report.Days[0].Status != "need_check" {
				t.Fatalf("failed attempt coverage = %+v, %v", report, err)
			}
		})
	}
}

func TestTypedUpdateStopsOnFloodWaitAndResumes(t *testing.T) {
	opts := typedUpdateOptions(t)
	seedEmptyFetch(t, opts.DB, opts.coverage(999, 101))
	opts.To = "2026-01-03"
	var diagnostics bytes.Buffer
	var history []int
	block := true
	api := tg.NewClient(stopOnFloodWait(&diagnostics).Handle(typedUpdateChannelRPC(
		func(req *tg.MessagesGetHistoryRequest, out bin.Decoder) error {
			history = append(history, req.OffsetDate)
			if req.OffsetDate == sampleDayStart+2*daySeconds && block {
				return tgerr.New(420, "FLOOD_WAIT_1")
			}
			out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessages{}
			return nil
		})))
	day1, day2, day3 := opts.From, "2026-01-02", opts.To
	result, err := update(t.Context(), opts, fakeArchiveSession(api, 101), &diagnostics)
	var stopped floodWaitStopped
	if !errors.As(err, &stopped) || !slices.Equal(history, []int{sampleDayStart + daySeconds, sampleDayStart + 2*daySeconds}) {
		t.Fatalf("flood wait error = %v, history = %v", err, history)
	}
	checkUpdateWindows(t, result, []string{day1, day2, day3}, []string{day1}, []string{day2, day3})
	history, block = nil, false
	result, err = update(t.Context(), opts, fakeArchiveSession(api, 101), io.Discard)
	if err != nil || !slices.Equal(history, []int{sampleDayStart + 2*daySeconds, sampleDayStart + 3*daySeconds}) {
		t.Fatalf("resume error = %v, history = %v", err, history)
	}
	checkUpdateWindows(t, result, []string{day2, day3}, []string{day2, day3}, nil)
}

func TestTypedUpdateReportsIncompleteLookupAtPageLimit(t *testing.T) {
	opts := typedUpdateOptions(t)
	var pages [2]int
	api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		switch req := in.(type) {
		case *tg.MessagesGetPinnedDialogsRequest:
		case *tg.MessagesGetDialogsRequest:
			pages[req.FolderID]++
			page := out.(*tg.MessagesDialogsBox)
			if req.FolderID == 1 {
				page.Dialogs = &tg.MessagesDialogs{}
				return nil
			}
			n := pages[0]
			peer := &tg.PeerChat{ChatID: int64(n)}
			page.Dialogs = &tg.MessagesDialogsSlice{
				Count:    maxDialogPages + 1,
				Dialogs:  []tg.DialogClass{&tg.Dialog{Peer: peer, TopMessage: n}},
				Chats:    []tg.ChatClass{&tg.Chat{ID: peer.ChatID}},
				Messages: []tg.MessageClass{&tg.Message{ID: n, PeerID: peer, Date: sampleDayStart - n}},
			}
		default:
			t.Fatalf("unresolved peer reached %T", req)
		}
		return nil
	}))
	result, err := update(t.Context(), opts, fakeArchiveSession(api, 101), io.Discard)
	if result != nil || !errors.Is(err, errIncompleteScan) || errors.Is(err, ErrAccessDenied) ||
		pages != [2]int{maxDialogPages, 1} {
		t.Fatalf("incomplete scan = %+v, %v, pages %v", result, err, pages)
	}
}

func TestTypedUpdateChecksOwnerBeforeReading(t *testing.T) {
	opts := typedUpdateOptions(t)
	if result, err := update(t.Context(), opts, fakeArchiveSession(nil, 102), io.Discard); result != nil ||
		!errors.Is(err, gotdconfig.ErrOwnerMismatch) {
		t.Fatalf("wrong session owner = %+v, %v", result, err)
	}
	opts.PeerType = "chat"
	seedEmptyFetch(t, opts.DB, opts.coverage(-725, 102))
	api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		if _, ok := in.(*tg.MessagesGetPinnedDialogsRequest); !ok {
			t.Fatalf("cross-owner basic group reached %T", in)
		}
		*out.(*tg.MessagesPeerDialogs) = tg.MessagesPeerDialogs{
			Dialogs: []tg.DialogClass{&tg.Dialog{Peer: &tg.PeerChat{ChatID: 725}}},
			Chats:   []tg.ChatClass{&tg.Chat{ID: 725}},
		}
		return nil
	}))
	if result, err := update(t.Context(), opts, fakeArchiveSession(api, 101), io.Discard); result != nil ||
		!errors.Is(err, archivedb.ErrBasicChatOwnerConflict) {
		t.Fatalf("wrong archive owner = %+v, %v", result, err)
	}
}

func typedUpdateOptions(t *testing.T) Options {
	return Options{DB: filepath.Join(t.TempDir(), "archive.sqlite"), Account: "sample", ExpectedOwner: "101",
		PeerType: "channel", PeerID: "725", From: "2026-01-01", To: "2026-01-01", Timezone: "UTC",
		clock: func() time.Time { return time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC) }}
}

func typedUpdateChannelRPC(history func(*tg.MessagesGetHistoryRequest, bin.Decoder) error) telegram.InvokeFunc {
	return func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		switch req := in.(type) {
		case *tg.MessagesGetPinnedDialogsRequest:
			*out.(*tg.MessagesPeerDialogs) = tg.MessagesPeerDialogs{
				Dialogs: []tg.DialogClass{&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 725}}},
				Chats:   []tg.ChatClass{&tg.Channel{ID: 725, Broadcast: true, AccessHash: 47}},
			}
		case *tg.MessagesGetHistoryRequest:
			return history(req, out)
		default:
			return errors.New("unexpected synthetic update RPC")
		}
		return nil
	}
}
