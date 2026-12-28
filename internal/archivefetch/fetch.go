// Package archivefetch reads Telegram history into a local SQLite archive.
package archivefetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

type Options struct {
	DB, Account, Channel, From, To, Timezone string
	Config, Proxy, ExpectedOwner             string
	PeerType, PeerID                         string
	// ExpectedChannelID binds an update to a previously verified channel.
	// Zero leaves the existing update behavior unchanged.
	ExpectedChannelID int64
	clock             func() time.Time
}

func (opts Options) now() time.Time {
	if opts.clock != nil {
		return opts.clock()
	}
	return time.Now()
}

type runSession func(context.Context, func(context.Context, *tg.Client, int64) error) error

func Fetch(ctx context.Context, opts Options, diagnostics io.Writer) (archivedb.ImportResult, error) {
	return fetch(ctx, opts, liveSession(opts, diagnostics))
}

func liveSession(opts Options, diagnostics io.Writer) runSession {
	return archiveSession(opts, floodWait(diagnostics, floodMargin))
}

func archiveSession(opts Options, middleware telegram.Middleware) runSession {
	return func(ctx context.Context, read func(context.Context, *tg.Client, int64) error) error {
		client, err := gotdconfig.NewClient(ctx, opts.Config, opts.Account, opts.Proxy, middleware)
		if err != nil {
			return err
		}
		return client.Run(ctx, func(ctx context.Context) error {
			owner, err := gotdconfig.ConfirmOwner(ctx, client, opts.ExpectedOwner)
			if err != nil {
				return err
			}
			ownerID, err := strconv.ParseInt(owner, 10, 64)
			if err != nil {
				return err
			}
			return read(ctx, client.API(), ownerID)
		})
	}
}

var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9_]*[A-Za-z][A-Za-z0-9_]*$`)

func (opts Options) target(ctx context.Context, command string) (string, dateRange, error) {
	if strings.TrimSpace(opts.DB) == "" {
		return "", dateRange{}, fmt.Errorf("archive %s requires --db FILE", command)
	}
	username := strings.TrimPrefix(opts.Channel, "@")
	if !usernamePattern.MatchString(username) {
		return "", dateRange{}, errors.New("--channel must be a public channel username")
	}
	dates, err := opts.dates(ctx)
	return username, dates, err
}

func (opts Options) dates(ctx context.Context) (dateRange, error) {
	dates, err := parseDates(opts.From, opts.To, opts.Timezone)
	if err != nil {
		return dateRange{}, err
	}
	if err := gotdconfig.ValidateExpectedOwner(opts.ExpectedOwner); err != nil {
		return dateRange{}, err
	}
	return dates, ctx.Err()
}

func (opts Options) coverage(channelID, ownerID int64) archivedb.CoverageOptions {
	return archivedb.CoverageOptions{
		ChannelID:     channelID,
		CoverageScope: archivedb.CoverageScope{Account: opts.Account, OwnerID: ownerID},
		Window:        archivedb.Window{From: opts.From, To: opts.To, Timezone: opts.Timezone},
	}
}

func fetch(ctx context.Context, opts Options, run runSession) (_ archivedb.ImportResult, err error) {
	var target dialogPeer
	var username string
	var dates dateRange
	if opts.PeerType != "" || opts.PeerID != "" {
		target, dates, err = opts.dialogTarget(ctx, "fetch")
	} else {
		username, dates, err = opts.target(ctx, "fetch")
	}
	if err != nil {
		return archivedb.ImportResult{}, err
	}
	var stage *stagedFetch
	defer func() {
		if stage != nil {
			err = stage.cleanup(ctx, err)
		}
	}()
	var completed bool
	if err := run(ctx, func(ctx context.Context, api *tg.Client, ownerID int64) error {
		if opts.ExpectedOwner != "" && strconv.FormatInt(ownerID, 10) != opts.ExpectedOwner {
			return gotdconfig.ErrOwnerMismatch
		}
		var err error
		stage, err = newStagedFetch()
		if err != nil {
			return err
		}
		var peer tg.InputPeerClass
		scope := opts.coverage(0, ownerID)
		name := username
		if target.id == 0 {
			channel, err := resolveChannel(ctx, api, username)
			if err != nil {
				return err
			}
			peer, scope.ChannelID = channel, channel.ChannelID
		} else {
			name = target.String()
			if target.kind == "user" {
				scope.DialogID, err = archivedb.NewDialogID(ownerID, target.id)
				if err != nil {
					return err
				}
				if err := stage.begin(ctx, opts.DB, scope, opts.now()); err != nil {
					return err
				}
			} else {
				scope.ChannelID = target.archiveID()
			}
			peer, err = resolveDialog(ctx, api, target, ownerID)
			if err != nil {
				return err
			}
		}
		err = stage.read(ctx, api, peer, opts.DB, scope, name, dates, opts.now)
		if target.id != 0 && target.kind != "user" {
			err = groupAccessError(err)
		}
		completed = err == nil
		return err
	}); err != nil {
		return archivedb.ImportResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return archivedb.ImportResult{}, err
	}
	if !completed {
		return archivedb.ImportResult{}, errors.New("Telegram connection ended before the archive fetch completed")
	}

	return stage.publish(ctx)
}

func resolveChannel(ctx context.Context, api *tg.Client, username string) (*tg.InputPeerChannel, error) {
	return resolvePublic(ctx, api, username, 0)
}

func resolvePublic(ctx context.Context, api *tg.Client, username string, expected int64) (*tg.InputPeerChannel, error) {
	result, err := api.ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{Username: username})
	if err != nil {
		return nil, fmt.Errorf("contacts.resolveUsername: %w", err)
	}
	if result == nil {
		return nil, errors.New("empty username resolution result")
	}
	peer, ok := result.Peer.(*tg.PeerChannel)
	if !ok || peer == nil || peer.ChannelID <= 0 {
		return nil, errors.New("username did not resolve to a public broadcast channel")
	}
	if expected != 0 {
		if peer.ChannelID != expected {
			return nil, errHistoryPeerMismatch
		}
		if err := checkBroadcast(result.Chats, expected); err != nil {
			return nil, err
		}
	}
	for _, entry := range result.Chats {
		channel, ok := entry.(*tg.Channel)
		if !ok || channel == nil || channel.ID != peer.ChannelID {
			continue
		}
		public := strings.EqualFold(channel.Username, username)
		for _, alias := range channel.Usernames {
			public = public || (alias.Active && strings.EqualFold(alias.Username, username))
		}
		if channel.Broadcast && !channel.Megagroup && !channel.Min && public && channel.AccessHash != 0 {
			return &tg.InputPeerChannel{ChannelID: channel.ID, AccessHash: channel.AccessHash}, nil
		}
		break
	}
	return nil, errors.New("username did not resolve to an accessible public broadcast channel")
}
