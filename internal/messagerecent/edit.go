package messagerecent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

type EditOptions struct {
	Account, Config, Proxy, ExpectedOwner string
	PeerType, PeerID, MessageID, PlanPath string
	Confirmation                          string
}

type EditResult struct {
	Status         string `json:"status"`
	Account        string `json:"account"`
	OwnerUserID    string `json:"owner_user_id,omitempty"`
	Peer           peerID `json:"peer"`
	MessageID      int    `json:"message_id"`
	SavedMessages  bool   `json:"saved_messages"`
	Confirmation   string `json:"confirmation,omitempty"`
	Reason         string `json:"reason,omitempty"`
	RetryAfterSecs int64  `json:"retry_after_seconds,omitempty"`
}

type editTexts struct {
	ExpectedOld string `json:"expected_old_text"`
	Replacement string `json:"replacement_text"`
}

type editPlan struct {
	Version   int    `json:"version"`
	Kind      string `json:"kind"`
	Path      string `json:"plan_path"`
	Account   string `json:"account"`
	Owner     string `json:"owner_user_id"`
	Peer      peerID `json:"peer"`
	MessageID int    `json:"message_id"`
	editTexts
}

type editIntent struct {
	Confirmation string `json:"confirmation"`
}

type editRejection struct {
	Confirmation   string `json:"confirmation"`
	Reason         string `json:"reason"`
	RetryAfterSecs int64  `json:"retry_after_seconds,omitempty"`
}

// Edit previews, attempts, or verifies one persistent text message edit plan.
func Edit(ctx context.Context, opts EditOptions, input io.Reader) (*EditResult, error) {
	return edit(ctx, opts, input, func(ctx context.Context) (connection, error) {
		return gotdconfig.NewClient(ctx, opts.Config, opts.Account, opts.Proxy)
	})
}

func edit(ctx context.Context, opts EditOptions, input io.Reader, connect sendConnection) (*EditResult, error) {
	if strings.TrimSpace(opts.Account) == "" || opts.Account == "all" ||
		strings.ContainsAny(opts.Account, "/\\") || !utf8.ValidString(opts.Account) {
		return nil, errors.New("--account must name one explicit user-session label")
	}
	if !inventory.ValidID(opts.ExpectedOwner) {
		return nil, errors.New("--expect-owner must be a positive decimal user ID")
	}
	if opts.PeerType != "user" || !inventory.ValidID(opts.PeerID) {
		return nil, errors.New("messages edit requires --peer-type user and a positive decimal --peer-id")
	}
	id, err := strconv.ParseInt(opts.MessageID, 10, 32)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != opts.MessageID {
		return nil, errors.New("--message-id must be a positive signed 32-bit decimal message ID")
	}
	if opts.Confirmation != "" && !planfile.ValidHex(opts.Confirmation, 32) {
		return nil, errors.New("--confirm requires the preview SHA256")
	}
	path, err := planfile.CanonicalPath(opts.PlanPath)
	if err != nil {
		return nil, err
	}
	peer, _ := strconv.ParseInt(opts.PeerID, 10, 64)
	owner, _ := strconv.ParseInt(opts.ExpectedOwner, 10, 64)
	target := peerID{Type: "user", ID: peer}
	plan := editPlan{
		Version: 1, Kind: "edit", Path: path, Account: opts.Account,
		Owner: opts.ExpectedOwner, Peer: target, MessageID: int(id),
	}
	result := &EditResult{Account: opts.Account, Peer: target, MessageID: int(id), SavedMessages: owner == peer}
	dialog := sendDialog{connect: connect, target: target, owner: owner, expectedOwner: opts.ExpectedOwner}
	if opts.Confirmation == "" {
		return previewEdit(ctx, input, plan, dialog, result)
	}
	root, err := planfile.Open(path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var saved editPlan
	digest, err := planfile.Read(root, sendPlanFile, &saved)
	if err != nil {
		return nil, err
	}
	plan.editTexts = saved.editTexts
	if saved != plan || !saved.editTexts.valid() {
		return result.fail("refused", "plan_mismatch", nil), nil
	}
	if digest != opts.Confirmation {
		return result.fail("refused", "confirmation_mismatch", nil), nil
	}
	return applyEdit(ctx, root, saved, digest, dialog, result), nil
}

func previewEdit(ctx context.Context, input io.Reader, plan editPlan, dialog sendDialog, result *EditResult) (*EditResult, error) {
	if _, err := os.Lstat(plan.Path); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("--plan must name a new directory for preview")
	}
	texts, err := readEditTexts(input)
	if err != nil {
		return nil, err
	}
	plan.editTexts = texts
	var checked bool
	err = dialog.run(ctx, func(ctx context.Context, api *tg.Client, _ tg.InputPeerClass) error {
		err := checkOldEditText(ctx, api, plan, dialog.owner)
		checked = err == nil
		return err
	})
	if err != nil || !checked {
		return result.fail("refused", "edit_preflight_failed", err), nil
	}
	digest, err := planfile.Create(plan.Path, sendPlanFile, plan)
	if err != nil {
		return nil, err
	}
	result.Status, result.OwnerUserID, result.Confirmation = "preview", plan.Owner, digest
	return result, nil
}

