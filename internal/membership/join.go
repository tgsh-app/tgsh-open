// Package membership previews, confirms and checks a single Telegram join.
package membership

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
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

const (
	planName    = "plan.json"
	claimName   = "confirmation.json"
	attemptName = "attempt.json"
	receiptName = "receipt.json"
	peerName    = "peer.json"
)

type Options struct {
	Account, ExpectedOwner, Config, Proxy string
	PlanPath, Confirmation, Username      string
	Private                               bool
	InviteFile                            string
}

type Result struct {
	Status       string  `json:"status"`
	Account      string  `json:"account"`
	OwnerUserID  string  `json:"owner_user_id,omitempty"`
	Username     string  `json:"username,omitempty"`
	Target       *target `json:"target,omitempty"`
	Identity     string  `json:"identity,omitempty"`
	Confirmation string  `json:"confirmation,omitempty"`
	Membership   string  `json:"membership,omitempty"`
	Reason       string  `json:"reason,omitempty"`
	RetryAfter   int64   `json:"retry_after_seconds,omitempty"`
}

type plan struct {
	Version  int    `json:"version"`
	Path     string `json:"plan_path"`
	Account  string `json:"account"`
	Owner    string `json:"owner_user_id"`
	Username string `json:"username,omitempty"`
	Invite   string `json:"invite_link,omitempty"`
	Nonce    string `json:"nonce"`
	Target   target `json:"target"`
}

type claim struct {
	Confirmation string `json:"confirmation"`
}

type targetRecord struct {
	Confirmation string `json:"confirmation"`
	Target       target `json:"target"`
}

type receipt struct {
	Confirmation string `json:"confirmation"`
	Status       string `json:"status"`
	Reason       string `json:"reason,omitempty"`
	RetryAfter   int64  `json:"retry_after_seconds,omitempty"`
}

type sessionRunner func(context.Context, bool, func(context.Context, telegramAPI) error) error

func Join(ctx context.Context, opts Options) (*Result, error) {
	return join(ctx, opts, func(ctx context.Context, write bool, f func(context.Context, telegramAPI) error) error {
		var client *telegram.Client
		var err error
		if write {
			client, err = gotdconfig.NewClientWithoutTimedResends(ctx, opts.Config, opts.Account, opts.Proxy, singleJoinEncoding())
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
			return f(ctx, client.API())
		})
	})
}

func join(ctx context.Context, opts Options, run sessionRunner) (*Result, error) {
	if strings.TrimSpace(opts.Account) == "" || opts.Account == "all" ||
		strings.ContainsAny(opts.Account, "/\\") || !utf8.ValidString(opts.Account) {
		return nil, errors.New("--account must name one explicit user-session label")
	}
	if !inventory.ValidID(opts.ExpectedOwner) {
		return nil, errors.New("--expect-owner must be a positive decimal user ID")
	}
	if opts.Confirmation != "" && !planfile.ValidHex(opts.Confirmation, 32) {
		return nil, errors.New("--confirm requires the preview SHA256")
	}
	username := strings.ToLower(strings.TrimPrefix(opts.Username, "@"))
	if opts.Private {
		if opts.Username != "" || (opts.InviteFile == "") == (opts.Confirmation == "") {
			return nil, errors.New("join-invite requires --invite-file for preview or --confirm for confirmation")
		}
	} else if !usernamePattern.MatchString(username) || opts.InviteFile != "" {
		return nil, errors.New("join requires one public --username")
	}
	path, err := planfile.CanonicalPath(opts.PlanPath)
	if err != nil {
		return nil, errors.New("--plan must name a directory with an existing parent")
	}
	result := &Result{Account: opts.Account, Username: username}
	if opts.Confirmation == "" {
		p := plan{Version: 1, Path: path, Account: opts.Account, Owner: opts.ExpectedOwner,
			Username: username, Nonce: rand.Text()}
		if opts.Private {
			p.Invite, err = readInvite(opts.InviteFile)
			if err != nil {
				return nil, err
			}
			if strings.Contains(p.Account, inviteHash(p.Invite)) {
				return nil, errors.New("--account must name one explicit user-session label")
			}
		}
		return preview(ctx, run, p, result)
	}

	root, err := planfile.Open(path)
	if err != nil {
		return nil, errors.New("cannot open private join plan")
	}
	defer root.Close()
	var p plan
	digest, err := planfile.Read(root, planName, &p)
	if err != nil {
		return nil, errors.New("cannot read private join plan")
	}
	hash := inviteHash(p.Invite)
	if hash != "" && (strings.Contains(opts.Account, hash) || strings.Contains(username, hash)) {
		return nil, errors.New("--account must name one explicit user-session label")
	}
	if p.Version != 1 || p.Nonce == "" || p.Path != path || p.Account != opts.Account || p.Owner != opts.ExpectedOwner ||
		p.Username != username || (p.Invite != "") != opts.Private ||
		(opts.Private && hash == "") || (!opts.Private && p.Target.PeerID == "") ||
		!p.Target.valid() {
		return result.fail("refused", "plan_mismatch", nil), nil
	}
	if digest != opts.Confirmation {
		return result.fail("refused", "confirmation_mismatch", nil), nil
	}
	result.OwnerUserID = p.Owner
	result.setTarget(p.Target)
	return confirm(ctx, run, root, p, digest, result)
}

