package messagerecent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

const sendHistoryLimit = 50

type SendOptions struct {
	Account, Config, Proxy, ExpectedOwner string
	PeerType, PeerID, PlanPath            string
	Confirmation                          string
	Cancel                                bool
}

type SendResult struct {
	Status             string  `json:"status"`
	Account            string  `json:"account"`
	OwnerUserID        string  `json:"owner_user_id,omitempty"`
	Peer               peerID  `json:"peer"`
	SavedMessages      bool    `json:"saved_messages"`
	OperationID        string  `json:"operation_id,omitempty"`
	Confirmation       string  `json:"confirmation,omitempty"`
	Text               *string `json:"text,omitempty"`
	MessageID          int     `json:"message_id,omitempty"`
	CandidateMessageID int     `json:"candidate_message_id,omitempty"`
	Reason             string  `json:"reason,omitempty"`
	RetryAfterSecs     int64   `json:"retry_after_seconds,omitempty"`
}

type sendConnection func(context.Context) (connection, error)

// Send previews, cancels, or applies one persistent text message plan.
func Send(ctx context.Context, opts SendOptions, input io.Reader) (*SendResult, error) {
	return send(ctx, opts, input, func(ctx context.Context) (connection, error) {
		// In particular, do not install the recent command's FloodWait retry
		// middleware on the write path.
		return gotdconfig.NewClient(ctx, opts.Config, opts.Account, opts.Proxy)
	})
}

func send(ctx context.Context, opts SendOptions, input io.Reader, connect sendConnection) (*SendResult, error) {
	if strings.TrimSpace(opts.Account) == "" || opts.Account == "all" ||
		strings.ContainsAny(opts.Account, "/\\") || !utf8.ValidString(opts.Account) {
		return nil, errors.New("--account must name one explicit user-session label")
	}
	if !inventory.ValidID(opts.ExpectedOwner) {
		return nil, errors.New("--expect-owner must be a positive decimal user ID")
	}
	if opts.PeerType != "user" || !inventory.ValidID(opts.PeerID) {
		return nil, errors.New("messages send requires --peer-type user and a positive decimal --peer-id")
	}
	if opts.Confirmation != "" && (opts.Cancel || !planfile.ValidHex(opts.Confirmation, 32)) {
		return nil, errors.New("--confirm requires the preview SHA256 and is exclusive with --cancel")
	}
	path, err := planfile.CanonicalPath(opts.PlanPath)
	if err != nil {
		return nil, err
	}
	id, _ := strconv.ParseInt(opts.PeerID, 10, 64)
	owner, _ := strconv.ParseInt(opts.ExpectedOwner, 10, 64)
	target := peerID{Type: opts.PeerType, ID: id}
	result := &SendResult{
		Account: opts.Account, Peer: target, SavedMessages: owner == id,
	}
	dialog := sendDialog{connect: connect, target: target, owner: owner, expectedOwner: opts.ExpectedOwner}
	if !opts.Cancel && opts.Confirmation == "" {
		return previewSend(ctx, input, opts, path, dialog, result)
	}

	root, err := planfile.Open(path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var plan sendPlan
	digest, err := planfile.Read(root, sendPlanFile, &plan)
	if err != nil {
		return nil, err
	}
	if plan.Version != 1 || plan.Path != path || plan.Account != opts.Account ||
		plan.Owner != opts.ExpectedOwner || plan.Peer != target || plan.RandomID == 0 ||
		!planfile.ValidHex(plan.OperationID, 16) || !validSendText(plan.Text) {
		return result.fail("refused", "plan_mismatch", nil), nil
	}
	result.OwnerUserID, result.OperationID = plan.Owner, plan.OperationID
	if opts.Cancel {
		return cancelSend(root, digest, result)
	}
	if digest != opts.Confirmation {
		return result.fail("refused", "confirmation_mismatch", nil), nil
	}
	return applySend(ctx, root, plan, digest, dialog, result)
}

type sendDialog struct {
	connect       sendConnection
	target        peerID
	owner         int64
	expectedOwner string
}

func (d sendDialog) run(ctx context.Context, f func(context.Context, *tg.Client, tg.InputPeerClass) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	client, err := d.connect(ctx)
	if err != nil {
		return err
	}
	return client.Run(ctx, func(ctx context.Context) error {
		if _, err := gotdconfig.ConfirmOwner(ctx, client, d.expectedOwner); err != nil {
			return err
		}
		api := client.API()
		peer, err := resolvePeer(ctx, api, d.target, d.owner)
		if err != nil {
			return err
		}
		return f(ctx, api, peer)
	})
}

func previewSend(ctx context.Context, input io.Reader, opts SendOptions, path string, dialog sendDialog, result *SendResult) (*SendResult, error) {
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("--plan must name a new directory for preview")
	}
	text, err := readSendText(input)
	if err != nil {
		return nil, err
	}
	resolved := false
	err = dialog.run(ctx, func(context.Context, *tg.Client, tg.InputPeerClass) error {
		resolved = true
		return nil
	})
	if err != nil || !resolved {
		return result.fail("refused", "dialog_check_failed", err), nil
	}
	plan := newSendPlan(path, opts, dialog.target, text)
	digest, err := planfile.Create(path, sendPlanFile, plan)
	if err != nil {
		return nil, err
	}
	result.Status, result.OperationID, result.Confirmation = "preview", plan.OperationID, digest
	result.OwnerUserID = plan.Owner
	result.Text = &plan.Text
	return result, nil
}

