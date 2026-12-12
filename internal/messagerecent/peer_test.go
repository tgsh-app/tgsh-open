package messagerecent

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
)

func TestObserveArchivedPrivateDialogWithCursor(t *testing.T) {
	const id = 1203
	target := peerID{Type: "user", ID: id}
	user := &tg.PeerUser{UserID: id}
	chat := &tg.PeerChat{ChatID: id}
	var folders []int
	var historyOffsets []int
	api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		switch req := in.(type) {
		case *tg.MessagesGetPinnedDialogsRequest:
		case *tg.MessagesGetDialogsRequest:
			folder, present := req.GetFolderID()
			if !present || !req.GetExcludePinned() || req.Limit != dialogPageSize {
				t.Fatalf("unexpected folder request: %+v", req)
			}
			folders = append(folders, folder)
			box := out.(*tg.MessagesDialogsBox)
			switch {
			case folder == 0:
				box.Dialogs = &tg.MessagesDialogs{Dialogs: []tg.DialogClass{&tg.Dialog{Peer: chat}}}
			case req.OffsetID == 0:
				box.Dialogs = &tg.MessagesDialogsSlice{
					Dialogs: []tg.DialogClass{&tg.Dialog{Peer: chat, TopMessage: 10}},
					Messages: []tg.MessageClass{
						&tg.Message{ID: 10, Date: 600, PeerID: user},
						&tg.Message{ID: 10, Date: 500, PeerID: chat},
					},
				}
			default:
				wirePeer, ok := req.OffsetPeer.(*tg.InputPeerChat)
				if !ok || wirePeer.ChatID != id || req.OffsetDate != 500 || req.OffsetID != 10 {
					t.Fatalf("unexpected cursor: %+v", req)
				}
				box.Dialogs = &tg.MessagesDialogs{
					Dialogs: []tg.DialogClass{&tg.Dialog{Peer: user}},
					Users:   []tg.UserClass{&tg.User{ID: id, AccessHash: 47}},
				}
			}
		case *tg.MessagesGetHistoryRequest:
			historyOffsets = append(historyOffsets, req.OffsetID)
			p, ok := req.Peer.(*tg.InputPeerUser)
			if !ok || p.UserID != id || p.AccessHash != 47 {
				t.Fatalf("unexpected private peer: %+v", req.Peer)
			}
			var rows []tg.MessageClass
			if req.OffsetID == 0 {
				rows = []tg.MessageClass{
					&tg.Message{ID: 8, Date: 500, PeerID: user, Out: true, Message: "Reply"},
					&tg.Message{ID: 7, Date: 490, PeerID: user, Message: "Question"},
				}
			}
			out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessagesSlice{Messages: rows}
		default:
			t.Fatalf("unexpected RPC %T", in)
		}
		return nil
	}))
	got, err := observe(t.Context(), fakeSession{101, api}, Options{Account: "first", Limit: 5}, target)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(folders, []int{0, 1, 1}) || !slices.Equal(historyOffsets, []int{0, 7}) ||
		got.StopReason != "empty_page" || got.ReturnedCount != 2 || len(got.Messages) != 2 {
		t.Fatalf("observation=%+v folders=%v history offsets=%v", got, folders, historyOffsets)
	}
	outgoing, incoming := got.Messages[0].Sender, got.Messages[1].Sender
	if outgoing == nil || *outgoing != (peerID{Type: "user", ID: 101}) || incoming == nil || *incoming != target {
		t.Fatalf("unexpected private message senders: outgoing=%+v incoming=%+v", outgoing, incoming)
	}
}

func TestResolvePeerBoundedScanStillChecksArchive(t *testing.T) {
	for _, found := range []bool{false, true} {
		var mainCalls, archiveCalls int
		target := peerID{Type: "chat", ID: 1202}
		api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
			switch req := in.(type) {
			case *tg.MessagesGetPinnedDialogsRequest:
			case *tg.MessagesGetDialogsRequest:
				box := out.(*tg.MessagesDialogsBox)
				if req.FolderID == 1 {
					archiveCalls++
					page := &tg.MessagesDialogs{}
					if found {
						page.Dialogs = []tg.DialogClass{&tg.Dialog{Peer: &tg.PeerChat{ChatID: target.ID}}}
					}
					box.Dialogs = page
					return nil
				}
				mainCalls++
				peer := &tg.PeerChat{ChatID: int64(mainCalls)}
				box.Dialogs = &tg.MessagesDialogsSlice{
					Dialogs:  []tg.DialogClass{&tg.Dialog{Peer: peer, TopMessage: mainCalls}},
					Messages: []tg.MessageClass{&tg.Message{ID: mainCalls, Date: 500, PeerID: peer}},
				}
			default:
				t.Fatalf("unexpected RPC %T", in)
			}
			return nil
		}))
		peer, err := resolvePeer(t.Context(), api, target, 101)
		if mainCalls != maxDialogPages || archiveCalls != 1 {
			t.Fatalf("main calls=%d archive calls=%d", mainCalls, archiveCalls)
		}
		if found {
			if chat, ok := peer.(*tg.InputPeerChat); !ok || chat.ChatID != target.ID || err != nil {
				t.Fatalf("archive peer=%+v error=%v", peer, err)
			}
		} else if peer != nil || !errors.Is(err, errScanBound) {
			t.Fatalf("peer=%+v error=%v", peer, err)
		}
	}
}

func TestHistoryRejectsWrongPeer(t *testing.T) {
	target := peerID{Type: "chat", ID: 1202}
	api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, _ bin.Encoder, out bin.Decoder) error {
		out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessages{Messages: []tg.MessageClass{
			&tg.Message{ID: 1, Date: 500, PeerID: &tg.PeerChannel{ChannelID: target.ID}},
		}}
		return nil
	}))
	got, _, err := readHistory(t.Context(), api, &tg.InputPeerChat{ChatID: target.ID}, target, 101, 2)
	if got != nil || err == nil {
		t.Fatalf("accepted history for wrong peer: %+v, %v", got, err)
	}
}