func preview(ctx context.Context, run sessionRunner, p plan, result *Result) (*Result, error) {
	if _, err := os.Lstat(p.Path); !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("--plan must name a new directory for preview")
	}
	var live resolved
	err := run(ctx, false, func(ctx context.Context, api telegramAPI) error {
		var err error
		live, err = p.resolve(ctx, api)
		if err != nil {
			return err
		}
		if live.channel != nil {
			// A slow membership read should still leave time to return the preview.
			if deadline, ok := ctx.Deadline(); ok {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, time.Until(deadline)/2)
				defer cancel()
			}
			owner, _ := strconv.ParseInt(p.Owner, 10, 64)
			live.state, _ = live.membership(ctx, api, owner)
		}
		return nil
	})
	if err != nil || !live.target.valid() {
		return result.fail("refused", "target_check_failed", err), nil
	}
	p.Target = live.target
	digest, err := planfile.Create(p.Path, planName, p)
	if err != nil {
		return nil, errors.New("cannot save private join plan")
	}
	result.Status, result.OwnerUserID, result.Confirmation = "preview", p.Owner, digest
	result.Membership = live.state
	result.setTarget(p.Target)
	return result, nil
}

func confirm(ctx context.Context, run sessionRunner, root *os.Root, p plan, digest string, result *Result) (*Result, error) {
	var saved claim
	_, err := planfile.Read(root, claimName, &saved)
	if errors.Is(err, os.ErrNotExist) {
		_, err = planfile.Write(root, claimName, claim{Confirmation: digest})
		if err == nil {
			if err := makeAttempt(ctx, run, root, p, digest); err != nil {
				return result.fail("uncertain", "join_records_not_saved", nil), nil
			}
		} else if !errors.Is(err, os.ErrExist) {
			return result.fail("uncertain", "confirmation_not_saved", nil), nil
		}
		_, err = planfile.Read(root, claimName, &saved)
	}
	if err != nil || saved.Confirmation != digest {
		return result.fail("uncertain", "invalid_confirmation_record", nil), nil
	}
	return verify(ctx, run, root, p, digest, result), nil
}

func makeAttempt(ctx context.Context, run sessionRunner, root *os.Root, p plan, digest string) error {
	// Leave part of the CLI budget for a fresh read even if the write times out.
	if deadline, ok := ctx.Deadline(); ok {
		budget := time.Until(deadline)
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, budget-budget/3)
		defer cancel()
	}
	owner, _ := strconv.ParseInt(p.Owner, 10, 64)
	var outcome receipt
	var recordErr error
	err := run(ctx, true, func(ctx context.Context, api telegramAPI) error {
		live, err := p.resolve(ctx, api)
		if err != nil {
			return err
		}
		if !p.Target.matches(live.target) {
			return errRetargeted
		}
		if p.Target.PeerID == "" && live.PeerID != "" {
			if err := bindPeer(root, digest, p.Target, live.target); err != nil {
				return err
			}
		}
		state, err := live.membership(ctx, api, owner)
		if err != nil {
			return err
		}
		if state == member {
			outcome.Status = "already_member"
			return nil
		}
		if state != notMember || live.Approval != p.Target.Approval {
			return errRetargeted
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		_, recordErr = planfile.Write(root, attemptName, targetRecord{Confirmation: digest, Target: live.target})
		if recordErr != nil {
			return recordErr
		}
		if err := ctx.Err(); err != nil {
			outcome = receipt{Status: "refused", Reason: "interrupted_before_join"}
			return err
		}
		var reply tg.MessagesChatInviteJoinResultClass
		if p.Invite != "" {
			reply, err = api.MessagesImportChatInvite(ctx, inviteHash(p.Invite))
		} else {
			reply, err = api.ChannelsJoinChannel(ctx, live.channel)
		}
		outcome = joinReceipt(reply, err)
		return nil
	})
	if recordErr != nil {
		return recordErr
	}
	if outcome.Status == "" {
		outcome = receipt{Status: "refused"}
		outcome.Reason, outcome.RetryAfter = failure("join_preflight_failed", err)
	}
	outcome.Confirmation = digest
	_, err = planfile.Write(root, receiptName, outcome)
	return err
}

