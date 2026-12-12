// Package messagerecent observes the visible tail of one Telegram conversation.
package messagerecent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

const maxLimit = 100

type Options struct {
	Account, Config, Proxy, ExpectedOwner string
	PeerType, PeerID                      string
	Limit                                 int
}

type peerID struct {
	Type string `json:"type"`
	ID   int64  `json:"id,string"`
}

type Observation struct {
	Account         string    `json:"account"`
	OwnerUserID     string    `json:"owner_user_id"`
	Peer            peerID    `json:"peer"`
	StartedAt       time.Time `json:"started_at"`
	FinishedAt      time.Time `json:"finished_at"`
	RequestedLimit  int       `json:"requested_limit"`
	ReturnedCount   int       `json:"returned_count"`
	StopReason      string    `json:"stop_reason"`
	NewestMessageID *int      `json:"newest_message_id"`
	OldestMessageID *int      `json:"oldest_message_id"`
	Messages        []message `json:"messages"`
}

func Read(ctx context.Context, opts Options, diagnostics io.Writer) (*Observation, error) {
	target, err := opts.target()
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	client, err := gotdconfig.NewClient(ctx, opts.Config, opts.Account, opts.Proxy, floodWait(diagnostics, time.Second))
	if err != nil {
		return nil, err
	}
	return observe(ctx, client, opts, target)
}

func (opts Options) target() (peerID, error) {
	if strings.TrimSpace(opts.Account) == "" {
		return peerID{}, errors.New("messages recent requires --account LABEL")
	}
	switch opts.PeerType {
	case "channel", "chat", "user":
	default:
		return peerID{}, errors.New("--peer-type must be channel, chat or user")
	}
	if !inventory.ValidID(opts.PeerID) {
		return peerID{}, errors.New("--peer-id must be a positive decimal inventory ID")
	}
	if opts.Limit < 1 || opts.Limit > maxLimit {
		return peerID{}, fmt.Errorf("--limit must be between 1 and %d", maxLimit)
	}
	if err := gotdconfig.ValidateExpectedOwner(opts.ExpectedOwner); err != nil {
		return peerID{}, err
	}
	id, _ := strconv.ParseInt(opts.PeerID, 10, 64) // ValidID checked the range and representation.
	return peerID{Type: opts.PeerType, ID: id}, nil
}

type connection interface {
	Run(context.Context, func(context.Context) error) error
	Self(context.Context) (*tg.User, error)
	API() *tg.Client
}

func observe(ctx context.Context, client connection, opts Options, target peerID) (*Observation, error) {
	var result *Observation
	err := client.Run(ctx, func(ctx context.Context) error {
		owner, err := gotdconfig.ConfirmOwner(ctx, client, opts.ExpectedOwner)
		if errors.Is(err, gotdconfig.ErrOwnerMismatch) {
			return fmt.Errorf("account %q: %w (got %s, expected %s)", opts.Account, err, owner, opts.ExpectedOwner)
		}
		if err != nil {
			return fmt.Errorf("account %q: %w", opts.Account, err)
		}
		api := client.API()
		ownerID, _ := strconv.ParseInt(owner, 10, 64) // ConfirmOwner returned a positive int64 ID.
		peer, err := resolvePeer(ctx, api, target, ownerID)
		if err != nil {
			return peerError(opts.Account, owner, target, err)
		}
		start := time.Now().UTC()
		messages, reason, err := readHistory(ctx, api, peer, target, ownerID, opts.Limit)
		if err != nil {
			return peerError(opts.Account, owner, target, err)
		}
		end := time.Now().UTC()
		if end.Before(start) {
			return errors.New("system clock moved backwards during history observation")
		}
		result = &Observation{
			Account: opts.Account, OwnerUserID: owner, Peer: target,
			StartedAt: start, FinishedAt: end,
			RequestedLimit: opts.Limit, ReturnedCount: len(messages), StopReason: reason, Messages: messages,
		}
		if len(messages) > 0 {
			result.NewestMessageID = &messages[0].ID
			result.OldestMessageID = &messages[len(messages)-1].ID
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if result == nil {
		return nil, errors.New("Telegram connection ended before reading recent messages")
	}
	return result, nil
}

func peerError(account, owner string, target peerID, err error) error {
	return fmt.Errorf("account %q (owner %s), %s %d: %w", account, owner, target.Type, target.ID, err)
}

func floodWait(diagnostics io.Writer, margin time.Duration) telegram.MiddlewareFunc {
	return func(next tg.Invoker) telegram.InvokeFunc {
		return func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
			for ctx.Err() == nil {
				err := next.Invoke(ctx, in, out)
				wait, ok := tgerr.AsFloodWait(err)
				if !ok {
					return err
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				delay := wait + margin
				if wait < 0 || delay < wait {
					return fmt.Errorf("invalid Telegram flood wait: %w", err)
				}
				if deadline, ok := ctx.Deadline(); ok && delay >= time.Until(deadline) {
					return fmt.Errorf("Telegram flood wait of %s exceeds remaining command timeout: %w", wait, err)
				}
				fmt.Fprintf(diagnostics, "Telegram requested a flood wait of %s; retrying within the timeout\n", wait)
				timer := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					timer.Stop()
				case <-timer.C:
				}
			}
			return ctx.Err()
		}
	}
}
