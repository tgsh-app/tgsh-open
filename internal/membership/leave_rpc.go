package membership

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

func singleLeaveEncoding() telegram.MiddlewareFunc {
	var used atomic.Bool
	return func(next tg.Invoker) telegram.InvokeFunc {
		return func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
			switch in.(type) {
			case *tg.ChannelsLeaveChannelRequest, *tg.MessagesDeleteChatUserRequest:
				// Share the join guard so transport-level re-encoding cannot
				// replay the mutation underneath the API middleware.
				in = &oneEncoding{request: in, used: &used}
			}
			return next.Invoke(ctx, in, out)
		}
	}
}

func leaveFailure(fallback string, err error) (string, int64) {
	switch {
	case errors.Is(err, errLeaveCreator), tgerr.Is(err, "USER_CREATOR"):
		return "target_creator", 0
	case errors.Is(err, errLeaveReturnChanged):
		return "return_evidence_changed", 0
	case errors.Is(err, errLeaveMembershipChanged):
		return "membership_changed", 0
	case errors.Is(err, errLeaveInviteMismatch):
		return "invite_target_mismatch", 0
	case errors.Is(err, errLeaveDialogMissing):
		return "target_unavailable", 0
	case errors.Is(err, errParticipant):
		return "membership_check_failed", 0
	case tgerr.Is(err, "CHANNEL_PUBLIC_GROUP_NA"):
		return "access_denied", 0
	case tgerr.Is(err, "CHAT_ID_INVALID", "USER_ID_INVALID", "INPUT_USER_DEACTIVATED"):
		return "telegram_rejected", 0
	default:
		return failure(fallback, err)
	}
}

func leaveReceipt(reply tg.UpdatesClass, err error) receipt {
	if err == nil && reply != nil {
		return receipt{Status: "acknowledged"}
	}
	if tgerr.Is(err, "USER_NOT_PARTICIPANT") {
		// A fresh read still needs to confirm absence for the exact target.
		return receipt{Status: "uncertain", Reason: "leave_reply_unconfirmed"}
	}
	reason, wait := leaveFailure("", err)
	switch reason {
	case "", "timeout", "interrupted":
		return receipt{Status: "uncertain", Reason: "leave_reply_unconfirmed"}
	default:
		return receipt{Status: "refused", Reason: reason, RetryAfter: wait}
	}
}

func validLeaveReceipt(r receipt, digest string, attempted bool) bool {
	if r.Confirmation != digest || r.RetryAfter < 0 {
		return false
	}
	switch r.Status {
	case "already_left":
		return !attempted && r.Reason == "" && r.RetryAfter == 0
	case "acknowledged":
		return attempted && r.Reason == "" && r.RetryAfter == 0
	case "uncertain":
		return attempted && r.Reason == "leave_reply_unconfirmed" && r.RetryAfter == 0
	case "refused":
		switch r.Reason {
		case "flood_wait":
			return true
		case "target_creator", "return_evidence_changed", "invite_target_mismatch", "membership_changed",
			"membership_check_failed", "owner_mismatch", "target_changed", "target_unavailable",
			"access_denied", "invite_invalid", "payment_required", "capacity_limit", "telegram_rejected",
			"leave_preflight_failed", "timeout", "interrupted":
			return r.RetryAfter == 0
		}
	}
	return false
}
