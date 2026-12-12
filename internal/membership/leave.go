package membership

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

type LeaveOptions struct {
	Account, ExpectedOwner, Config, Proxy    string
	PeerType, PeerID, PlanPath, Confirmation string
	InviteFile                               string
	AcceptNoReturn                           bool
}

type leaveTarget struct {
	inventory.Key
	Kind  string `json:"kind"`
	Title string `json:"title"`
}

type leaveReturn struct {
	Method   string `json:"method"`
	Username string `json:"username,omitempty"`
	Approval string `json:"approval,omitempty"`
}

const (
	returnPublic     = "public_username"
	returnInvite     = "private_invite"
	returnUnverified = "unverified"
)

type LeaveResult struct {
	Status             string       `json:"status"`
	Account            string       `json:"account"`
	OwnerUserID        string       `json:"owner_user_id,omitempty"`
	Target             *leaveTarget `json:"target,omitempty"`
	Confirmation       string       `json:"confirmation,omitempty"`
	Membership         string       `json:"membership,omitempty"`
	Return             *leaveReturn `json:"return_evidence,omitempty"`
	RequiresConsent    bool         `json:"requires_no_return_consent"`
	Reason             string       `json:"reason,omitempty"`
	RetryAfter         int64        `json:"retry_after_seconds,omitempty"`
	VerificationReason string       `json:"verification_reason,omitempty"`
}

type leavePlan struct {
	Operation         string      `json:"operation"`
	Version           int         `json:"version"`
	Path              string      `json:"plan_path"`
	Account           string      `json:"account"`
	Owner             string      `json:"owner_user_id"`
	Nonce             string      `json:"nonce"`
	Target            leaveTarget `json:"target"`
	Membership        string      `json:"membership"`
	Return            leaveReturn `json:"return_evidence"`
	InviteFingerprint string      `json:"invite_fingerprint,omitempty"`
}

type leaveClaim struct {
	Confirmation   string `json:"confirmation"`
	AcceptNoReturn bool   `json:"accept_no_return"`
}

type leaveSession func(context.Context, bool, func(context.Context, leaveAPI) error) error

func Leave(ctx context.Context, opts LeaveOptions) (*LeaveResult, error) {
	return leave(ctx, opts, func(ctx context.Context, write bool, call func(context.Context, leaveAPI) error) error {
		var client *telegram.Client
		var err error
		if write {
			client, err = gotdconfig.NewClientWithoutTimedResends(ctx, opts.Config, opts.Account, opts.Proxy, singleLeaveEncoding())
		} else {
			client, err = gotdconfig.NewClient(ctx, opts.Config, opts.Account, opts.Proxy)
		}
		if err != nil {
			return err
		}
		return client.Run(ctx, func(ctx context.Context) error {
			if _, err := gotdconfig.ConfirmOwner(ctx, client, opts.ExpectedOwner); err != nil {
				return err
			}
			return call(ctx, client.API())
		})
	})
}

