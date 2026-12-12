package archivefetch

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/gotd/td/tg"
)

const pageSize = 100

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

func readHistory(ctx context.Context, api *tg.Client, peer tg.InputPeerClass, dates dateRange, visit func(*tg.Message) error) (int, error) {
	var target dialogPeer
	switch p := peer.(type) {
	case *tg.InputPeerChannel:
		target = dialogPeer{"channel", p.ChannelID}
	case *tg.InputPeerChat:
		target = dialogPeer{"chat", p.ChatID}
	default:
		return 0, errors.New("unsupported archive history peer")
	}
	req := &tg.MessagesGetHistoryRequest{Peer: peer, OffsetDate: dates.end, Limit: pageSize}
	lastID, lastDate := 0, math.MaxInt32
	skipped := 0
	for ctx.Err() == nil {
		page, err := api.MessagesGetHistory(ctx, req)
		if err != nil {
			return 0, fmt.Errorf("messages.getHistory: %w", err)
		}
		rows, err := messageRows(page, "messages.getHistory", pageSize)
		if err != nil {
			return 0, err
		}
		if _, channelPage := page.(*tg.MessagesChannelMessages); channelPage && target.kind == "chat" {
			return 0, errors.New("messages.getHistory returned a channel response for a basic chat")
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
			if telegramPeer(entry.GetPeerID()) != target || id <= 0 ||
				id > math.MaxInt32 || date <= 0 || date > lastDate || (lastID != 0 && id >= lastID) {
				return 0, errors.New("messages.getHistory returned inconsistent message order or identity")
			}
			lastID, lastDate = id, date
			if date < dates.start || date >= dates.end {
				continue
			}
			switch msg := row.(type) {
			case *tg.MessageService:
				skipped++
			case *tg.Message:
				if err := visit(msg); err != nil {
					return 0, err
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
