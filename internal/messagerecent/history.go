package messagerecent

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

type message struct {
	ID     int       `json:"id"`
	Kind   string    `json:"kind"`
	Sender *peerID   `json:"sender"`
	Date   time.Time `json:"date"`
	Text   string    `json:"text"`
}

type datedMessage interface {
	GetID() int
	GetDate() int
	GetPeerID() tg.PeerClass
}

func readHistory(ctx context.Context, api *tg.Client, peer tg.InputPeerClass, target peerID, owner int64, limit int) ([]message, string, error) {
	messages := make([]message, 0, limit)
	req := &tg.MessagesGetHistoryRequest{Peer: peer, Limit: limit}
	for len(messages) < limit {
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		res, err := api.MessagesGetHistory(ctx, req)
		if err != nil {
			if tgerr.Is(err, "CHANNEL_PRIVATE", "CHAT_FORBIDDEN", "USER_BANNED_IN_CHANNEL") {
				err = fmt.Errorf("%w: %w", errAccessDenied, err)
			}
			return nil, "", fmt.Errorf("messages.getHistory: %w", err)
		}
		var rows []tg.MessageClass
		switch v := res.(type) {
		case *tg.MessagesMessages:
			rows = v.Messages
		case *tg.MessagesMessagesSlice:
			rows = v.Messages
		case *tg.MessagesChannelMessages:
			rows = v.Messages
		default:
			return nil, "", fmt.Errorf("unexpected messages.getHistory response %T", res)
		}
		if len(rows) == 0 {
			return messages, "empty_page", nil
		}
		if len(rows) > req.Limit {
			return nil, "", errors.New("messages.getHistory exceeded the requested limit")
		}
		for _, raw := range rows {
			m, ok := raw.(datedMessage)
			if !ok {
				return nil, "", errors.New("messages.getHistory returned an unavailable or unsupported message")
			}
			id, date := m.GetID(), m.GetDate()
			if peerKey(m.GetPeerID()) != target || id <= 0 || date <= 0 || (req.OffsetID != 0 && id >= req.OffsetID) {
				return nil, "", errors.New("messages.getHistory returned inconsistent message identity or order")
			}
			row, err := mapMessage(raw, target, owner, id, date)
			if err != nil {
				return nil, "", err
			}
			messages = append(messages, row)
			req.OffsetID = id
		}
		// A short page may still have older entries. An exclusive ID offset also
		// preserves messages with identical timestamps.
		req.Limit = limit - len(messages)
	}
	return messages, "limit_reached", nil
}

func mapMessage(raw tg.MessageClass, target peerID, owner int64, id, date int) (message, error) {
	row := message{ID: id, Date: time.Unix(int64(date), 0).UTC()}
	var sender peerID
	switch m := raw.(type) {
	case *tg.Message:
		row.Kind, row.Text = "message", m.Message
		sender = peerKey(m.FromID)
		if sender.ID == 0 {
			switch {
			case target.Type == "user" && m.Out:
				sender = peerID{Type: "user", ID: owner}
			case target.Type == "user", target.Type == "channel" && m.Post:
				sender = target
			}
		}
	case *tg.MessageService:
		row.Kind = "service"
		sender = peerKey(m.FromID)
	default:
		return message{}, errors.New("messages.getHistory returned an unsupported message")
	}
	if sender.ID > 0 {
		row.Sender = &sender
	}
	return row, nil
}