func leave(ctx context.Context, opts LeaveOptions, run leaveSession) (*LeaveResult, error) {
	if strings.TrimSpace(opts.Account) == "" || opts.Account == "all" ||
		strings.ContainsAny(opts.Account, "/\\") || !utf8.ValidString(opts.Account) {
		return nil, errors.New("--account must name one explicit user-session label")
	}
	if !inventory.ValidID(opts.ExpectedOwner) {
		return nil, errors.New("--expect-owner must be a positive decimal user ID")
	}
	if (opts.PeerType != "channel" && opts.PeerType != "chat") || !inventory.ValidID(opts.PeerID) {
		return nil, errors.New("leave requires --peer-type channel or chat and a positive decimal --peer-id")
	}
	if opts.Confirmation != "" && !planfile.ValidHex(opts.Confirmation, 32) {
		return nil, errors.New("--confirm requires the preview SHA256")
	}
	if opts.AcceptNoReturn && opts.Confirmation == "" {
		return nil, errors.New("--accept-no-return requires --confirm")
	}
	path, err := leavePrivatePath(opts.PlanPath)
	if err != nil {
		return nil, errors.New("--plan must name a private directory outside the checkout with an existing parent")
	}
	var hash string
	if opts.InviteFile != "" {
		invitePath, err := leavePrivatePath(opts.InviteFile)
		if err != nil {
			return nil, errors.New("--invite-file must be outside the checkout")
		}
		link, err := readInvite(invitePath)
		if err != nil {
			return nil, err
		}
		hash = inviteHash(link)
		if containsInviteHash(opts.Account, hash) {
			return nil, errors.New("--account must name one explicit user-session label")
		}
	}
	key := inventory.Key{PeerType: opts.PeerType, PeerID: opts.PeerID}
	result := &LeaveResult{Account: opts.Account}
	if opts.Confirmation == "" {
		p := leavePlan{Operation: "leave", Version: 1, Path: path, Account: opts.Account, Owner: opts.ExpectedOwner,
			Nonce: rand.Text(), Target: leaveTarget{Key: key}}
		p.InviteFingerprint = leaveInviteFingerprint(p.Nonce, hash)
		return previewLeave(ctx, run, p, hash, result)
	}

	root, err := planfile.Open(path)
	if err != nil {
		return nil, errors.New("cannot open private leave plan")
	}
	defer root.Close()
	var p leavePlan
	digest, err := planfile.Read(root, planName, &p)
	if err != nil {
		return nil, errors.New("cannot read private leave plan")
	}
	if !p.valid() || p.Path != path || p.Account != opts.Account || p.Owner != opts.ExpectedOwner || p.Target.Key != key {
		return result.fail("refused", "plan_mismatch", nil), nil
	}
	if digest != opts.Confirmation {
		return result.fail("refused", "confirmation_mismatch", nil), nil
	}
	result.setPlan(p)
	if hash != "" && p.InviteFingerprint != leaveInviteFingerprint(p.Nonce, hash) {
		return result.fail("refused", "invite_file_mismatch", nil), nil
	}
	return confirmLeave(ctx, run, root, p, digest, hash, opts.AcceptNoReturn, result), nil
}

// Inspect only path ancestors. A Git checkout may have either a .git file
// (linked worktree or submodule) or directory, including above the current cwd.
func leavePrivatePath(raw string) (string, error) {
	path, err := planfile.CanonicalPath(raw)
	if err != nil {
		return "", err
	}
	parent := filepath.Dir(path)
	if info, err := os.Lstat(path); err == nil && info.IsDir() {
		parent = path
	}
	for dir := parent; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); !errors.Is(err, os.ErrNotExist) {
			return "", errors.New("path is inside a Git checkout or its location could not be verified")
		}
		if filepath.Dir(dir) == dir {
			return path, nil
		}
	}
}

func leaveInviteFingerprint(nonce, hash string) string {
	if hash == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(nonce + ":" + hash))
	return hex.EncodeToString(sum[:])
}

func (p leavePlan) requiresConsent() bool {
	return p.Membership == member && p.Return.Method == returnUnverified
}

func (p leavePlan) valid() bool {
	if p.Operation != "leave" || p.Version != 1 || p.Nonce == "" ||
		(p.Membership != member && p.Membership != notMember) ||
		(p.InviteFingerprint != "" && !planfile.ValidHex(p.InviteFingerprint, 32)) || p.Target.PeerID == "" ||
		!(target{PeerType: p.Target.PeerType, PeerID: p.Target.PeerID, Kind: p.Target.Kind, Title: p.Target.Title}).valid() {
		return false
	}
	switch p.Return.Method {
	case returnPublic:
		return p.Membership == member && p.Target.PeerType == "channel" && usernamePattern.MatchString(p.Return.Username) &&
			(p.Return.Approval == "required" || p.Return.Approval == "not_required")
	case returnInvite:
		return p.Membership == member && p.InviteFingerprint != "" && p.Return.Username == "" && p.Return.Approval == "unknown"
	case returnUnverified:
		return p.Return.Username == "" && p.Return.Approval == ""
	}
	return false
}

