package messagerecent

import (
	"context"
	"errors"
	"fmt"

	"github.com/gotd/td/tg"
)

const (
	dialogPageSize = 100
	maxDialogPages = 20 // Per physical folder, in addition to its pinned list.
)

var (
	errAccessDenied = errors.New("access denied")
	errPeerNotFound = errors.New("peer not found in the selected account's dialogs")
	errScanBound    = errors.New("dialog lookup incomplete")
)

func resolvePeer(ctx context.Context, api *tg.Client, target peerID, owner int64) (tg.InputPeerClass, error) {
	if target == (peerID{Type: "user", ID: owner}) {
		return &tg.InputPeerSelf{}, nil
	}
	for _, folder := range []int{0, 1} {
		res, err := api.MessagesGetPinnedDialogs(ctx, folder)
		if err != nil {
			return nil, fmt.Errorf("messages.getPinnedDialogs (folder %d): %w", folder, err)
		}
		if res == nil {
			return nil, errors.New("empty messages.getPinnedDialogs response")
		}
		page := dialogPage{dialogs: res.Dialogs, users: res.Users, chats: res.Chats}
		if peer, err := page.find(target, owner); peer != nil || err != nil {
			return peer, err
		}
	}

	var incomplete error
	for _, folder := range []int{0, 1} {
		peer, err := scanDialogs(ctx, api, folder, target, owner)
		if errors.Is(err, errScanBound) {
			incomplete = errors.Join(incomplete, err)
			continue
		}
		if err != nil || peer != nil {
			return peer, err
		}
	}
	if incomplete != nil {
		return nil, incomplete
	}
	return nil, errPeerNotFound
}

type dialogPage struct {
	dialogs []tg.DialogClass
	users   []tg.UserClass
	chats   []tg.ChatClass
}

func (p dialogPage) find(target peerID, owner int64) (tg.InputPeerClass, error) {
	for _, raw := range p.dialogs {
		dialog, ok := raw.(*tg.Dialog)
		if !ok || peerKey(dialog.Peer) != target {
			continue
		}
		input, forbidden := p.input(target, owner)
		if forbidden {
			return nil, fmt.Errorf("%w: Telegram returned a forbidden dialog", errAccessDenied)
		}
		if input == nil {
			return nil, errors.New("matching dialog lacks a usable session access hash")
		}
		return input, nil
	}
	return nil, nil
}

func (p dialogPage) input(key peerID, owner int64) (tg.InputPeerClass, bool) {
	switch key.Type {
	case "user":
		if key.ID == owner {
			return &tg.InputPeerSelf{}, false
		}
		for _, raw := range p.users {
			if u, ok := raw.(*tg.User); ok && u.ID == key.ID && !u.Min && u.AccessHash != 0 {
				return &tg.InputPeerUser{UserID: key.ID, AccessHash: u.AccessHash}, false
			}
		}
	case "chat":
		input := &tg.InputPeerChat{ChatID: key.ID}
		for _, raw := range p.chats {
			if c, ok := raw.(*tg.ChatForbidden); ok && c.ID == key.ID {
				return input, true
			}
		}
		return input, false
	case "channel":
		for _, raw := range p.chats {
			switch c := raw.(type) {
			case *tg.ChannelForbidden:
				if c.ID == key.ID {
					return &tg.InputPeerChannel{ChannelID: key.ID, AccessHash: c.AccessHash}, true
				}
			case *tg.Channel:
				if c.ID == key.ID && !c.Min && c.AccessHash != 0 {
					return &tg.InputPeerChannel{ChannelID: key.ID, AccessHash: c.AccessHash}, false
				}
			}
		}
	}
	return nil, false
}

func peerKey(peer tg.PeerClass) peerID {
	switch p := peer.(type) {
	case *tg.PeerUser:
		return peerID{Type: "user", ID: p.UserID}
	case *tg.PeerChat:
		return peerID{Type: "chat", ID: p.ChatID}
	case *tg.PeerChannel:
		return peerID{Type: "channel", ID: p.ChannelID}
	default:
		return peerID{}
	}
}

func scanDialogs(ctx context.Context, api *tg.Client, folder int, target peerID, owner int64) (tg.InputPeerClass, error) {
	req := &tg.MessagesGetDialogsRequest{OffsetPeer: &tg.InputPeerEmpty{}, Limit: dialogPageSize}
	req.SetFolderID(folder)
	req.SetExcludePinned(true)
	seen := make(map[dialogOffset]bool)
	for range maxDialogPages {
		res, err := api.MessagesGetDialogs(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("messages.getDialogs (folder %d): %w", folder, err)
		}
		switch v := res.(type) {
		case *tg.MessagesDialogs:
			page := dialogPage{dialogs: v.Dialogs, users: v.Users, chats: v.Chats}
			return page.find(target, owner)
		case *tg.MessagesDialogsSlice:
			page := dialogPage{dialogs: v.Dialogs, users: v.Users, chats: v.Chats}
			if len(page.dialogs) == 0 {
				return nil, nil
			}
			if peer, err := page.find(target, owner); peer != nil || err != nil {
				return peer, err
			}
			offset, peer := page.nextOffset(v.Messages, owner)
			if peer == nil || seen[offset] {
				return nil, fmt.Errorf("%w: folder %d returned no advancing cursor", errScanBound, folder)
			}
			seen[offset] = true
			req.OffsetID, req.OffsetDate, req.OffsetPeer = offset.id, offset.date, peer
		default:
			return nil, fmt.Errorf("unexpected messages.getDialogs response %T", res)
		}
	}
	return nil, fmt.Errorf("%w: folder %d reached the %d-page limit", errScanBound, folder, maxDialogPages)
}

type dialogOffset struct {
	peer     peerID
	id, date int
}

func (p dialogPage) nextOffset(messages []tg.MessageClass, owner int64) (dialogOffset, tg.InputPeerClass) {
	for i := len(p.dialogs) - 1; i >= 0; i-- {
		dialog, ok := p.dialogs[i].(*tg.Dialog)
		if !ok || dialog.TopMessage <= 0 {
			continue
		}
		key := peerKey(dialog.Peer)
		input, _ := p.input(key, owner)
		if input == nil {
			continue
		}
		for _, raw := range messages {
			if m, ok := raw.(datedMessage); ok && m.GetID() == dialog.TopMessage &&
				peerKey(m.GetPeerID()) == key && m.GetDate() > 0 {
				return dialogOffset{peer: key, id: m.GetID(), date: m.GetDate()}, input
			}
		}
	}
	return dialogOffset{}, nil
}
