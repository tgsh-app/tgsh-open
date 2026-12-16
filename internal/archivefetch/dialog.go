package archivefetch

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open"
)

// ErrAccessDenied means the selected session cannot read the requested dialog.
var ErrAccessDenied = errors.New("archive peer access denied")

var errIncompleteScan = errors.New("dialog lookup incomplete")
var errDialogAbsent = errors.New("is absent from the selected account's dialogs")

const maxDialogPages = 20 // Per physical folder, plus pinned dialogs.

type dialogPeer struct {
	kind string
	id   int64
}

func (p dialogPeer) archiveID() int64 {
	if p.kind == "chat" {
		return -p.id
	}
	return p.id
}

func (p dialogPeer) String() string {
	return p.kind + ":" + strconv.FormatInt(p.id, 10)
}

func (opts Options) dialogTarget(ctx context.Context, command string) (dialogPeer, dateRange, error) {
	if opts.Channel != "" {
		return dialogPeer{}, dateRange{}, errors.New("--channel cannot be combined with --peer-type or --peer-id")
	}
	types := "channel|chat"
	if command == "fetch" {
		types += "|user"
	}
	if (opts.PeerType != "channel" && opts.PeerType != "chat" && !(command == "fetch" && opts.PeerType == "user")) ||
		!inventory.ValidID(opts.PeerID) {
		return dialogPeer{}, dateRange{}, fmt.Errorf("archive %s requires --peer-type %s and a positive decimal --peer-id", command, types)
	}
	if strings.TrimSpace(opts.DB) == "" || strings.TrimSpace(opts.Account) == "" || opts.ExpectedOwner == "" {
		return dialogPeer{}, dateRange{}, fmt.Errorf("typed archive %s requires --db, --account and --expect-owner", command)
	}
	id, _ := strconv.ParseInt(opts.PeerID, 10, 64) // ValidID checked the range and spelling.
	dates, err := opts.dates(ctx)
	return dialogPeer{opts.PeerType, id}, dates, err
}

func groupAccessError(err error) error {
	if err != nil && tgerr.Is(err, "CHANNEL_PRIVATE", "CHAT_FORBIDDEN", "USER_BANNED_IN_CHANNEL") {
		return fmt.Errorf("%w: %w", ErrAccessDenied, err)
	}
	return err
}

func resolveDialog(ctx context.Context, api *tg.Client, target dialogPeer, owner int64) (tg.InputPeerClass, error) {
	return resolveDialogKind(ctx, api, target, owner, false)
}

func resolveDialogKind(ctx context.Context, api *tg.Client, target dialogPeer, owner int64, broadcastOnly bool) (tg.InputPeerClass, error) {
	if target == (dialogPeer{"user", owner}) {
		return &tg.InputPeerSelf{}, nil
	}
	var seen [2]map[dialogPeer]struct{}
	for folder := range seen {
		res, err := api.MessagesGetPinnedDialogs(ctx, folder)
		if err != nil {
			return nil, fmt.Errorf("messages.getPinnedDialogs (folder %d): %w", folder, err)
		}
		if res == nil {
			return nil, errors.New("empty messages.getPinnedDialogs response")
		}
		seen[folder] = make(map[dialogPeer]struct{})
		page := dialogPage{res.Dialogs, res.Chats, res.Users}
		if peer, err := page.find(target, owner, folder, seen[folder], broadcastOnly); peer != nil || err != nil {
			return peer, err
		}
	}
	var incomplete error
	for folder, peers := range seen {
		peer, err := scanDialogs(ctx, api, target, owner, folder, peers, broadcastOnly)
		if errors.Is(err, errIncompleteScan) {
			incomplete = errors.Join(incomplete, err)
			continue
		}
		if peer != nil || err != nil {
			return peer, err
		}
	}
	if incomplete != nil {
		return nil, incomplete
	}
	return nil, fmt.Errorf("%w: %s %w", ErrAccessDenied, target, errDialogAbsent)
}

type dialogPage struct {
	dialogs []tg.DialogClass
	chats   []tg.ChatClass
	users   []tg.UserClass
}

func (p dialogPage) find(target dialogPeer, owner int64, folder int, seen map[dialogPeer]struct{}, broadcastOnly bool) (tg.InputPeerClass, error) {
	var found bool
	for _, row := range p.dialogs {
		var key dialogPeer
		switch d := row.(type) {
		case *tg.Dialog:
			if d == nil {
				return nil, errors.New("dialog lookup incomplete: empty dialog")
			}
			if id, present := d.GetFolderID(); present && id != folder {
				return nil, errors.New("dialog lookup incomplete: unexpected dialog folder")
			}
			key = telegramPeer(d.Peer)
		case *tg.DialogCommunity:
			if d == nil {
				return nil, errors.New("dialog lookup incomplete: empty community")
			}
			key = dialogPeer{"community", d.CommunityID}
		case *tg.DialogFolder:
			if d == nil {
				return nil, errors.New("dialog lookup incomplete: empty folder")
			}
			continue
		}
		if key.id <= 0 {
			return nil, errors.New("dialog lookup incomplete: invalid dialog identity")
		}
		seen[key] = struct{}{}
		if key == target {
			if found {
				return nil, errors.New("dialog lookup incomplete: duplicate target dialog")
			}
			found = true
		}
	}
	if !found {
		return nil, nil
	}
	if broadcastOnly {
		if err := checkBroadcast(p.chats, target.id); err != nil {
			return nil, err
		}
	}
	peer, denied := p.input(target, owner)
	if denied {
		return nil, fmt.Errorf("%w: %s is forbidden", ErrAccessDenied, target)
	}
	if peer == nil {
		return nil, fmt.Errorf("dialog lookup incomplete: %s lacks a usable session entity", target)
	}
	return peer, nil
}