func verify(ctx context.Context, run sessionRunner, root *os.Root, p plan, digest string, result *Result) *Result {
	var outcome receipt
	_, receiptErr := planfile.Read(root, receiptName, &outcome)
	var tried targetRecord
	_, err := planfile.Read(root, attemptName, &tried)
	attempted := err == nil
	if (attempted && (tried.Confirmation != digest || !tried.Target.valid() || !p.Target.matches(tried.Target))) ||
		(!attempted && !errors.Is(err, os.ErrNotExist)) {
		return result.fail("uncertain", "invalid_attempt_record", nil)
	}
	expected := p.Target
	if attempted {
		expected = tried.Target
	}
	// If a read of an ordinary invite later disclosed an ID, keep using it.
	if expected.PeerID == "" {
		bound, err := readBoundPeer(root, digest, expected)
		if err == nil {
			expected = bound
		} else if !errors.Is(err, os.ErrNotExist) {
			return result.fail("uncertain", "invalid_peer_record", nil)
		}
	}
	result.setTarget(expected)
	if receiptErr == nil {
		if !outcome.valid(digest, attempted) {
			return result.fail("uncertain", "invalid_join_receipt", nil)
		}
	} else if !errors.Is(receiptErr, os.ErrNotExist) {
		return result.fail("uncertain", "invalid_join_receipt", nil)
	}
	owner, _ := strconv.ParseInt(p.Owner, 10, 64)
	result.Membership = unknown
	checkErr := run(ctx, false, func(ctx context.Context, api telegramAPI) error {
		live, err := p.resolve(ctx, api)
		if err != nil {
			return err
		}
		if !expected.matches(live.target) {
			return errRetargeted
		}
		if expected.PeerID == "" && live.PeerID != "" {
			if err := bindPeer(root, digest, expected, live.target); err != nil {
				return err
			}
		}
		result.setTarget(live.target)
		result.Membership, err = live.membership(ctx, api, owner)
		return err
	})
	switch {
	case outcome.Status == "refused":
		result.Status, result.Reason, result.RetryAfter = outcome.Status, outcome.Reason, outcome.RetryAfter
	case result.Membership == member && checkErr == nil:
		result.Status = "already_member"
		if attempted && outcome.Status != "already_member" {
			result.Status = "joined"
			result.Reason = "membership_observed_after_attempt"
		}
	case outcome.Status == "requested":
		result.Status, result.Reason = "requested", "request_acknowledged"
	case checkErr != nil:
		return result.fail("uncertain", "membership_check_failed", checkErr)
	case outcome.Status == "uncertain":
		return result.fail("uncertain", outcome.Reason, nil)
	default:
		return result.fail("uncertain", "membership_not_confirmed", nil)
	}
	return result
}

func readBoundPeer(root *os.Root, digest string, expected target) (target, error) {
	var saved targetRecord
	if _, err := planfile.Read(root, peerName, &saved); err != nil {
		return target{}, err
	}
	if saved.Confirmation != digest || saved.Target.PeerID == "" || !saved.Target.valid() || !expected.matches(saved.Target) {
		return target{}, errTarget
	}
	return saved.Target, nil
}

func bindPeer(root *os.Root, digest string, expected, live target) error {
	_, err := planfile.Write(root, peerName, targetRecord{Confirmation: digest, Target: live})
	if !errors.Is(err, os.ErrExist) {
		return err
	}
	bound, err := readBoundPeer(root, digest, expected)
	if err != nil {
		return err
	}
	if !bound.matches(live) {
		return errRetargeted
	}
	return nil
}

func (r *Result) setTarget(t target) {
	r.Target = &t
	r.Identity = "peer_id"
	if t.PeerID == "" {
		r.Identity = "invite_bound"
	}
}

func (r *Result) fail(status, reason string, err error) *Result {
	r.Status = status
	r.Reason, r.RetryAfter = failure(reason, err)
	return r
}
