package archivefetch

import (
	"context"
	"fmt"
	"io"
	"math"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

const floodMargin = time.Second

type floodWaitStopped struct{ error }

func (e floodWaitStopped) Unwrap() error { return e.error }

func stopOnFloodWait(diagnostics io.Writer) telegram.MiddlewareFunc {
	return func(next tg.Invoker) telegram.InvokeFunc {
		return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
			err := next.Invoke(ctx, input, output)
			if wait, ok := tgerr.AsFloodWait(err); ok {
				fmt.Fprintf(diagnostics, "Telegram requested a flood wait of %s\n", wait)
				return floodWaitStopped{fmt.Errorf("Telegram requested a flood wait of %s: %w", wait, err)}
			}
			return err
		}
	}
}

func floodWait(diagnostics io.Writer, margin time.Duration) telegram.MiddlewareFunc {
	return func(next tg.Invoker) telegram.InvokeFunc {
		return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
			for ctx.Err() == nil {
				err := next.Invoke(ctx, input, output)
				wait, ok := tgerr.AsFloodWait(err)
				if !ok {
					return err
				}
				if wait < 0 || wait > math.MaxInt64-margin {
					return floodWaitStopped{fmt.Errorf("Telegram returned an invalid flood wait duration: %w", err)}
				}
				fmt.Fprintf(diagnostics, "Telegram requested a flood wait of %s\n", wait)
				delay := wait + margin
				if deadline, ok := ctx.Deadline(); ok && delay >= time.Until(deadline) {
					return floodWaitStopped{fmt.Errorf("Telegram flood wait of %s exceeds the remaining command timeout including retry margin", wait)}
				}
				timer := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					timer.Stop()
					return ctx.Err()
				case <-timer.C:
				}
			}
			return ctx.Err()
		}
	}
}
