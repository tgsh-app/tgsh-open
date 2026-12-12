package membership

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/telegram/query/dialogs"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open"
)

type leaveAPI interface {
	ContactsResolveUsername(context.Context, *tg.ContactsResolveUsernameRequest) (*tg.ContactsResolvedPeer, error)
	ChannelsGetParticipant(context.Context, *tg.ChannelsGetParticipantRequest) (*tg.ChannelsChannelParticipant, error)
	MessagesGetPinnedDialogs(context.Context, int) (*tg.MessagesPeerDialogs, error)
	MessagesGetDialogs(context.Context, *tg.MessagesGetDialogsRequest) (tg.MessagesDialogsClass, error)
	MessagesGetFullChat(context.Context, int64) (*tg.MessagesChatFull, error)
	MessagesCheckChatInvite(context.Context, string) (tg.ChatInviteClass, error)
	ChannelsLeaveChannel(context.Context, tg.InputChannelClass) (tg.UpdatesClass, error)
	MessagesDeleteChatUser(context.Context, *tg.MessagesDeleteChatUserRequest) (tg.UpdatesClass, error)
}

var (
	errLeaveCreator           = errors.New("account owns the target")
	errLeaveReturnChanged     = errors.New("return evidence changed")
	errLeaveInviteMismatch    = errors.New("invite points to another target")
	errLeaveMembershipChanged = errors.New("membership changed since the preview")
	errLeaveDialogMissing     = errors.New("channel dialog unavailable")
)

type leaveObservation struct {
	target  leaveTarget
	channel *tg.Channel
	state   string
	creator bool
}

func (p leavePlan) observe(ctx context.Context, api leaveAPI, owner int64, hash string, hint *tg.Channel) (leaveObservation, error) {
	id, _ := strconv.ParseInt(p.Target.PeerID, 10, 64)
	if p.Target.PeerType == "chat" {
		return observeLeaveGroup(ctx, api, id, owner, hash)
	}
	channel := hint
	if channel == nil {
		var err error
		channel, err = p.locateChannel(ctx, api, id, hash)
		if err != nil {
			return leaveObservation{}, err
		}
	}
	t := leaveChatTarget(channel, hash)
	if t.Key != p.Target.Key || (p.Target.Kind != "" && t.Kind != p.Target.Kind) || channel.AccessHash == 0 {
		return leaveObservation{}, errRetargeted
	}
	live := leaveObservation{target: t, channel: channel, creator: channel.Creator, state: unknown}
	reply, err := api.ChannelsGetParticipant(ctx, &tg.ChannelsGetParticipantRequest{
		Channel: leaveInputChannel(channel), Participant: &tg.InputPeerSelf{},
	})
	if tgerr.Is(err, "USER_NOT_PARTICIPANT") {
		live.state = notMember
		return live, nil
	}
	if err != nil {
		if p.Return.Method == returnPublic && tgerr.Is(err, "CHANNEL_PRIVATE", "CHAT_ADMIN_REQUIRED", "CHANNEL_PUBLIC_GROUP_NA") {
			// A public channel may deny the participant RPC after the leave.
			// Only an explicit Left flag on a fresh exact resolution proves absence.
			fresh, resolveErr := resolveLeaveUsername(ctx, api, p.Return.Username, id)
			if resolveErr == nil && fresh.Left {
				t := leaveChatTarget(fresh, hash)
				if t.Key == live.target.Key && t.Kind == live.target.Kind {
					live.state = notMember
					return live, nil
				}
			}
		}
		return live, err
	}
	if reply == nil || reply.Participant == nil || reply.Participant.Zero() {
		return live, errParticipant
	}
	_, isCreator := reply.Participant.(*tg.ChannelParticipantCreator)
	live.creator = live.creator || isCreator
	for _, raw := range reply.Chats {
		if c, ok := raw.(*tg.Channel); ok && c != nil && c.ID == channel.ID {
			live.creator = live.creator || c.Creator
		}
	}
	live.state, err = participantState(reply.Participant, owner)
	return live, err
}

