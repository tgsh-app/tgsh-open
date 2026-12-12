package archivefetch

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
)

const channelID = 725

func post(id, date int) *tg.Message {
	return &tg.Message{ID: id, Date: date, PeerID: &tg.PeerChannel{ChannelID: channelID}}
}

func TestHistoryShortPagesAndDateTies(t *testing.T) {
	service := &tg.MessageService{ID: 8, Date: 140, PeerID: &tg.PeerChannel{ChannelID: channelID}}
	pages := []tg.MessagesMessagesClass{
		&tg.MessagesChannelMessages{Messages: []tg.MessageClass{post(11, 200), post(10, 160)}},
		&tg.MessagesChannelMessages{Messages: []tg.MessageClass{post(9, 160), service}},
		&tg.MessagesChannelMessages{Messages: []tg.MessageClass{post(7, 100), post(6, 99)}},
	}
	wantOffsets := [][2]int{{0, 200}, {10, 0}, {8, 0}}
	calls := 0
	peer := &tg.InputPeerChannel{ChannelID: channelID, AccessHash: 1}
	api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		req := in.(*tg.MessagesGetHistoryRequest)
		if calls >= len(pages) || req.Peer != peer || req.Limit != pageSize ||
			[2]int{req.OffsetID, req.OffsetDate} != wantOffsets[calls] {
			t.Fatalf("unexpected page request #%d: %v", calls+1, req)
		}
		out.(*tg.MessagesMessagesBox).Messages = pages[calls]
		calls++
		return nil
	}))
	var ids []int
	skipped, err := readHistory(t.Context(), api, peer, 0, "", dateRange{100, 200}, func(msg *tg.Message, _ string) error {
		ids = append(ids, msg.ID)
		return nil
	})
	if err != nil || skipped != 1 || calls != len(pages) || !slices.Equal(ids, []int{10, 9, 7}) {
		t.Fatalf("history visits %v, skipped %d, pages %d: %v", ids, skipped, calls, err)
	}
}

func TestHistoryCompletionAndFailures(t *testing.T) {
	failed := errors.New("synthetic network error")
	for _, test := range []struct {
		name     string
		page     tg.MessagesMessagesClass
		rpcError error
		want     string
	}{
		{"empty page", &tg.MessagesChannelMessages{}, nil, ""},
		{"stalled ID", &tg.MessagesMessages{Messages: []tg.MessageClass{post(10, 165)}}, nil, "inconsistent"},
		{"out of order date", &tg.MessagesMessages{Messages: []tg.MessageClass{post(9, 166)}}, nil, "inconsistent"},
		{"unexpected peer", &tg.MessagesMessages{Messages: []tg.MessageClass{
			&tg.Message{ID: 9, Date: 160, PeerID: &tg.PeerChannel{ChannelID: 99}},
		}}, nil, "inconsistent"},
		{"empty constructor", &tg.MessagesMessages{Messages: []tg.MessageClass{&tg.MessageEmpty{ID: 9}}}, nil, "empty"},
		{"bad page", &tg.MessagesMessagesNotModified{}, nil, "unexpected"},
		{"inconsistent count", &tg.MessagesChannelMessages{Count: 1, Messages: []tg.MessageClass{post(9, 160), post(8, 151)}}, nil, "inconsistent message count"},
		{"RPC failure", nil, failed, "synthetic network error"},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, _ bin.Encoder, out bin.Decoder) error {
				calls++
				switch calls {
				case 1:
					out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessages{Messages: []tg.MessageClass{post(10, 165)}}
					return nil
				case 2:
					out.(*tg.MessagesMessagesBox).Messages = test.page
					return test.rpcError
				default:
					t.Fatalf("unexpected request %d", calls)
					return nil
				}
			}))
			visits := 0
			_, err := readHistory(t.Context(), api, &tg.InputPeerChannel{ChannelID: channelID}, 0, "", dateRange{100, 200}, func(*tg.Message, string) error {
				visits++
				return nil
			})
			if calls != 2 || visits != 1 || (test.want == "" && err != nil) ||
				(test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want))) {
				t.Fatalf("calls=%d visits=%d error=%v, want %q", calls, visits, err, test.want)
			}
		})
	}
}
