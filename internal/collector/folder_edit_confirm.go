package collector

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

type folderEditReceipt struct {
	editRecord
	Status     string `json:"status"`
	Reason     string `json:"reason,omitempty"`
	RetryAfter int64  `json:"retry_after_seconds,omitempty"`
}

func confirmFolderEdit(ctx context.Context, run editRunner, root *os.Root, p folderEditPlan, digest string, result *FolderEditResult) *FolderEditResult {
	var claim editRecord
	var attemptErr error
	_, err := planfile.Read(root, folderEditClaimName, &claim)
	if errors.Is(err, os.ErrNotExist) {
		_, err = planfile.Write(root, folderEditClaimName, editRecord{Confirmation: digest})
		switch {
		case err == nil:
			attemptErr = attemptFolderEdit(ctx, run, root, p, digest)
		case !errors.Is(err, os.ErrExist):
			return result.fail("uncertain", "confirmation_not_saved", nil)
		}
		_, err = planfile.Read(root, folderEditClaimName, &claim)
	}
	if err != nil || claim.Confirmation != digest {
		return result.fail("uncertain", "invalid_confirmation_record", nil)
	}
	result = verifyFolderEdit(ctx, run, root, p, digest, result)
	if attemptErr != nil && result.Reason == "confirmation_pending" {
		return result.fail("uncertain", "operation_record_not_saved", nil)
	}
	return result
}

func attemptFolderEdit(ctx context.Context, run editRunner, root *os.Root, p folderEditPlan, digest string) error {
	// Reserve part of the command budget for a separate, read-only session.
	if deadline, ok := ctx.Deadline(); ok {
		budget := time.Until(deadline)
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, budget-budget/3)
		defer cancel()
	}
	var receipt folderEditReceipt
	var recordErr error
	err := run(ctx, p.Before != p.After, func(ctx context.Context, api *tg.Client) error {
		live, err := observeEdit(ctx, api, p.FolderID, p.Peer, p.Owner, &p.Before)
		if err != nil {
			return err
		}
		candidate, err := p.candidate(live)
		if err != nil {
			return err
		}
		if live.membership(candidate, p.After, p.Peer, p.Owner).Membership == "unknown" {
			return errEditMembershipUnknown
		}
		if p.Before == p.After {
			receipt.Status = "already_current"
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		_, recordErr = planfile.Write(root, folderEditAttemptName, editRecord{Confirmation: digest})
		if recordErr != nil {
			return recordErr
		}
		// Check cancellation again after the durable attempt record.
		if err := ctx.Err(); err != nil {
			receipt.Status, receipt.Reason = "rejected", "interrupted_before_write"
			return err
		}
		request := &tg.MessagesUpdateDialogFilterRequest{ID: p.FolderID}
		request.SetFilter(candidate)
		ok, err := api.MessagesUpdateDialogFilter(ctx, request)
		receipt = editWriteReceipt(ok, err)
		return nil
	})
	if recordErr != nil {
		return recordErr
	}
	if receipt.Status == "" {
		receipt.Status = "preflight_refused"
		if editConflict(err, true) {
			receipt.Status = "preflight_conflict"
		}
		receipt.Reason, receipt.RetryAfter = editFailure("preflight_failed", err)
	}
	receipt.Confirmation = digest
	_, err = planfile.Write(root, folderEditReceiptName, receipt)
	return err
}

func verifyFolderEdit(ctx context.Context, run editRunner, root *os.Root, p folderEditPlan, digest string, result *FolderEditResult) *FolderEditResult {
	// Read the receipt first. If it exists, the corresponding attempt record
	// was already published, including when another process did the write.
	var receipt folderEditReceipt
	_, receiptErr := planfile.Read(root, folderEditReceiptName, &receipt)
	var attempt editRecord
	_, err := planfile.Read(root, folderEditAttemptName, &attempt)
	attempted := err == nil
	if (attempted && (attempt.Confirmation != digest || p.Before == p.After)) ||
		(!attempted && !errors.Is(err, os.ErrNotExist)) {
		return result.fail("uncertain", "invalid_attempt_record", nil)
	}
	if !errors.Is(receiptErr, os.ErrNotExist) && (receiptErr != nil || !receipt.valid(digest, attempted)) {
		return result.fail("uncertain", "invalid_receipt", nil)
	}
	if receiptErr == nil && attempted {
		result.WriteReply = receipt.Status
	}

	var live *editObservation
	checkErr := run(ctx, false, func(ctx context.Context, api *tg.Client) error {
		var err error
		live, err = observeEdit(ctx, api, p.FolderID, p.Peer, p.Owner, nil)
		return err
	})
	if live != nil {
		folder := live.folder(p.Owner)
		result.Folder = &folder
		observed := live.membership(live.filter, live.state, p.Peer, p.Owner)
		result.Observed = &observed
	}
	if receipt.Status == "preflight_conflict" {
		return result.withReceipt("conflict", receipt)
	}
	if editConflict(checkErr, true) || (live != nil && live.state != p.Before && live.state != p.After) {
		return result.fail("conflict", "folder_changed", nil)
	}
	if receipt.Status == "preflight_refused" {
		return result.withReceipt("refused", receipt)
	}
	if receipt.Status == "rejected" {
		if live != nil && live.state != p.Before {
			return result.fail("conflict", "folder_changed", nil)
		}
		return result.withReceipt("refused", receipt)
	}
	if checkErr != nil || live == nil {
		return result.fail("uncertain", "verification_failed", checkErr)
	}
	if !attempted && receipt.Status != "already_current" {
		return result.fail("uncertain", "confirmation_pending", nil)
	}
	if live.state != p.After {
		if receipt.Status == "acknowledged" || receipt.Status == "already_current" {
			return result.fail("conflict", "requested_state_missing", nil)
		}
		return result.fail("uncertain", "requested_state_unconfirmed", nil)
	}
	if result.Observed.Membership == "unknown" {
		return result.fail("uncertain", "membership_unknown", nil)
	}
	_, err = planfile.Write(root, folderEditVerifiedName, editRecord{Confirmation: digest})
	if errors.Is(err, os.ErrExist) {
		var previous editRecord
		_, err = planfile.Read(root, folderEditVerifiedName, &previous)
		if err == nil && previous.Confirmation != digest {
			err = errors.New("verification record mismatch")
		}
	}
	if err != nil {
		return result.fail("uncertain", "verification_not_saved", nil)
	}
	result.Status = "confirmed"
	if !attempted {
		result.Status = "already_current"
	}
	return result
}

