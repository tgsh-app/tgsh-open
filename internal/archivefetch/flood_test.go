package archivefetch

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

func TestFloodWait(t *testing.T) {
	for _, test := range []struct {
		name, wait, duration, wantError string
		margin                          time.Duration
		cancelOnRPC                     bool
		wantCalls                       int
	}{
		{"retry history", "FLOOD_WAIT_0", "0s", "", time.Millisecond, false, 2},
		{"retry file", "FLOOD_PREMIUM_WAIT_0", "0s", "", time.Millisecond, false, 2},
		{"over budget", "FLOOD_WAIT_60", "1m0s", "remaining command timeout", floodMargin, false, 1},
		{"canceled", "FLOOD_WAIT_1", "1s", "context canceled", floodMargin, true, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var diagnostics bytes.Buffer
			calls := 0
			rpc := telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
				calls++
				if calls == 1 {
					if test.cancelOnRPC {
						cancel()
					}
					return tgerr.New(420, test.wait)
				}
				switch in.(type) {
				case *tg.MessagesGetHistoryRequest:
					out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessages{}
				case *tg.UploadGetFileRequest:
					out.(*tg.UploadFileBox).File = &tg.UploadFile{}
				}
				return nil
			})
			api := tg.NewClient(floodWait(&diagnostics, test.margin).Handle(rpc))
			var err error
			if test.name == "retry file" {
				_, err = api.UploadGetFile(ctx, &tg.UploadGetFileRequest{})
			} else {
				_, err = api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{})
			}
			if calls != test.wantCalls || !strings.Contains(diagnostics.String(), "of "+test.duration) ||
				(test.wantError == "" && err != nil) ||
				(test.wantError != "" && (err == nil || !strings.Contains(err.Error(), test.wantError))) {
				t.Fatalf("calls=%d, error=%v, diagnostics=%q", calls, err, diagnostics.String())
			}
			if test.cancelOnRPC && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation lost: %v", err)
			}
		})
	}
}