func observeLeaveGroup(ctx context.Context, api leaveAPI, id, owner int64, hash string) (leaveObservation, error) {
	reply, err := api.MessagesGetFullChat(ctx, id)
	if err != nil {
		return leaveObservation{}, err
	}
	if reply == nil {
		return leaveObservation{}, errParticipant
	}
	var chat *tg.Chat
	for _, raw := range reply.Chats {
		switch c := raw.(type) {
		case *tg.Chat:
			if c != nil && c.ID == id {
				if chat != nil {
					return leaveObservation{}, errParticipant
				}
				chat = c
			}
		case *tg.ChatForbidden:
			if c != nil && c.ID == id {
				return leaveObservation{}, errDenied
			}
		}
	}
	full, ok := reply.FullChat.(*tg.ChatFull)
	if !ok || full == nil || full.ID != id || chat == nil {
		return leaveObservation{}, errRetargeted
	}
	t := leaveChatTarget(chat, hash)
	if t.Kind != "group" {
		return leaveObservation{}, errTarget
	}
	live := leaveObservation{target: t, state: unknown, creator: chat.Creator}

	var self tg.ChatParticipantClass
	switch roster := full.Participants.(type) {
	case *tg.ChatParticipants:
		if roster == nil || roster.ChatID != id {
			return live, errParticipant
		}
		for _, participant := range roster.Participants {
			if participant != nil && participant.GetUserID() == owner {
				if self != nil {
					return live, errParticipant
				}
				self = participant
			}
		}
	case *tg.ChatParticipantsForbidden:
		if roster == nil || roster.ChatID != id {
			return live, errParticipant
		}
		self = roster.SelfParticipant
	default:
		return live, errParticipant
	}
	switch {
	case chat.Left && self == nil:
		live.state = notMember
	case !chat.Left && self != nil && self.GetUserID() == owner:
		live.state = member
		_, isCreator := self.(*tg.ChatParticipantCreator)
		live.creator = live.creator || isCreator
	default:
		return live, errParticipant
	}
	return live, nil
}

func leaveChatTarget(raw tg.ChatClass, hash string) leaveTarget {
	t := chatTarget(raw)
	if !t.valid() {
		return leaveTarget{}
	}
	if inviteInTitle.MatchString(t.Title) || containsInviteHash(t.Title, hash) {
		t.Title = "[redacted]"
	}
	return leaveTarget{Key: inventory.Key{PeerType: t.PeerType, PeerID: t.PeerID}, Kind: t.Kind, Title: t.Title}
}

func containsInviteHash(value, hash string) bool {
	return hash != "" && strings.Contains(strings.ToLower(value), strings.ToLower(hash))
}

func leaveInputChannel(c *tg.Channel) *tg.InputChannel {
	return &tg.InputChannel{ChannelID: c.ID, AccessHash: c.AccessHash}
}

func (p leavePlan) locateChannel(ctx context.Context, api leaveAPI, id int64, hash string) (*tg.Channel, error) {
	var publicErr error
	if p.Return.Method == returnPublic {
		channel, err := resolveLeaveUsername(ctx, api, p.Return.Username, id)
		if err == nil {
			return channel, nil
		}
		if !errors.Is(err, errRetargeted) && !errors.Is(err, errLeaveDialogMissing) {
			return nil, err
		}
		publicErr = err
	}
	channel, err := findLeaveChannel(ctx, api, id)
	if err == nil {
		return channel, nil
	}
	if errors.Is(err, errLeaveDialogMissing) && publicErr != nil {
		return nil, publicErr
	}
	if (errors.Is(err, errLeaveDialogMissing) || errors.Is(err, errDenied)) && p.Return.Method == returnInvite && hash != "" {
		chat, inviteErr := checkLeaveInvite(ctx, api, hash, p.Target)
		if inviteErr != nil {
			return nil, inviteErr
		}
		if channel, ok := chat.(*tg.Channel); ok && channel.AccessHash != 0 {
			return channel, nil
		}
	}
	return nil, err
}

const leaveDialogPageSize = 100

func findLeaveChannel(ctx context.Context, api leaveAPI, id int64) (*tg.Channel, error) {
	for _, folder := range []int{0, 1} {
		pinned, err := api.MessagesGetPinnedDialogs(ctx, folder)
		if err != nil {
			return nil, err
		}
		if pinned == nil {
			return nil, errTarget
		}
		for _, raw := range pinned.Dialogs {
			if !isLeaveChannelDialog(raw, id) {
				continue
			}
			return leaveDialogChannel(pinned.Chats, id)
		}
	}
	for _, folder := range []int{0, 1} {
		query := &leaveDialogQuery{api: api, folder: folder}
		iter := dialogs.NewIterator(query, leaveDialogPageSize)
		for iter.Next(ctx) {
			if isLeaveChannelDialog(iter.Value().Dialog, id) {
				return leaveDialogChannel(query.chats, id)
			}
		}
		if err := iter.Err(); err != nil && !errors.Is(err, errLeaveDialogMissing) {
			return nil, err
		}
	}
	return nil, errLeaveDialogMissing
}

type leaveDialogQuery struct {
	api    leaveAPI
	folder int
	chats  []tg.ChatClass
	pages  int
}

func (q *leaveDialogQuery) Query(ctx context.Context, req dialogs.Request) (tg.MessagesDialogsClass, error) {
	const maxPages = 20
	if q.pages == maxPages {
		// Treat an incomplete lookup like every other lookup without a matching
		// peer. It can never establish that the account left.
		return nil, errLeaveDialogMissing
	}
	q.pages++
	r := &tg.MessagesGetDialogsRequest{
		OffsetDate: req.OffsetDate, OffsetID: req.OffsetID, OffsetPeer: req.OffsetPeer, Limit: req.Limit,
	}
	r.SetFolderID(q.folder)
	r.SetExcludePinned(true)
	page, err := q.api.MessagesGetDialogs(ctx, r)
	if err != nil {
		return nil, err
	}
	switch v := page.(type) {
	case *tg.MessagesDialogs:
		q.chats = v.Chats
	case *tg.MessagesDialogsSlice:
		q.chats = v.Chats
	default:
		return nil, errTarget
	}
	return page, nil
}