func editConflict(err error, previouslySeen bool) bool {
	return errors.Is(err, errEditFolderChanged) || (previouslySeen &&
		(errors.Is(err, errEditFolderMissing) || errors.Is(err, errEditFolderKind) || errors.Is(err, errEditFilterShape)))
}

func (r *FolderEditResult) fail(status, fallback string, err error) *FolderEditResult {
	r.Status = status
	r.Reason, r.RetryAfter = editFailure(fallback, err)
	return r
}

func (r *FolderEditResult) withReceipt(status string, receipt folderEditReceipt) *FolderEditResult {
	r.Status, r.Reason, r.RetryAfter = status, receipt.Reason, receipt.RetryAfter
	return r
}

func editWriteReceipt(ok bool, err error) folderEditReceipt {
	switch {
	case err == nil && ok:
		return folderEditReceipt{Status: "acknowledged"}
	case err == nil:
		return folderEditReceipt{Status: "rejected", Reason: "telegram_rejected"}
	}
	reason, wait := editFailure("reply_unconfirmed", err)
	if reason == "flood_wait" || reason == "telegram_rejected" || reason == "invalid_folder_rules" {
		return folderEditReceipt{Status: "rejected", Reason: reason, RetryAfter: wait}
	}
	return folderEditReceipt{Status: "unknown", Reason: reason}
}

func (r folderEditReceipt) valid(digest string, attempted bool) bool {
	if r.Confirmation != digest || r.RetryAfter < 0 || (r.RetryAfter != 0 && r.Reason != "flood_wait") {
		return false
	}
	switch r.Status {
	case "already_current":
		return !attempted && r.Reason == ""
	case "preflight_conflict":
		return !attempted && (r.Reason == "folder_changed" || r.Reason == "folder_missing" ||
			r.Reason == "unsupported_folder" || r.Reason == "unsupported_filter_shape")
	case "preflight_refused":
		switch r.Reason {
		case "owner_mismatch", "peer_unavailable", "target_pinned", "membership_unknown", "timeout",
			"interrupted", "preflight_failed", "flood_wait", "telegram_rejected", "invalid_folder_rules":
			return !attempted
		}
	case "acknowledged":
		return attempted && r.Reason == ""
	case "rejected":
		return attempted && (r.Reason == "flood_wait" || r.Reason == "telegram_rejected" ||
			r.Reason == "invalid_folder_rules" || r.Reason == "interrupted_before_write")
	case "unknown":
		return attempted && (r.Reason == "reply_unconfirmed" || r.Reason == "timeout" || r.Reason == "interrupted")
	}
	return false
}

func editFailure(fallback string, err error) (string, int64) {
	if wait, ok := tgerr.AsFloodWait(err); ok && wait >= 0 {
		return "flood_wait", int64(wait / time.Second)
	}
	switch {
	case errors.Is(err, gotdconfig.ErrOwnerMismatch):
		return "owner_mismatch", 0
	case errors.Is(err, errEditFolderChanged):
		return "folder_changed", 0
	case errors.Is(err, errEditFolderMissing):
		return "folder_missing", 0
	case errors.Is(err, errEditFolderKind):
		return "unsupported_folder", 0
	case errors.Is(err, errEditFilterShape):
		return "unsupported_filter_shape", 0
	case errors.Is(err, errEditTargetPinned):
		return "target_pinned", 0
	case errors.Is(err, errEditPeerUnavailable):
		return "peer_unavailable", 0
	case errors.Is(err, errEditMembershipUnknown):
		return "membership_unknown", 0
	case tgerr.Is(err, "FILTER_INCLUDE_EMPTY", "FILTER_TITLE_EMPTY", "CHATLIST_EXCLUDE_INVALID"):
		return "invalid_folder_rules", 0
	case tgerr.Is(err, "FILTER_ID_INVALID", "PEER_ID_INVALID", "CHAT_ID_INVALID", "MSG_ID_INVALID"):
		return "telegram_rejected", 0
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout", 0
	case errors.Is(err, context.Canceled):
		return "interrupted", 0
	default:
		return fallback, 0
	}
}

var errFolderEditReplay = errors.New("folder update was already encoded")

// Guard encoding below the API middleware as the transport may re-invoke an
// RPC after migration, reconnect, or a protocol-level rejection.
func singleFolderEditEncoding() telegram.MiddlewareFunc {
	var used atomic.Bool
	return func(next tg.Invoker) telegram.InvokeFunc {
		return func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
			if _, update := in.(*tg.MessagesUpdateDialogFilterRequest); update {
				in = &folderEditEncoding{request: in, used: &used}
			}
			return next.Invoke(ctx, in, out)
		}
	}
}

type folderEditEncoding struct {
	request bin.Encoder
	used    *atomic.Bool
}

func (e *folderEditEncoding) Encode(buf *bin.Buffer) error {
	if e.used.Swap(true) {
		return errFolderEditReplay
	}
	return e.request.Encode(buf)
}
