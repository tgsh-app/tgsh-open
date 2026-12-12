package membership

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

var errJoinReplay = errors.New("join request was already encoded")

// The confirmation records govern CLI attempts. Also stop re-encoding a join
// below the API middleware, for example after a DC migration response.
func singleJoinEncoding() telegram.MiddlewareFunc {
	var used atomic.Bool
	return func(next tg.Invoker) telegram.InvokeFunc {
		return func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
			switch in.(type) {
			case *tg.ChannelsJoinChannelRequest, *tg.MessagesImportChatInviteRequest:
				in = &oneEncoding{request: in, used: &used}
			}
			return next.Invoke(ctx, in, out)
		}
	}
}

type oneEncoding struct {
	request bin.Encoder
	used    *atomic.Bool
}

func (e *oneEncoding) Encode(buf *bin.Buffer) error {
	if e.used.Swap(true) {
		return errJoinReplay
	}
	return e.request.Encode(buf)
}

func joinReceipt(reply tg.MessagesChatInviteJoinResultClass, err error) receipt {
	switch {
	case tgerr.Is(err, "INVITE_REQUEST_SENT"):
		return receipt{Status: "requested"}
	case tgerr.Is(err, "USER_ALREADY_PARTICIPANT"):
		return receipt{Status: "already_member"}
	case err != nil:
		reason, wait := failure("", err)
		if reason != "" && reason != "timeout" && reason != "interrupted" {
			return receipt{Status: "refused", Reason: reason, RetryAfter: wait}
		}
	case reply != nil:
		switch reply.(type) {
		case *tg.MessagesChatInviteJoinResultOk:
			return receipt{Status: "acknowledged"}
		case *tg.MessagesChatInviteJoinResultWebView:
			return receipt{Status: "refused", Reason: "unsupported_web_view"}
		}
	}
	return receipt{Status: "uncertain", Reason: "join_reply_unconfirmed"}
}

func (r receipt) valid(digest string, attempted bool) bool {
	if r.Confirmation != digest || r.RetryAfter < 0 {
		return false
	}
	switch r.Status {
	case "already_member":
		return r.Reason == "" && r.RetryAfter == 0
	case "requested", "acknowledged":
		return attempted && r.Reason == "" && r.RetryAfter == 0
	case "uncertain":
		return attempted && r.Reason == "join_reply_unconfirmed" && r.RetryAfter == 0
	case "refused":
		switch r.Reason {
		case "owner_mismatch", "target_changed", "target_unavailable", "payment_required",
			"access_denied", "invite_invalid", "capacity_limit", "telegram_rejected",
			"join_preflight_failed", "timeout", "interrupted", "interrupted_before_join", "unsupported_web_view":
			return r.RetryAfter == 0
		case "flood_wait":
			return true
		}
	}
	return false
}

// Telegram and filesystem errors can contain credential material. Public
// diagnostics are limited to these codes and a numeric flood-wait duration.
func failure(fallback string, err error) (string, int64) {
	if wait, ok := tgerr.AsFloodWait(err); ok && wait >= 0 {
		return "flood_wait", int64(wait / time.Second)
	}
	switch {
	case errors.Is(err, gotdconfig.ErrOwnerMismatch):
		return "owner_mismatch", 0
	case errors.Is(err, errRetargeted):
		return "target_changed", 0
	case errors.Is(err, errTarget), tgerr.Is(err, "USERNAME_INVALID", "USERNAME_NOT_OCCUPIED"):
		return "target_unavailable", 0
	case errors.Is(err, errPayment), tgerr.Is(err, "STARS_PAYMENT_REQUIRED", "PAYMENT_REQUIRED"):
		return "payment_required", 0
	case errors.Is(err, errDenied), tgerr.Is(err, "CHANNEL_PRIVATE", "CHAT_FORBIDDEN",
		"USER_BANNED_IN_CHANNEL", "CHAT_ADMIN_REQUIRED", "FROZEN_METHOD_INVALID", "USER_RESTRICTED"):
		return "access_denied", 0
	case tgerr.Is(err, "INVITE_HASH_INVALID", "INVITE_HASH_EMPTY", "INVITE_HASH_EXPIRED"):
		return "invite_invalid", 0
	case tgerr.Is(err, "CHANNELS_TOO_MUCH", "USERS_TOO_MUCH", "USER_CHANNELS_TOO_MUCH"):
		return "capacity_limit", 0
	case tgerr.Is(err, "CHANNEL_INVALID", "CHANNEL_MONOFORUM_UNSUPPORTED", "CHAT_INVALID",
		"PEER_ID_INVALID", "MSG_ID_INVALID"):
		return "telegram_rejected", 0
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout", 0
	case errors.Is(err, context.Canceled):
		return "interrupted", 0
	default:
		return fallback, 0
	}
}
