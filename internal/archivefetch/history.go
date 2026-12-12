package archivefetch

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/gotd/td/tg"
)

const pageSize = 100

func readHistory(ctx context.Context, api *tg.Client, channel *tg.InputPeerChannel, dates dateRange, visit func(*tg.Message) error) (int, error) {
	req := &tg.MessagesGetHistoryRequest{Peer: channel, OffsetDate: dates.end, Limit: pageSize}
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
		if len(rows) == 0 {
			return skipped, nil
		}
		for _, row := range rows {
			entry, ok := row.(interface {
				GetID() int
				GetDate() int
				GetPeerID() tg.PeerClass
			})
			if !ok {
				return 0, errors.New("messages.getHistory returned an empty or unsupported message")
			}
			id, date := entry.GetID(), entry.GetDate()
			peer, ok := entry.GetPeerID().(*tg.PeerChannel)
			if !ok || peer == nil || peer.ChannelID != channel.ChannelID || id <= 0 ||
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
			default:
				return 0, errors.New("messages.getHistory returned an unsupported message")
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
		rows = page.Messages
	case *tg.MessagesChannelMessages:
		if page == nil || page.Inexact {
			return nil, fmt.Errorf("empty or inexact %s response", method)
		}
		rows = page.Messages
	default:
		return nil, fmt.Errorf("unexpected %s response", method)
	}
	if len(rows) > limit {
		return nil, fmt.Errorf("%s exceeded the requested page size", method)
	}
	return rows, nil
}
