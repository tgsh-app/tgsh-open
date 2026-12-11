// Package archivefetch reads a public broadcast channel into a local SQLite archive.
package archivefetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

type Options struct {
	DB, Account, Channel, From, To, Timezone string
	Config, Proxy, ExpectedOwner             string
}

type runSession func(context.Context, func(context.Context, *tg.Client, int64) error) error

func Fetch(ctx context.Context, opts Options, diagnostics io.Writer) (archivedb.ImportResult, error) {
	return fetch(ctx, opts, func(ctx context.Context, read func(context.Context, *tg.Client, int64) error) error {
		client, err := gotdconfig.NewClient(ctx, opts.Config, opts.Account, opts.Proxy, floodWait(diagnostics, floodMargin))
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
	})
}

var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9_]*[A-Za-z][A-Za-z0-9_]*$`)

func fetch(ctx context.Context, opts Options, run runSession) (_ archivedb.ImportResult, err error) {
	if strings.TrimSpace(opts.DB) == "" {
		return archivedb.ImportResult{}, errors.New("archive fetch requires --db FILE")
	}
	username := strings.TrimPrefix(opts.Channel, "@")
	if !usernamePattern.MatchString(username) {
		return archivedb.ImportResult{}, errors.New("--channel must be a public channel username")
	}
	dates, err := parseDates(opts.From, opts.To, opts.Timezone)
	if err != nil {
		return archivedb.ImportResult{}, err
	}
	if err := gotdconfig.ValidateExpectedOwner(opts.ExpectedOwner); err != nil {
		return archivedb.ImportResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return archivedb.ImportResult{}, err
	}
	dir, err := os.MkdirTemp("", "tgsh-archive-fetch-")
	if err != nil {
		return archivedb.ImportResult{}, fmt.Errorf("create archive staging directory: %w", err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "export.json")

	var attempt *archivedb.FetchAttempt
	defer func() {
		if attempt == nil || err == nil {
			return
		}
		cancelled := ctx.Err() != nil
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if finishErr := attempt.Abort(cleanup, cancelled); finishErr != nil {
			err = errors.Join(err, fmt.Errorf("record unsuccessful archive fetch: %w", finishErr))
		}
	}()
	var completed bool
	var skipped int
	if err := run(ctx, func(ctx context.Context, api *tg.Client, ownerID int64) error {
		channel, err := resolveChannel(ctx, api, username)
		if err != nil {
			return err
		}
		attempt, err = archivedb.BeginFetch(ctx, opts.DB, archivedb.CoverageOptions{
			ChannelID: channel.ChannelID, CoverageScope: archivedb.CoverageScope{Account: opts.Account, OwnerID: ownerID},
			Window: archivedb.Window{From: opts.From, To: opts.To, Timezone: opts.Timezone},
		})
		if err != nil {
			return err
		}
		skipped, err = stageExport(ctx, api, channel, opts, username, dates, path)
		if err == nil {
			err = ctx.Err()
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

	result, err := attempt.Publish(ctx, path)
	if err != nil {
		return archivedb.ImportResult{}, err
	}
	result.SkippedService = skipped
	return result, nil
}

func resolveChannel(ctx context.Context, api *tg.Client, username string) (*tg.InputPeerChannel, error) {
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