func previewLeave(ctx context.Context, run leaveSession, p leavePlan, hash string, result *LeaveResult) (*LeaveResult, error) {
	if _, err := os.Lstat(p.Path); !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("--plan must name a new directory for preview")
	}
	result.Membership = unknown
	err := run(ctx, false, func(ctx context.Context, api leaveAPI) error {
		owner, _ := strconv.ParseInt(p.Owner, 10, 64)
		live, err := p.observe(ctx, api, owner, hash, nil)
		if err != nil {
			return err
		}
		p.Target, p.Membership = live.target, live.state
		result.Membership = live.state
		result.OwnerUserID, result.Target = p.Owner, &p.Target
		if live.creator {
			return errLeaveCreator
		}
		p.Return = leaveReturn{Method: returnUnverified}
		if live.state == member {
			p.Return, err = live.returnEvidence(ctx, api, hash)
		}
		return err
	})
	if err != nil || !p.valid() {
		return result.fail("refused", "leave_preflight_failed", err), nil
	}
	digest, err := planfile.Create(p.Path, planName, p)
	if err != nil {
		return nil, errors.New("cannot save private leave plan")
	}
	result.Status, result.Confirmation = "preview", digest
	result.setPlan(p)
	return result, nil
}

func confirmLeave(ctx context.Context, run leaveSession, root *os.Root, p leavePlan, digest, hash string,
	acceptNoReturn bool, result *LeaveResult,
) *LeaveResult {
	var hint *tg.Channel
	var saved leaveClaim
	_, err := planfile.Read(root, claimName, &saved)
	expected := leaveClaim{Confirmation: digest, AcceptNoReturn: p.requiresConsent()}
	if errors.Is(err, os.ErrNotExist) {
		switch {
		case p.requiresConsent() && !acceptNoReturn:
			return result.fail("refused", "no_return_consent_required", nil)
		case !p.requiresConsent() && acceptNoReturn:
			return result.fail("refused", "unexpected_no_return_consent", nil)
		case p.InviteFingerprint != "" && hash == "":
			return result.fail("refused", "invite_file_required", nil)
		}
		_, err = planfile.Write(root, claimName, expected)
		if err == nil {
			hint, err = attemptLeave(ctx, run, root, p, digest, hash)
			if err != nil {
				verifyLeave(ctx, run, root, p, digest, hash, hint, result)
				return result.fail("uncertain", "leave_records_not_saved", nil)
			}
		} else if !errors.Is(err, os.ErrExist) {
			return result.fail("uncertain", "confirmation_not_saved", nil)
		}
		_, err = planfile.Read(root, claimName, &saved)
	}
	if err != nil || saved != expected {
		return result.fail("uncertain", "invalid_confirmation_record", nil)
	}
	return verifyLeave(ctx, run, root, p, digest, hash, hint, result)
}

