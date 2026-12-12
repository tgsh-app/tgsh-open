package messagerecent

import (
	"context"
	"errors"
	"os"

	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

func attemptSend(ctx context.Context, root *os.Root, plan sendPlan, digest string, api *tg.Client, peer tg.InputPeerClass, owner int64) error {
	before, _, err := readHistory(ctx, api, peer, plan.Peer, owner, 1)
	if err != nil {
		return err
	}
	intent := sendIntent{Confirmation: digest, Action: "send"}
	if len(before) != 0 {
		intent.BaselineID = before[0].ID
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := planfile.Write(root, sendIntentFile, intent); err != nil {
		return err
	}
	receipt := sendReceipt{Confirmation: digest}
	if ctx.Err() != nil {
		receipt.Reason = "interrupted_before_send"
	} else {
		updates, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
			Peer: peer, Message: plan.Text, RandomID: plan.RandomID, NoWebpage: true,
		})
		if err != nil {
			receipt.Reason, receipt.RetryAfterSecs = sendRefusal(err)
			if receipt.Reason == "" {
				return err
			}
		} else {
			receipt.MessageID = acknowledgedMessage(updates, plan.RandomID)
			if receipt.MessageID <= intent.BaselineID {
				return errors.New("send response did not identify a new message")
			}
		}
	}
	_, err = planfile.Write(root, sendReceiptFile, receipt)
	return err
}

func acknowledgedMessage(response tg.UpdatesClass, randomID int64) int {
	var updates []tg.UpdateClass
	switch u := response.(type) {
	case *tg.UpdateShortSentMessage:
		// This constructor is the direct acknowledgement of this send request.
		return u.ID
	case *tg.UpdateShort:
		updates = []tg.UpdateClass{u.Update}
	case *tg.Updates:
		updates = u.Updates
	case *tg.UpdatesCombined:
		updates = u.Updates
	}
	id := 0
	for _, update := range updates {
		if mapping, ok := update.(*tg.UpdateMessageID); ok && mapping.RandomID == randomID {
			if mapping.ID <= 0 || (id != 0 && id != mapping.ID) {
				return 0
			}
			id = mapping.ID
		}
	}
	return id
}

func verifySend(ctx context.Context, root *os.Root, plan sendPlan, intent sendIntent, dialog sendDialog, result *SendResult) *SendResult {
	var receipt sendReceipt
	_, err := planfile.Read(root, sendReceiptFile, &receipt)
	if err == nil {
		if receipt.Confirmation != intent.Confirmation || receipt.MessageID < 0 ||
			(receipt.MessageID > 0) == (receipt.Reason != "") ||
			(receipt.MessageID > 0 && receipt.MessageID <= intent.BaselineID) {
			return result.fail("uncertain", "invalid_send_receipt", nil)
		}
		if receipt.Reason != "" {
			result.RetryAfterSecs = receipt.RetryAfterSecs
			return result.fail("refused", receipt.Reason, nil)
		}
		result.MessageID = receipt.MessageID

		var confirmed sendReceipt
		_, err := planfile.Read(root, sendConfirmedFile, &confirmed)
		if err == nil && confirmed == receipt {
			result.Status = "confirmed"
			return result
		}
		if !errors.Is(err, os.ErrNotExist) {
			return result.fail("uncertain", "invalid_history_confirmation", nil)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return result.fail("uncertain", "unreadable_send_receipt", nil)
	}

	var history []message
	err = dialog.run(ctx, func(ctx context.Context, api *tg.Client, peer tg.InputPeerClass) error {
		var err error
		history, _, err = readHistory(ctx, api, peer, plan.Peer, dialog.owner, sendHistoryLimit)
		return err
	})
	if err != nil || history == nil {
		return result.fail("uncertain", "history_check_failed", err)
	}
	sender := peerID{Type: "user", ID: dialog.owner}
	count, candidate := 0, 0
	for _, row := range history {
		if row.ID <= intent.BaselineID || row.Kind != "message" || row.Sender == nil ||
			*row.Sender != sender || row.Text != plan.Text {
			continue
		}
		if result.MessageID == row.ID {
			if _, err := planfile.Write(root, sendConfirmedFile, receipt); err != nil && !errors.Is(err, os.ErrExist) {
				return result.fail("uncertain", "history_confirmation_not_saved", nil)
			}
			result.Status = "confirmed"
			return result
		}
		count++
		candidate = row.ID
	}
	if result.MessageID != 0 {
		return result.fail("uncertain", "acknowledged_message_not_verified_in_history", nil)
	}
	if count > 1 {
		return result.fail("uncertain", "multiple_history_candidates", nil)
	}
	if count == 1 {
		// Telegram history does not expose random_id. Even an exact new match
		// might have been sent independently from another client.
		result.CandidateMessageID = candidate
		return result.fail("uncertain", "history_candidate_without_acknowledgement", nil)
	}
	return result.fail("uncertain", "no_correlated_message_in_recent_history", nil)
}