func isLeaveChannelDialog(raw tg.DialogClass, id int64) bool {
	dialog, ok := raw.(*tg.Dialog)
	if !ok || dialog == nil {
		return false
	}
	peer, ok := dialog.Peer.(*tg.PeerChannel)
	return ok && peer != nil && peer.ChannelID == id
}

func leaveDialogChannel(chats []tg.ChatClass, id int64) (*tg.Channel, error) {
	for _, raw := range chats {
		switch c := raw.(type) {
		case *tg.Channel:
			if c != nil && c.ID == id && !c.Min && c.AccessHash != 0 {
				return c, nil
			}
		case *tg.ChannelForbidden:
			if c != nil && c.ID == id {
				return nil, errDenied
			}
		}
	}
	return nil, errLeaveDialogMissing
}

func resolveLeaveUsername(ctx context.Context, api leaveAPI, username string, id int64) (*tg.Channel, error) {
	reply, err := api.ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{Username: username})
	if tgerr.Is(err, "USERNAME_INVALID", "USERNAME_NOT_OCCUPIED") {
		return nil, errLeaveDialogMissing
	}
	if err != nil {
		return nil, err
	}
	if reply == nil {
		return nil, errTarget
	}
	peer, ok := reply.Peer.(*tg.PeerChannel)
	if !ok || peer == nil || peer.ChannelID != id {
		return nil, errRetargeted
	}
	return leaveDialogChannel(reply.Chats, id)
}

func (live leaveObservation) returnEvidence(ctx context.Context, api leaveAPI, hash string) (leaveReturn, error) {
	var invite tg.ChatClass
	if hash != "" {
		var err error
		invite, err = checkLeaveInvite(ctx, api, hash, live.target)
		if err != nil {
			return leaveReturn{}, err
		}
	}
	if live.channel != nil && live.channel.SubscriptionUntilDate == 0 {
		channel := live.channel
		usernames := []string{channel.Username}
		for _, alias := range channel.Usernames {
			if alias.Active {
				usernames = append(usernames, alias.Username)
			}
		}
		for _, name := range usernames {
			name = strings.ToLower(name)
			if !usernamePattern.MatchString(name) || containsInviteHash(name, hash) {
				continue
			}
			ref, err := resolveLeaveUsername(ctx, api, name, channel.ID)
			if errors.Is(err, errRetargeted) || errors.Is(err, errLeaveDialogMissing) {
				continue
			}
			if err != nil {
				return leaveReturn{}, err
			}
			if t := leaveChatTarget(ref, hash); t.Key != live.target.Key || t.Kind != live.target.Kind ||
				ref.SubscriptionUntilDate != 0 {
				continue
			}
			approval := "not_required"
			if ref.JoinRequest {
				approval = "required"
			}
			return leaveReturn{Method: returnPublic, Username: name, Approval: approval}, nil
		}
	}
	if invite != nil {
		return leaveReturn{Method: returnInvite, Approval: "unknown"}, nil
	}
	return leaveReturn{Method: returnUnverified}, nil
}

func checkLeaveInvite(ctx context.Context, api leaveAPI, hash string, expected leaveTarget) (tg.ChatClass, error) {
	reply, err := api.MessagesCheckChatInvite(ctx, hash)
	if tgerr.Is(err, "INVITE_HASH_INVALID", "INVITE_HASH_EMPTY", "INVITE_HASH_EXPIRED") {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var chat tg.ChatClass
	switch v := reply.(type) {
	case *tg.ChatInviteAlready:
		if v != nil {
			switch c := v.Chat.(type) {
			case *tg.Chat:
				if c != nil && !c.Left {
					chat = c
				}
			case *tg.Channel:
				if c != nil && !c.Left {
					chat = c
				}
			}
		}
	case *tg.ChatInvitePeek:
		if v != nil && int64(v.Expires) > time.Now().Unix() {
			chat = v.Chat
		}
	case *tg.ChatInvite:
		// This constructor has no peer ID. A title never binds an invite.
		return nil, nil
	}
	if chat == nil {
		return nil, nil
	}
	t := leaveChatTarget(chat, hash)
	if t.Kind == "" {
		return nil, nil
	}
	if t.Key != expected.Key || t.Kind != expected.Kind {
		return nil, errLeaveInviteMismatch
	}
	switch c := chat.(type) {
	case *tg.Channel:
		if c.SubscriptionUntilDate != 0 {
			return nil, nil
		}
	}
	return chat, nil
}