func attemptLeave(ctx context.Context, run leaveSession, root *os.Root, p leavePlan, digest, hash string) (*tg.Channel, error) {
	// Reserve part of the command budget for a new session and membership read.
	if deadline, ok := ctx.Deadline(); ok {
		budget := time.Until(deadline)
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, budget-budget/3)
		defer cancel()
	}
	var hint *tg.Channel
	var outcome receipt
	var recordErr error
	owner, _ := strconv.ParseInt(p.Owner, 10, 64)
	err := run(ctx, true, func(ctx context.Context, api leaveAPI) error {
		live, err := p.observe(ctx, api, owner, hash, nil)
		hint = live.channel
		if err != nil {
			return err
		}
		if live.creator {
			return errLeaveCreator
		}
		if live.state == notMember {
			outcome.Status = "already_left"
			return nil
		}
		if live.state != member {
			return errParticipant
		}
		if p.Membership != member {
			return errLeaveMembershipChanged
		}
		evidence, err := live.returnEvidence(ctx, api, hash)
		if err != nil {
			return err
		}
		if evidence != p.Return {
			return errLeaveReturnChanged
		}
		// Check self again after checking return evidence.
		live, err = p.observe(ctx, api, owner, hash, hint)
		if err != nil {
			return err
		}
		if live.creator {
			return errLeaveCreator
		}
		if live.state == notMember {
			outcome.Status = "already_left"
			return nil
		}
		if live.state != member {
			return errParticipant
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		_, recordErr = planfile.Write(root, attemptName, claim{Confirmation: digest})
		if recordErr != nil {
			return recordErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		var reply tg.UpdatesClass
		if live.channel != nil {
			reply, err = api.ChannelsLeaveChannel(ctx, leaveInputChannel(live.channel))
		} else {
			id, _ := strconv.ParseInt(p.Target.PeerID, 10, 64)
			reply, err = api.MessagesDeleteChatUser(ctx, &tg.MessagesDeleteChatUserRequest{
				ChatID: id, UserID: &tg.InputUserSelf{}, RevokeHistory: false,
			})
		}
		outcome = leaveReceipt(reply, err)
		return nil
	})
	if recordErr != nil {
		return hint, recordErr
	}
	if outcome.Status == "" {
		outcome.Status = "refused"
		outcome.Reason, outcome.RetryAfter = leaveFailure("leave_preflight_failed", err)
	}
	outcome.Confirmation = digest
	_, err = planfile.Write(root, receiptName, outcome)
	return hint, err
}

func verifyLeave(ctx context.Context, run leaveSession, root *os.Root, p leavePlan, digest, hash string,
	hint *tg.Channel, result *LeaveResult,
) *LeaveResult {
	var outcome receipt
	_, receiptErr := planfile.Read(root, receiptName, &outcome)
	var tried claim
	_, attemptErr := planfile.Read(root, attemptName, &tried)
	attempted := attemptErr == nil

	result.Membership = unknown
	checkErr := run(ctx, false, func(ctx context.Context, api leaveAPI) error {
		owner, _ := strconv.ParseInt(p.Owner, 10, 64)
		live, err := p.observe(ctx, api, owner, hash, hint)
		if err == nil {
			result.Membership = live.state
		}
		return err
	})
	if checkErr != nil {
		result.Membership = unknown
		result.VerificationReason, _ = leaveFailure("membership_check_failed", checkErr)
	}
	switch {
	case (attempted && (tried.Confirmation != digest || p.Membership != member)) ||
		(!attempted && !errors.Is(attemptErr, os.ErrNotExist)):
		return result.fail("uncertain", "invalid_attempt_record", nil)
	case receiptErr == nil && !validLeaveReceipt(outcome, digest, attempted),
		receiptErr != nil && !errors.Is(receiptErr, os.ErrNotExist):
		return result.fail("uncertain", "invalid_leave_receipt", nil)
	case outcome.Status == "refused":
		result.Status, result.Reason, result.RetryAfter = outcome.Status, outcome.Reason, outcome.RetryAfter
	case checkErr != nil:
		return result.fail("uncertain", "membership_check_failed", checkErr)
	case result.Membership == notMember && attempted:
		result.Status, result.Reason = "left", "absence_observed_after_attempt"
	case result.Membership == notMember && outcome.Status == "already_left":
		result.Status = "already_left"
	case outcome.Status == "uncertain":
		return result.fail("uncertain", outcome.Reason, nil)
	default:
		return result.fail("uncertain", "leave_not_confirmed", nil)
	}
	return result
}

func (r *LeaveResult) setPlan(p leavePlan) {
	r.OwnerUserID, r.Target, r.Return = p.Owner, &p.Target, &p.Return
	r.RequiresConsent = p.requiresConsent()
}

func (r *LeaveResult) fail(status, reason string, err error) *LeaveResult {
	r.Status = status
	r.Reason, r.RetryAfter = leaveFailure(reason, err)
	return r
}