func cancelSend(root *os.Root, digest string, result *SendResult) (*SendResult, error) {
	_, err := planfile.Write(root, sendIntentFile, sendIntent{Confirmation: digest, Action: "cancel"})
	if err != nil && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("save cancellation: %w", err)
	}
	intent, err := loadSendIntent(root, digest)
	if err != nil {
		return nil, err
	}
	if intent.Action != "cancel" {
		return result.fail("refused", "send_already_started", nil), nil
	}
	result.Status = "cancelled"
	return result, nil
}

func loadSendIntent(root *os.Root, digest string) (sendIntent, error) {
	var intent sendIntent
	_, err := planfile.Read(root, sendIntentFile, &intent)
	if err == nil && (intent.Confirmation != digest || intent.BaselineID < 0 ||
		(intent.Action != "send" && (intent.Action != "cancel" || intent.BaselineID != 0))) {
		err = errors.New("invalid or mismatched send intent")
	}
	return intent, err
}

func applySend(ctx context.Context, root *os.Root, plan sendPlan, digest string, dialog sendDialog, result *SendResult) (*SendResult, error) {
	intent, err := loadSendIntent(root, digest)
	if errors.Is(err, os.ErrNotExist) {
		// Reserve part of the command budget for reconnecting and reading history.
		attemptCtx := ctx
		cancel := func() {}
		if deadline, ok := ctx.Deadline(); ok {
			budget := time.Until(deadline)
			attemptCtx, cancel = context.WithTimeout(ctx, budget-budget/3)
		}
		attemptErr := dialog.run(attemptCtx, func(ctx context.Context, api *tg.Client, peer tg.InputPeerClass) error {
			return attemptSend(ctx, root, plan, digest, api, peer, dialog.owner)
		})
		cancel()
		intent, err = loadSendIntent(root, digest)
		if errors.Is(err, os.ErrNotExist) {
			return result.fail("refused", "send_preflight_failed", attemptErr), nil
		}
	}
	if err != nil {
		return nil, fmt.Errorf("read send intent: %w", err)
	}
	if intent.Action == "cancel" {
		result.Status = "cancelled"
		return result, nil
	}
	return verifySend(ctx, root, plan, intent, dialog, result), nil
}

func (r *SendResult) fail(status, reason string, err error) *SendResult {
	r.Status = status
	r.Reason, r.RetryAfterSecs = messageFailure(reason, r.RetryAfterSecs, err)
	return r
}

func messageFailure(reason string, wait int64, err error) (string, int64) {
	if err == nil {
		return reason, wait
	}
	switch {
	case errors.Is(err, gotdconfig.ErrOwnerMismatch):
		return "owner_mismatch", wait
	case errors.Is(err, errPeerNotFound):
		return "peer_not_found", wait
	case errors.Is(err, errScanBound):
		return "dialog_lookup_incomplete", wait
	case errors.Is(err, errAccessDenied):
		return "access_denied", wait
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout", wait
	case errors.Is(err, context.Canceled):
		return "interrupted", wait
	default:
		if refusal, seconds := sendRefusal(err); refusal != "" {
			return refusal, seconds
		}
	}
	return reason, wait
}

func sendRefusal(err error) (string, int64) {
	if wait, ok := tgerr.AsFloodWait(err); ok && wait >= 0 {
		return "flood_wait", int64(wait / time.Second)
	}
	switch {
	case tgerr.Is(err, "ALLOW_PAYMENT_REQUIRED", "PAYMENT_UNSUPPORTED", "BALANCE_TOO_LOW"):
		return "payment_required", 0
	case tgerr.Is(err, "CHAT_WRITE_FORBIDDEN", "CHAT_SEND_PLAIN_FORBIDDEN", "CHAT_RESTRICTED",
		"USER_IS_BLOCKED", "YOU_BLOCKED_USER",
		"USER_PRIVACY_RESTRICTED", "USER_BANNED_IN_CHANNEL", "PEER_FLOOD",
		"CHAT_FORBIDDEN", "CHANNEL_PRIVATE", "USER_RESTRICTED", "USER_DEACTIVATED",
		"PRIVACY_PREMIUM_REQUIRED", "PREMIUM_ACCOUNT_REQUIRED"):
		return "access_denied", 0
	case tgerr.Is(err, "MESSAGE_EMPTY", "MESSAGE_TOO_LONG", "PEER_ID_INVALID", "INPUT_USER_DEACTIVATED"):
		return "telegram_rejected", 0
	default:
		return "", 0
	}
}