func scanDialogs(ctx context.Context, api *tg.Client, target dialogPeer, owner int64, folder int, seen map[dialogPeer]struct{}, broadcastOnly bool) (tg.InputPeerClass, error) {
	req := &tg.MessagesGetDialogsRequest{OffsetPeer: &tg.InputPeerEmpty{}, Limit: pageSize}
	req.SetFolderID(folder)
	req.SetExcludePinned(true)
	var count int
	offsets := make(map[dialogOffset]bool)
	for range maxDialogPages {
		res, err := api.MessagesGetDialogs(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("messages.getDialogs (folder %d): %w", folder, err)
		}
		var page dialogPage
		var messages []tg.MessageClass
		var complete bool
		switch v := res.(type) {
		case *tg.MessagesDialogs:
			if v == nil {
				return nil, errors.New("empty messages.getDialogs response")
			}
			page = dialogPage{v.Dialogs, v.Chats, v.Users}
			complete = true
		case *tg.MessagesDialogsSlice:
			if v == nil || v.Count < 0 {
				return nil, errors.New("invalid messages.getDialogs slice")
			}
			page = dialogPage{v.Dialogs, v.Chats, v.Users}
			count = max(count, v.Count)
			messages, complete = v.Messages, len(v.Dialogs) == 0
		default:
			return nil, fmt.Errorf("unexpected messages.getDialogs response %T", res)
		}
		if len(page.dialogs) > req.Limit {
			return nil, errors.New("messages.getDialogs exceeded the requested page size")
		}
		if peer, err := page.find(target, owner, folder, seen, broadcastOnly); peer != nil || err != nil {
			return peer, err
		}
		if complete {
			if len(seen) < count {
				return nil, fmt.Errorf("%w: folder %d ended before its reported count", errIncompleteScan, folder)
			}
			return nil, nil
		}
		offset, peer := page.nextOffset(messages, owner)
		if peer == nil || offsets[offset] {
			return nil, fmt.Errorf("%w: folder %d has no advancing cursor", errIncompleteScan, folder)
		}
		offsets[offset] = true
		req.OffsetID, req.OffsetDate, req.OffsetPeer = offset.id, offset.date, peer
	}
	return nil, fmt.Errorf("%w: folder %d reached the %d-page limit", errIncompleteScan, folder, maxDialogPages)
}

type dialogOffset struct {
	peer     dialogPeer
	id, date int
}

func (p dialogPage) nextOffset(messages []tg.MessageClass, owner int64) (dialogOffset, tg.InputPeerClass) {
	for i := len(p.dialogs) - 1; i >= 0; i-- {
		d, ok := p.dialogs[i].(*tg.Dialog)
		if !ok || d.TopMessage <= 0 {
			continue
		}
		key := telegramPeer(d.Peer)
		input, _ := p.input(key, owner)
		if input == nil {
			continue
		}
		for _, raw := range messages {
			if msg := asDatedMessage(raw); msg != nil && msg.GetID() == d.TopMessage &&
				telegramPeer(msg.GetPeerID()) == key && msg.GetDate() > 0 {
				return dialogOffset{key, msg.GetID(), msg.GetDate()}, input
			}
		}
	}
	return dialogOffset{}, nil
}

// The returned input can advance a cursor even when Telegram forbids reading that dialog.
func (p dialogPage) input(key dialogPeer, owner int64) (tg.InputPeerClass, bool) {
	if key.kind == "user" {
		if key.id == owner {
			return &tg.InputPeerSelf{}, false
		}
		var input *tg.InputPeerUser
		for _, raw := range p.users {
			if u, ok := raw.(*tg.User); ok && u != nil && u.ID == key.id && !u.Min && u.AccessHash != 0 {
				if input != nil && input.AccessHash != u.AccessHash {
					return nil, false
				}
				input = &tg.InputPeerUser{UserID: key.id, AccessHash: u.AccessHash}
			}
		}
		if input != nil {
			return input, false
		}
		return nil, false
	}
	var input tg.InputPeerClass
	for _, raw := range p.chats {
		switch c := raw.(type) {
		case *tg.Chat:
			if c != nil && key == (dialogPeer{"chat", c.ID}) {
				input = c.AsInputPeer()
				if c.Left {
					return input, true
				}
			}
		case *tg.ChatForbidden:
			if c != nil && key == (dialogPeer{"chat", c.ID}) {
				return &tg.InputPeerChat{ChatID: key.id}, true
			}
		case *tg.Channel:
			if c != nil && key == (dialogPeer{"channel", c.ID}) && !c.Min && c.AccessHash != 0 {
				if previous, ok := input.(*tg.InputPeerChannel); ok && previous.AccessHash != c.AccessHash {
					return nil, false
				}
				input = &tg.InputPeerChannel{ChannelID: key.id, AccessHash: c.AccessHash}
			}
		case *tg.ChannelForbidden:
			if c != nil && key == (dialogPeer{"channel", c.ID}) {
				if c.AccessHash == 0 {
					return nil, true
				}
				return &tg.InputPeerChannel{ChannelID: key.id, AccessHash: c.AccessHash}, true
			}
		}
	}
	return input, false
}

func telegramPeer(peer tg.PeerClass) dialogPeer {
	switch p := peer.(type) {
	case *tg.PeerUser:
		if p != nil {
			return dialogPeer{"user", p.UserID}
		}
	case *tg.PeerChat:
		if p != nil {
			return dialogPeer{"chat", p.ChatID}
		}
	case *tg.PeerChannel:
		if p != nil {
			return dialogPeer{"channel", p.ChannelID}
		}
	}
	return dialogPeer{}
}
