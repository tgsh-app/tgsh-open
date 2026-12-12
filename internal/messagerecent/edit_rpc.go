package messagerecent

import (
	"context"
	"errors"
	"os"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

type editTargetError string

func (e editTargetError) Error() string { return string(e) }

func readEditTarget(ctx context.Context, api *tg.Client, plan editPlan, owner int64) (string, error) {
	response, err := api.MessagesGetMessages(ctx, []tg.InputMessageClass{&tg.InputMessageID{ID: plan.MessageID}})
	if tgerr.Is(err, "MESSAGE_ID_INVALID", "MSG_ID_INVALID") {
		return "", editTargetError("message_not_found")
	}
	if err != nil {
		return "", err
	}
	var rows []tg.MessageClass
	switch messages := response.(type) {
	case *tg.MessagesMessages:
		rows = messages.Messages
	case *tg.MessagesMessagesSlice:
		rows = messages.Messages
	default:
		return "", editTargetError("unexpected_message_response")
	}
	if len(rows) == 0 {
		return "", editTargetError("message_not_found")
	}
	if len(rows) != 1 || rows[0] == nil || rows[0].GetID() != plan.MessageID {
		return "", editTargetError("unexpected_message_response")
	}
	if _, empty := rows[0].(*tg.MessageEmpty); empty {
		return "", editTargetError("message_not_found")
	}
	m, ok := rows[0].(*tg.Message)
	if !ok {
		return "", editTargetError("unsupported_message")
	}
	sender := peerID{Type: "user", ID: owner}
	if peerKey(m.PeerID) != plan.Peer ||
		(m.SavedPeerID != nil && (plan.Peer != sender || peerKey(m.SavedPeerID) != sender)) {
		return "", editTargetError("message_peer_mismatch")
	}
	// A private outgoing message can omit from_id. A native Saved Messages
	// entry can omit both from_id and the outgoing flag.
	if m.FromID != nil && peerKey(m.FromID) != sender || m.FromID == nil && !m.Out && plan.Peer != sender {
		return "", editTargetError("message_author_mismatch")
	}
	_, forwarded := m.GetFwdFrom()
	_, emptyMedia := m.Media.(*tg.MessageMediaEmpty)
	if forwarded || !m.FwdFrom.Zero() || (m.Media != nil && !emptyMedia) ||
		m.ViaBotID != 0 || m.ViaBusinessBotID != 0 || m.GuestchatViaFrom != nil || m.Post ||
		m.ReplyMarkup != nil || len(m.Entities) != 0 || !m.RichMessage.Zero() || !validSendText(m.Message) {
		return "", editTargetError("unsupported_message")
	}
	return m.Message, nil
}

func checkOldEditText(ctx context.Context, api *tg.Client, plan editPlan, owner int64) error {
	text, err := readEditTarget(ctx, api, plan, owner)
	if err != nil {
		return err
	}
	if text != plan.ExpectedOld {
		return editTargetError("stale_text")
	}
	return nil
}

func attemptEdit(ctx context.Context, root *os.Root, plan editPlan, digest string, api *tg.Client, peer tg.InputPeerClass, owner int64) error {
	if err := checkOldEditText(ctx, api, plan, owner); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// The exclusive, synced intent precedes the RPC. Its presence makes all
	// future confirmations check-only, including after a crash here.
	if _, err := planfile.Write(root, sendIntentFile, editIntent{Confirmation: digest}); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	req := &tg.MessagesEditMessageRequest{Peer: peer, ID: plan.MessageID}
	req.SetMessage(plan.Replacement)
	req.SetNoWebpage(true)
	// Updates may be incomplete, and a transport error can follow an applied
	// edit. Exact-ID readback is the evidence for confirmation in either case.
	_, err := api.MessagesEditMessage(ctx, req)
	reason, wait := editRPCRejection(err)
	if reason == "" {
		return err
	}
	_, err = planfile.Write(root, sendReceiptFile, editRejection{
		Confirmation: digest, Reason: reason, RetryAfterSecs: wait,
	})
	return err
}

func editRPCRejection(err error) (string, int64) {
	switch {
	case err == nil:
		return "", 0
	case tgerr.Is(err, "MESSAGE_AUTHOR_REQUIRED", "CHAT_ADMIN_REQUIRED", "INLINE_BOT_REQUIRED"):
		return "access_denied", 0
	case tgerr.Is(err, "MESSAGE_EDIT_TIME_EXPIRED"):
		return "edit_window_expired", 0
	case tgerr.Is(err, "MESSAGE_ID_INVALID", "MSG_ID_INVALID"):
		return "message_not_found", 0
	default:
		reason, wait := sendRefusal(err)
		if validEditRejection(reason, wait) {
			return reason, wait
		}
		return "", 0
	}
}

func validEditRejection(reason string, wait int64) bool {
	switch reason {
	case "flood_wait":
		return wait >= 0
	case "access_denied", "edit_window_expired", "message_not_found", "telegram_rejected":
		return wait == 0
	default:
		return false
	}
}

func verifyEdit(ctx context.Context, root *os.Root, plan editPlan, intent editIntent, dialog sendDialog, result *EditResult) *EditResult {
	var text string
	readErr := dialog.run(ctx, func(ctx context.Context, api *tg.Client, _ tg.InputPeerClass) error {
		result.OwnerUserID = plan.Owner
		var err error
		text, err = readEditTarget(ctx, api, plan, dialog.owner)
		return err
	})
	var rejection editRejection
	_, err := planfile.Read(root, sendReceiptFile, &rejection)
	switch {
	case err == nil && rejection.Confirmation == intent.Confirmation && validEditRejection(rejection.Reason, rejection.RetryAfterSecs):
		result.RetryAfterSecs = rejection.RetryAfterSecs
		return result.fail("refused", rejection.Reason, nil)
	case !errors.Is(err, os.ErrNotExist):
		return result.fail("uncertain", "invalid_edit_receipt", nil)
	case readErr != nil:
		return result.fail("uncertain", "edit_readback_failed", readErr)
	case text != plan.Replacement:
		return result.fail("uncertain", "replacement_not_observed", nil)
	default:
		result.Status = "confirmed"
		return result
	}
}
