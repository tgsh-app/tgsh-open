package archivefetch

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

const pageSize = 100

var errHistoryPeerMismatch = errors.New("messages.getHistory returned inconsistent message order or identity")

type datedMessage interface {
	GetID() int
	GetDate() int
	GetPeerID() tg.PeerClass
}

func asDatedMessage(row tg.MessageClass) datedMessage {
	switch m := row.(type) {
	case *tg.Message:
		if m != nil {
			return m
		}
	case *tg.MessageService:
		if m != nil {
			return m
		}
	}
	return nil
}

func readHistory(ctx context.Context, api *tg.Client, peer tg.InputPeerClass, owner int64, dialog archivedb.DialogID,
	dates dateRange, visit func(*tg.Message, string) error) (int, error) {
	var target dialogPeer
	switch p := peer.(type) {
	case *tg.InputPeerChannel:
		target = dialogPeer{"channel", p.ChannelID}
	case *tg.InputPeerChat:
		target = dialogPeer{"chat", p.ChatID}
	case *tg.InputPeerUser:
		target = dialogPeer{"user", p.UserID}
		if p.UserID == owner {
			return 0, errors.New("archive history requires InputPeerSelf for Saved Messages")
		}
	case *tg.InputPeerSelf:
		target = dialogPeer{"user", owner}
	default:
		return 0, errors.New("unsupported archive history peer")
	}
	if target.kind == "user" {
		id, err := archivedb.NewDialogID(owner, target.id)
		if err != nil || id != dialog {
			return 0, errors.New("private history peer does not match the authorized archive dialog")
		}
	} else if dialog != "" {
		return 0, errors.New("private history requires a user peer")
	}
	if dates.start >= dates.end {
		return 0, ctx.Err()
	}
	req := &tg.MessagesGetHistoryRequest{Peer: peer, OffsetDate: dates.end, Limit: pageSize}
	lastID, lastDate := 0, math.MaxInt32
	skipped := 0
	for ctx.Err() == nil {
		page, err := api.MessagesGetHistory(ctx, req)
		if err != nil {
			if target.kind == "user" && tgerr.Is(err, "PEER_ID_INVALID", "FROZEN_PARTICIPANT_MISSING") {
				err = fmt.Errorf("%w: %w", ErrAccessDenied, err)
			}
			return 0, fmt.Errorf("messages.getHistory: %w", err)
		}
		rows, err := messageRows(page, "messages.getHistory", pageSize)
		if err != nil {
			return 0, err
		}
		if _, channelPage := page.(*tg.MessagesChannelMessages); channelPage && target.kind != "channel" {
			return 0, errors.New("messages.getHistory returned a channel response for a non-channel peer")
		}
		if res, ok := page.(interface{ MapChats() tg.ChatClassArray }); ok {
			if _, denied := (dialogPage{chats: res.MapChats()}).input(target, 0); denied {
				return 0, fmt.Errorf("%w: %s is forbidden in history", ErrAccessDenied, target)
			}
		}
		if len(rows) == 0 {
			return skipped, nil
		}
		for _, row := range rows {
			entry := asDatedMessage(row)
			if entry == nil {
				return 0, errors.New("messages.getHistory returned an empty or unsupported message")
			}
			id, date := entry.GetID(), entry.GetDate()
			if telegramPeer(entry.GetPeerID()) != target {
				return 0, errHistoryPeerMismatch
			}
			if id <= 0 || id > math.MaxInt32 || date <= 0 || date > lastDate || (lastID != 0 && id >= lastID) {
				return 0, errors.New("messages.getHistory returned inconsistent message order or identity")
			}
			lastID, lastDate = id, date
			inWindow := date >= dates.start && date < dates.end
			switch msg := row.(type) {
			case *tg.MessageService:
				if inWindow {
					skipped++
				}
			case *tg.Message:
				var direction string
				if target.kind == "user" {
					direction, err = privateDirection(msg, target, owner)
					if err != nil {
						return 0, err
					}
				}
				if inWindow {
					if err := visit(msg, direction); err != nil {
						return 0, err
					}
				}
			}
		}
		if lastDate < dates.start {
			return skipped, nil
		}
		// The exclusive ID offset preserves posts that share the last date.
		// A short page may still have more history behind it.
		req.OffsetID, req.OffsetDate = lastID, 0
	}
	return 0, ctx.Err()
}

func privateDirection(msg *tg.Message, target dialogPeer, owner int64) (string, error) {
	sender := target.id
	direction := "incoming"
	self := target.id == owner
	if msg.Out || self {
		sender, direction = owner, "outgoing"
	}
	// SavedPeerID can identify a saved subdialog, and FwdFrom can name the
	// original author. Neither changes the sender in the current dialog.
	if msg.SavedPeerID != nil && (!self || telegramPeer(msg.SavedPeerID).id <= 0) {
		return "", errors.New("private archive history returned an inconsistent saved peer")
	}
	if msg.Post || msg.FromID != nil && telegramPeer(msg.FromID) != (dialogPeer{"user", sender}) {
		return "", errors.New("private archive history returned an inconsistent sender")
	}
	return direction, nil
}

func messageRows(page tg.MessagesMessagesClass, method string, limit int) ([]tg.MessageClass, error) {
	var rows []tg.MessageClass
	var count int
	switch page := page.(type) {
	case *tg.MessagesMessages:
		if page == nil {
			return nil, fmt.Errorf("empty %s response", method)
		}
		rows = page.Messages
	case *tg.MessagesMessagesSlice:
		if page == nil || page.Inexact {
			return nil, fmt.Errorf("empty or inexact %s response", method)
		}
		rows, count = page.Messages, page.Count
	case *tg.MessagesChannelMessages:
		if page == nil || page.Inexact {
			return nil, fmt.Errorf("empty or inexact %s response", method)
		}
		rows, count = page.Messages, page.Count
	default:
		return nil, fmt.Errorf("unexpected %s response", method)
	}
	if len(rows) > limit {
		return nil, fmt.Errorf("%s exceeded the requested page size", method)
	}
	if count < 0 || count > 0 && len(rows) > count {
		return nil, fmt.Errorf("%s returned an inconsistent message count", method)
	}
	return rows, nil
}
