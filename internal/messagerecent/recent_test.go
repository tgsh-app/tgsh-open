package messagerecent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

type fakeSession struct {
	owner int64
	api   *tg.Client
}

func (s fakeSession) Run(ctx context.Context, f func(context.Context) error) error { return f(ctx) }
func (s fakeSession) Self(context.Context) (*tg.User, error)                       { return &tg.User{ID: s.owner}, nil }
func (s fakeSession) API() *tg.Client                                              { return s.api }

func TestObservePinnedChannelForTwoOwners(t *testing.T) {
	const id = 1201
	peer := &tg.PeerChannel{ChannelID: id}
	target := peerID{Type: "channel", ID: id}
	for _, tc := range []struct {
		account, ownerText string
		owner              int64
		text               string
	}{
		{account: "first", owner: 101, ownerText: "101", text: "First view"},
		{account: "second", owner: 102, ownerText: "102", text: "Second view"},
	} {
		t.Run(tc.account, func(t *testing.T) {
			var folders []int
			var offsets []int
			api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
				switch req := in.(type) {
				case *tg.MessagesGetPinnedDialogsRequest:
					folders = append(folders, req.FolderID)
					page := out.(*tg.MessagesPeerDialogs)
					if req.FolderID == 0 {
						page.Dialogs = []tg.DialogClass{
							&tg.Dialog{Peer: &tg.PeerChat{ChatID: id}, Pinned: true},
							&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: id + 1}, Pinned: true},
						}
						page.Chats = []tg.ChatClass{&tg.Channel{ID: id + 1, Title: "Same title", AccessHash: 55}}
					} else {
						page.Dialogs = []tg.DialogClass{&tg.Dialog{Peer: peer, Pinned: true}}
						page.Chats = []tg.ChatClass{&tg.Channel{ID: id, Title: "Same title", AccessHash: tc.owner}}
					}
				case *tg.MessagesGetHistoryRequest:
					offsets = append(offsets, req.OffsetID)
					wantLimit := 3
					if req.OffsetID != 0 {
						wantLimit = 2
					}
					p, ok := req.Peer.(*tg.InputPeerChannel)
					if !ok || p.ChannelID != id || p.AccessHash != tc.owner || req.Limit != wantLimit {
						t.Fatalf("unexpected history request: %+v", req)
					}
					var rows []tg.MessageClass
					switch req.OffsetID {
					case 0:
						rows = []tg.MessageClass{&tg.Message{ID: 9, Date: 600, PeerID: peer, Post: true, Message: tc.text}}
					case 9:
						rows = []tg.MessageClass{
							&tg.MessageService{ID: 7, Date: 600, PeerID: peer, FromID: &tg.PeerUser{UserID: 502}},
							&tg.Message{ID: 6, Date: 590, PeerID: peer, Message: "Caption"},
						}
					default:
						t.Fatalf("unexpected history offset: %d", req.OffsetID)
					}
					out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{Messages: rows}
				default:
					t.Fatalf("unexpected RPC %T", in)
				}
				return nil
			}))

			opts := Options{Account: tc.account, ExpectedOwner: tc.ownerText, Limit: 3}
			got, err := observe(t.Context(), fakeSession{tc.owner, api}, opts, target)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(folders, []int{0, 1}) || !slices.Equal(offsets, []int{0, 9}) ||
				got.Account != tc.account || got.OwnerUserID != tc.ownerText || got.Peer != target ||
				got.StartedAt.IsZero() || got.FinishedAt.Before(got.StartedAt) ||
				got.RequestedLimit != 3 || got.ReturnedCount != 3 || got.StopReason != "limit_reached" ||
				got.NewestMessageID == nil || *got.NewestMessageID != 9 || got.OldestMessageID == nil || *got.OldestMessageID != 6 {
				t.Fatalf("observation = %+v, folders=%v offsets=%v", got, folders, offsets)
			}
			first, service, last := got.Messages[0], got.Messages[1], got.Messages[2]
			if first.Sender == nil || *first.Sender != target || first.Text != tc.text ||
				first.Date != time.Unix(600, 0).UTC() ||
				service.Kind != "service" || service.Text != "" || service.Sender == nil ||
				*service.Sender != (peerID{Type: "user", ID: 502}) || last.Sender != nil {
				t.Fatalf("messages = %+v", got.Messages)
			}
		})
	}
}

