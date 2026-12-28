package archivefetch

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

// RecoverySession provides an authenticated client and its verified owner.
type RecoverySession func(context.Context, func(context.Context, *tg.Client, int64) error) error

type RecoveryState struct {
	State  string `json:"state"`
	SHA256 string `json:"sha256,omitempty"`
	Size   *int64 `json:"size,omitempty"`
}
type RecoveryFile struct {
	MessageID int64         `json:"message_id"`
	Before    RecoveryState `json:"before"`
	Action    string        `json:"action"`
	After     RecoveryState `json:"after"`
	Reason    string        `json:"reason"`
}
type RecoveryResult struct {
	Results []RecoveryFile `json:"results"`
}

// Recover restores only existing, scoped stored observations. Each target commits independently.
func Recover(ctx context.Context, opts BackfillOptions, diagnostics io.Writer) (*RecoveryResult, error) {
	return RecoverWithSession(ctx, opts, RecoverySession(liveSession(opts.Options, diagnostics)))
}

// RecoverWithSession allows an authenticated substitute session for offline testing.
func RecoverWithSession(ctx context.Context, opts BackfillOptions, run RecoverySession) (*RecoveryResult, error) {
	username := strings.TrimPrefix(opts.Channel, "@")
	if strings.TrimSpace(opts.DB) == "" || strings.TrimSpace(opts.Account) == "" || !usernamePattern.MatchString(username) || opts.ChannelID <= 0 || len(opts.MessageIDs) == 0 || gotdconfig.ValidateExpectedOwner(opts.ExpectedOwner) != nil || run == nil {
		return nil, errors.New("archive recover requires --db, --account, --expect-owner, --channel, --channel-id and --message")
	}
	owner, err := strconv.ParseInt(opts.ExpectedOwner, 10, 64)
	if err != nil || owner <= 0 {
		return nil, errors.New("invalid expected owner")
	}
	for _, id := range opts.MessageIDs {
		if id <= 0 || id > math.MaxInt32 {
			return nil, errors.New("invalid message ID")
		}
	}
	result := &RecoveryResult{Results: []RecoveryFile{}}
	seen := map[int64]bool{}
	pending := false
	failed := false
	for _, id := range opts.MessageIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		f := RecoveryFile{MessageID: id, Before: RecoveryState{State: "unknown"}, After: RecoveryState{State: "unknown"}, Action: "none", Reason: "rolled_back"}
		target, e := archivedb.ReadRestoreTarget(ctx, opts.DB, opts.Account, username, opts.ChannelID, id, owner)
		if e != nil {
			failed = true
		} else {
			state, stateErr := recoveryState(ctx, opts.DB, target)
			if stateErr != nil {
				failed = true
				result.Results = append(result.Results, f)
				continue
			}
			f.Before = state
			f.After = state
			if target.State == "verified" {
				f.Reason = "already_restored"
			} else {
				f.Reason = "source_unavailable"
				f.Action = "restore"
				pending = true
			}
		}
		result.Results = append(result.Results, f)
	}
	if pending {
		ran := false
		sessionErr := run(ctx, func(ctx context.Context, api *tg.Client, actual int64) error {
			if actual != owner {
				return gotdconfig.ErrOwnerMismatch
			}
			channel, e := resolveChannel(ctx, api, username)
			if e != nil {
				return e
			}
			if channel.ChannelID != opts.ChannelID {
				return errors.New("channel mismatch")
			}
			ran = true
			for i := range result.Results {
				f := &result.Results[i]
				if f.Action != "restore" {
					continue
				}
				restored, e := restoreFile(ctx, api, channel, opts.Options, f.MessageID, owner, nil)
				if e != nil {
					failed = true
					f.Reason = restored.Reason
					if f.Reason == "rollback" || f.Reason == "" {
						f.Reason = "rolled_back"
					}
					continue
				}
				f.Reason = restored.Reason
				f.After.State = restored.After
				if f.Reason == "already_restored" {
					f.Action = "none"
				}
				if f.After.State == "verified" {
					target, e := archivedb.ReadRestoreTarget(ctx, opts.DB, opts.Account, username, opts.ChannelID, f.MessageID, owner)
					if e == nil {
						size := target.Size
						f.After.SHA256 = target.SHA256
						f.After.Size = &size
					}
				}
			}
			return nil
		})
		if sessionErr != nil || !ran {
			failed = true
		}
	}
	if failed {
		return result, errors.New("archive recovery incomplete")
	}
	return result, nil
}

// recoveryState describes the observed bytes, not the expected digest or size.
func recoveryState(ctx context.Context, path string, target archivedb.RestoreTarget) (RecoveryState, error) {
	state := RecoveryState{State: target.State}
	if target.State == "missing" {
		return state, nil
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return state, err
	}
	u := url.URL{Scheme: "file", Path: absolute, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return state, err
	}
	defer db.Close()
	var size int64
	var data []byte
	err = db.QueryRowContext(ctx, `SELECT length(data), CASE WHEN length(data)<=? THEN data END FROM blobs WHERE sha256=?`, archivedb.MaxAttachmentBytes, target.SHA256).Scan(&size, &data)
	if err != nil {
		return state, err
	}
	state.Size = &size
	if data != nil {
		hash := sha256.Sum256(data)
		state.SHA256 = hex.EncodeToString(hash[:])
	}
	return state, nil
}