func readEditTexts(input io.Reader) (editTexts, error) {
	const maxInput = 128 * 1024
	var texts editTexts
	if input == nil {
		return texts, errors.New("preview requires edit JSON on stdin")
	}
	raw, err := io.ReadAll(io.LimitReader(input, maxInput+1))
	if err != nil || len(raw) > maxInput || !utf8.Valid(raw) {
		return texts, errors.New("cannot read edit JSON from stdin (128 KiB UTF-8 limit)")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&texts) != nil || decoder.Decode(new(any)) != io.EOF || !texts.valid() {
		return texts, errors.New("stdin must be one JSON object with different nonblank expected_old_text and replacement_text strings of up to 4096 characters each")
	}
	return texts, nil
}

func (t editTexts) valid() bool {
	return validSendText(t.ExpectedOld) && validSendText(t.Replacement) && t.ExpectedOld != t.Replacement
}

func applyEdit(ctx context.Context, root *os.Root, plan editPlan, digest string, dialog sendDialog, result *EditResult) *EditResult {
	intent, err := loadEditIntent(root, digest)
	if errors.Is(err, os.ErrNotExist) {
		// Leave time for a fresh read even if the edit request reaches its deadline.
		attemptCtx := ctx
		cancel := func() {}
		if deadline, ok := ctx.Deadline(); ok {
			budget := time.Until(deadline)
			attemptCtx, cancel = context.WithTimeout(ctx, budget-budget/3)
		}
		attemptErr := dialog.run(attemptCtx, func(ctx context.Context, api *tg.Client, peer tg.InputPeerClass) error {
			return attemptEdit(ctx, root, plan, digest, api, peer, dialog.owner)
		})
		cancel()
		intent, err = loadEditIntent(root, digest)
		if errors.Is(err, os.ErrNotExist) {
			return result.fail("refused", "edit_preflight_failed", attemptErr)
		}
	}
	if err != nil {
		return result.fail("uncertain", "invalid_edit_intent", nil)
	}
	return verifyEdit(ctx, root, plan, intent, dialog, result)
}

func loadEditIntent(root *os.Root, digest string) (editIntent, error) {
	var intent editIntent
	_, err := planfile.Read(root, sendIntentFile, &intent)
	if err == nil && intent.Confirmation != digest {
		err = errors.New("mismatched edit intent")
	}
	return intent, err
}

func (r *EditResult) fail(status, reason string, err error) *EditResult {
	r.Status = status
	var targetError editTargetError
	switch {
	case errors.As(err, &targetError):
		r.Reason = string(targetError)
	case err != nil:
		r.Reason, r.RetryAfterSecs = messageFailure(reason, 0, err)
	default:
		r.Reason = reason
	}
	return r
}