func TestObserveGuardsOwnerBeforeLookup(t *testing.T) {
	api := tg.NewClient(telegram.InvokeFunc(func(context.Context, bin.Encoder, bin.Decoder) error {
		t.Fatal("RPC attempted before verifying owner")
		return nil
	}))
	opts := Options{Account: "first", ExpectedOwner: "102", Limit: 1}
	got, err := observe(t.Context(), fakeSession{101, api}, opts, peerID{Type: "channel", ID: 1201})
	if got != nil || !errors.Is(err, gotdconfig.ErrOwnerMismatch) || !strings.Contains(err.Error(), "got 101, expected 102") {
		t.Fatalf("observation=%+v error=%v", got, err)
	}
}

func TestObserveDistinguishesDenialAndMissingDialog(t *testing.T) {
	for _, tc := range []struct {
		name        string
		chat        tg.ChatClass
		peer        tg.PeerClass
		want        error
		historyCall bool
	}{
		{"same title only", &tg.Channel{ID: 1202, Title: "Same title", AccessHash: 7}, &tg.PeerChannel{ChannelID: 1202}, errPeerNotFound, false},
		{"forbidden dialog", &tg.ChannelForbidden{ID: 1201, Title: "Same title"}, &tg.PeerChannel{ChannelID: 1201}, errAccessDenied, false},
		{"history denied", &tg.Channel{ID: 1201, Title: "Same title", AccessHash: 7}, &tg.PeerChannel{ChannelID: 1201}, errAccessDenied, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			historyCalled := false
			api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
				switch in.(type) {
				case *tg.MessagesGetPinnedDialogsRequest:
				case *tg.MessagesGetDialogsRequest:
					out.(*tg.MessagesDialogsBox).Dialogs = &tg.MessagesDialogs{
						Dialogs: []tg.DialogClass{&tg.Dialog{Peer: tc.peer}}, Chats: []tg.ChatClass{tc.chat},
					}
				case *tg.MessagesGetHistoryRequest:
					historyCalled = true
					return tgerr.New(400, "CHANNEL_PRIVATE")
				default:
					t.Fatalf("unexpected RPC %T", in)
				}
				return nil
			}))
			got, err := observe(t.Context(), fakeSession{102, api}, Options{Account: "second", Limit: 1}, peerID{Type: "channel", ID: 1201})
			if got != nil || !errors.Is(err, tc.want) || !strings.Contains(err.Error(), `account "second" (owner 102), channel 1201`) ||
				historyCalled != tc.historyCall {
				t.Fatalf("observation=%+v error=%v history=%v", got, err, historyCalled)
			}
		})
	}
}

func TestEmptySavedMessagesJSON(t *testing.T) {
	api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		req, ok := in.(*tg.MessagesGetHistoryRequest)
		if !ok {
			t.Fatalf("unexpected RPC %T", in)
		}
		if _, ok := req.Peer.(*tg.InputPeerSelf); !ok {
			t.Fatalf("Saved Messages peer = %T", req.Peer)
		}
		out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessages{}
		return nil
	}))
	got, err := observe(t.Context(), fakeSession{101, api}, Options{Account: "first", Limit: 5}, peerID{Type: "user", ID: 101})
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := inventory.WriteJSON(&b, got); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{
		`"owner_user_id": "101"`, `"type": "user"`, `"id": "101"`, `"requested_limit": 5`,
		`"returned_count": 0`, `"stop_reason": "empty_page"`, `"newest_message_id": null`,
		`"oldest_message_id": null`, `"messages": []`,
	} {
		if !strings.Contains(b.String(), field) {
			t.Errorf("missing %s in %s", field, b.String())
		}
	}
}

func TestFloodWaitAndCancellation(t *testing.T) {
	for _, tc := range []struct {
		name, flood string
		cancelRPC   bool
		calls       int
		want        string
	}{
		{"retry", "FLOOD_WAIT_0", false, 2, ""},
		{"exceeds timeout", "FLOOD_WAIT_60", false, 1, "remaining command timeout"},
		{"canceled", "FLOOD_WAIT_1", true, 1, "context canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			calls := 0
			rpc := telegram.InvokeFunc(func(_ context.Context, _ bin.Encoder, out bin.Decoder) error {
				calls++
				if calls == 1 {
					if tc.cancelRPC {
						cancel()
					}
					return tgerr.New(420, tc.flood)
				}
				out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessages{}
				return nil
			})
			api := tg.NewClient(floodWait(io.Discard, 0).Handle(rpc))
			_, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{})
			if calls != tc.calls || (tc.want == "" && err != nil) ||
				(tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want))) {
				t.Fatalf("calls=%d error=%v", calls, err)
			}
			if tc.cancelRPC && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation lost: %v", err)
			}
		})
	}
}
