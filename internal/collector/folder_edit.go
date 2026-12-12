package collector

import (
	"context"
	"crypto/rand"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

const (
	folderEditPlanName     = "plan.json"
	folderEditClaimName    = "confirmation.json"
	folderEditAttemptName  = "attempt.json"
	folderEditReceiptName  = "receipt.json"
	folderEditVerifiedName = "verified.json"
)

type FolderEditOptions struct {
	Account, ExpectedOwner, Config, Proxy               string
	Action, PlanPath, Confirmation, FromPlan, AfterPlan string
	FolderID                                            int
	Peer                                                inventory.Key
}

type FolderEditResult struct {
	editTarget
	Status       string                  `json:"status"`
	Action       string                  `json:"action"`
	Confirmation string                  `json:"confirmation,omitempty"`
	Before       *folderEditMembership   `json:"before,omitempty"`
	Expected     *folderEditMembership   `json:"expected,omitempty"`
	Observed     *folderEditMembership   `json:"observed,omitempty"`
	Folder       *folderinventory.Folder `json:"folder,omitempty"`
	Reason       string                  `json:"reason,omitempty"`
	WriteReply   string                  `json:"write_reply,omitempty"`
	RetryAfter   int64                   `json:"retry_after_seconds,omitempty"`
}

type editTarget struct {
	Account  string        `json:"account"`
	Owner    string        `json:"owner_user_id"`
	FolderID int           `json:"folder_id"`
	Peer     inventory.Key `json:"peer"`
}

type folderEditPlan struct {
	editTarget
	Version int       `json:"version"`
	Path    string    `json:"plan_path"`
	Nonce   string    `json:"nonce"`
	Action  string    `json:"action"`
	Before  editState `json:"before"`
	After   editState `json:"after"`
}

type editRecord struct {
	Confirmation string `json:"confirmation"`
}

type editRunner func(context.Context, bool, func(context.Context, *tg.Client) error) error

func EditFolder(ctx context.Context, opts FolderEditOptions) (*FolderEditResult, error) {
	return editFolder(ctx, opts, func(ctx context.Context, write bool, call func(context.Context, *tg.Client) error) error {
		var client *telegram.Client
		var err error
		if write {
			client, err = gotdconfig.NewClientWithoutTimedResends(ctx, opts.Config, opts.Account, opts.Proxy, singleFolderEditEncoding())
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

func editFolder(ctx context.Context, opts FolderEditOptions, run editRunner) (*FolderEditResult, error) {
	if strings.TrimSpace(opts.Account) == "" || opts.Account == "all" ||
		strings.ContainsAny(opts.Account, "/\\") || !utf8.ValidString(opts.Account) {
		return nil, errors.New("--account must name one explicit user-session label")
	}
	if opts.ExpectedOwner == "" {
		return nil, errors.New("--expect-owner is required")
	}
	if err := gotdconfig.ValidateExpectedOwner(opts.ExpectedOwner); err != nil {
		return nil, err
	}
	if opts.FolderID <= 0 || opts.FolderID > math.MaxInt32 {
		return nil, errors.New("--folder requires a positive 32-bit folder ID")
	}
	switch opts.Peer.PeerType {
	case "user", "chat", "channel":
	default:
		return nil, errors.New("--peer-type requires user, chat or channel")
	}
	if !inventory.ValidID(opts.Peer.PeerID) {
		return nil, errors.New("--peer-id requires a positive decimal ID")
	}
	if opts.Action != "include" && opts.Action != "exclude" && opts.Action != "restore" {
		return nil, errors.New("--action requires include, exclude or restore")
	}
	if opts.Confirmation != "" && !planfile.ValidHex(opts.Confirmation, 32) {
		return nil, errors.New("--confirm requires the preview SHA256")
	}
	if opts.Action == "restore" && opts.Confirmation == "" {
		if opts.FromPlan == "" {
			return nil, errors.New("restore preview requires --from-plan")
		}
	} else if opts.FromPlan != "" || opts.AfterPlan != "" {
		return nil, errors.New("--from-plan and --after-plan are for restore preview")
	}
	path, err := canonicalFolderEditPath(opts.PlanPath)
	if err != nil {
		return nil, err
	}
	target := editTarget{Account: opts.Account, Owner: opts.ExpectedOwner, FolderID: opts.FolderID, Peer: opts.Peer}
	result := &FolderEditResult{editTarget: target, Action: opts.Action}
	if opts.Confirmation == "" {
		p := folderEditPlan{editTarget: target, Version: 1, Path: path, Nonce: rand.Text(), Action: opts.Action}
		return previewFolderEdit(ctx, run, opts, p, result)
	}
	root, p, digest, err := openFolderEditPlan(path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if p.editTarget != target || p.Action != opts.Action {
		return result.fail("refused", "plan_mismatch", nil), nil
	}
	if digest != opts.Confirmation {
		return result.fail("refused", "confirmation_mismatch", nil), nil
	}
	result.Before, result.Expected = plannedMembership(p.Before), plannedMembership(p.After)
	return confirmFolderEdit(ctx, run, root, p, digest, result), nil
}

func canonicalFolderEditPath(path string) (string, error) {
	canonical, err := planfile.CanonicalPath(path)
	if err != nil {
		return "", errors.New("plan path requires an existing parent directory")
	}
	for dir := canonical; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); !errors.Is(err, os.ErrNotExist) {
			return "", errors.New("keep folder edit plans outside Git checkouts")
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	return canonical, nil
}

func openFolderEditPlan(path string) (*os.Root, folderEditPlan, string, error) {
	var p folderEditPlan
	root, err := planfile.Open(path)
	if err != nil {
		return nil, p, "", errors.New("cannot open private folder edit plan")
	}
	digest, err := planfile.Read(root, folderEditPlanName, &p)
	if err != nil || p.Version != 1 || p.Nonce == "" || p.Path != path || !p.Before.valid() || !p.After.valid() ||
		p.Before.Remainder != p.After.Remainder || p.Before.Pinned != p.After.Pinned ||
		(p.Before.Pinned && p.Before != p.After) ||
		(p.Action != "restore" && p.After.rule() != p.Action) {
		root.Close()
		return nil, p, "", errors.New("invalid folder edit plan")
	}
	return root, p, digest, nil
}

func verifiedFolderEditPlan(path string, target editTarget) (folderEditPlan, error) {
	path, err := canonicalFolderEditPath(path)
	if err != nil {
		return folderEditPlan{}, err
	}
	root, p, digest, err := openFolderEditPlan(path)
	if err != nil {
		return p, err
	}
	defer root.Close()
	var record editRecord
	if _, err := planfile.Read(root, folderEditVerifiedName, &record); err != nil ||
		record.Confirmation != digest || p.editTarget != target {
		return p, errors.New("restore requires a verified plan for this account, folder and peer")
	}
	return p, nil
}

func previewFolderEdit(ctx context.Context, run editRunner, opts FolderEditOptions, p folderEditPlan, result *FolderEditResult) (*FolderEditResult, error) {
	if _, err := os.Lstat(p.Path); !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("--plan must name a new directory for preview")
	}
	var restoreFrom, restoreAfter folderEditPlan
	var expected *editState
	if p.Action == "restore" {
		var err error
		restoreFrom, err = verifiedFolderEditPlan(opts.FromPlan, p.editTarget)
		if err != nil {
			return nil, err
		}
		restoreAfter = restoreFrom
		if opts.AfterPlan != "" {
			restoreAfter, err = verifiedFolderEditPlan(opts.AfterPlan, p.editTarget)
			if err != nil {
				return nil, err
			}
		}
		if restoreFrom.Before.Remainder != restoreAfter.After.Remainder {
			return result.fail("conflict", "restore_rules_changed", nil), nil
		}
		expected = &restoreAfter.After
	}
	err := run(ctx, false, func(ctx context.Context, api *tg.Client) error {
		live, err := observeEdit(ctx, api, p.FolderID, p.Peer, p.Owner, expected)
		if err != nil {
			return err
		}
		p.Before, p.After = live.state, live.state
		folder := live.folder(p.Owner)
		result.Folder = &folder
		before := live.membership(live.filter, p.Before, p.Peer, p.Owner)
		result.Before = &before
		switch p.Action {
		case "include":
			if live.state.Include == 0 {
				p.After.editPositions = editPositions{Include: len(live.filter.IncludePeers) + 1}
			}
		case "exclude":
			if live.state.Exclude == 0 {
				p.After.editPositions = editPositions{Exclude: len(live.filter.ExcludePeers) + 1}
			}
		case "restore":
			p.After = restoreFrom.Before
		}
		candidate, err := p.candidate(live)
		if err != nil {
			return err
		}
		after := live.membership(candidate, p.After, p.Peer, p.Owner)
		result.Expected = &after
		if after.Membership == "unknown" {
			return errEditMembershipUnknown
		}
		return nil
	})
	if err != nil || result.Expected == nil {
		status := "refused"
		if editConflict(err, expected != nil) {
			status = "conflict"
		}
		return result.fail(status, "preview_failed", err), nil
	}
	digest, err := planfile.Create(p.Path, folderEditPlanName, p)
	if err != nil {
		return nil, errors.New("cannot save private folder edit plan")
	}
	result.Status, result.Confirmation = "preview", digest
	return result, nil
}

var errEditMembershipUnknown = errors.New("membership_unknown")

func (p folderEditPlan) candidate(live *editObservation) (*tg.DialogFilter, error) {
	if p.Before.Pinned && p.Before != p.After {
		return nil, errEditTargetPinned
	}
	if live.peer == nil {
		return nil, errEditPeerUnavailable
	}
	candidate, err := changeEditFilter(live.filter, p.Before.editPositions, p.After.editPositions, live.peer)
	if err != nil {
		return nil, err
	}
	proposed, err := snapshotEditFilter(candidate, p.Peer, p.Owner)
	if err != nil || proposed != p.After {
		return nil, errEditFilterShape
	}
	return candidate, nil
}

func plannedMembership(s editState) *folderEditMembership {
	m := &folderEditMembership{Rule: s.rule(), Pinned: s.Pinned, Membership: "unknown"}
	switch {
	case s.Exclude != 0:
		m.Membership, m.Evidence = "absent", "exclude"
	case s.Pinned:
		m.Membership, m.Evidence = "present", "pinned"
	case s.Include != 0:
		m.Membership, m.Evidence = "present", "include"
	}
	return m
}
