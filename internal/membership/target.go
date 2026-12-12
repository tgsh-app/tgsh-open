package membership

import (
	"context"
	"errors"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open"
)

const (
	member    = "member"
	notMember = "not_member"
	unknown   = "unknown"
)

var (
	errTarget      = errors.New("unusable join target")
	errRetargeted  = errors.New("join target changed")
	errDenied      = errors.New("membership denied")
	errPayment     = errors.New("payment required")
	errParticipant = errors.New("unusable self participant response")

	usernamePattern = regexp.MustCompile(`^[A-Za-z0-9_]{1,32}$`)
	invitePattern   = regexp.MustCompile(`^https://t\.me/(?:\+|joinchat/)([A-Za-z0-9_-]{1,128})$`)
	inviteInTitle   = regexp.MustCompile(`(?i)(?:t\.me|telegram\.me)/(?:\+|joinchat/)|tg://join\?`)
)

type target struct {
	PeerType string `json:"peer_type"`
	PeerID   string `json:"peer_id,omitempty"`
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	Approval bool   `json:"approval_required"`
}

type resolved struct {
	target
	channel *tg.InputChannel
	state   string
}

type telegramAPI interface {
	ContactsResolveUsername(context.Context, *tg.ContactsResolveUsernameRequest) (*tg.ContactsResolvedPeer, error)
	ChannelsGetParticipant(context.Context, *tg.ChannelsGetParticipantRequest) (*tg.ChannelsChannelParticipant, error)
	ChannelsJoinChannel(context.Context, tg.InputChannelClass) (tg.MessagesChatInviteJoinResultClass, error)
	MessagesCheckChatInvite(context.Context, string) (tg.ChatInviteClass, error)
	MessagesImportChatInvite(context.Context, string) (tg.MessagesChatInviteJoinResultClass, error)
}

func readInvite(path string) (string, error) {
	const maxSize = 512
	invalid := errors.New("--invite-file must be a private regular file containing one HTTPS Telegram invite link")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return "", invalid
	}
	file, err := os.Open(path)
	if err != nil {
		return "", invalid
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || opened.Mode().Perm()&0077 != 0 {
		return "", invalid
	}
	data, err := io.ReadAll(io.LimitReader(file, maxSize+1))
	link := strings.TrimSpace(string(data))
	if err != nil || len(data) > maxSize || inviteHash(link) == "" {
		return "", invalid
	}
	return link, nil
}

func inviteHash(link string) string {
	match := invitePattern.FindStringSubmatch(link)
	if match == nil {
		return ""
	}
	return match[1]
}

func (t target) valid() bool {
	if (t.PeerID != "" && !inventory.ValidID(t.PeerID)) ||
		strings.TrimSpace(t.Title) == "" || !utf8.ValidString(t.Title) {
		return false
	}
	switch t.PeerType {
	case "channel":
		return t.Kind == "broadcast" || t.Kind == "supergroup"
	case "chat":
		return t.Kind == "group"
	default:
		return false
	}
}

// An ordinary invite has no peer ID. In that case the saved link and matching
// title and kind bind the review. Once an ID is available it must also match.
func (t target) matches(live target) bool {
	if t.PeerType != live.PeerType || t.Kind != live.Kind {
		return false
	}
	if t.PeerID != "" {
		return t.PeerID == live.PeerID
	}
	return t.Title == live.Title
}

func (p plan) resolve(ctx context.Context, api telegramAPI) (resolved, error) {
	if p.Invite != "" {
		return resolveInvite(ctx, api, inviteHash(p.Invite))
	}
	return resolvePublic(ctx, api, p.Username)
}

func resolvePublic(ctx context.Context, api telegramAPI, username string) (resolved, error) {
	reply, err := api.ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{Username: username})
	if err != nil {
		return resolved{}, err
	}
	if reply == nil {
		return resolved{}, errTarget
	}
	peer, ok := reply.Peer.(*tg.PeerChannel)
	if !ok || peer == nil || peer.ChannelID <= 0 {
		return resolved{}, errTarget
	}
	for _, raw := range reply.Chats {
		channel, ok := raw.(*tg.Channel)
		if !ok || channel == nil || channel.ID != peer.ChannelID || channel.AccessHash == 0 {
			continue
		}
		t := chatTarget(channel)
		if !t.valid() {
			return resolved{}, errTarget
		}
		// The RPC is bound to the returned channel ID and its current access hash.
		return resolved{target: t, channel: &tg.InputChannel{ChannelID: channel.ID, AccessHash: channel.AccessHash}, state: unknown}, nil
	}
	return resolved{}, errTarget
}

func resolveInvite(ctx context.Context, api telegramAPI, hash string) (resolved, error) {
	reply, err := api.MessagesCheckChatInvite(ctx, hash)
	if err != nil {
		return resolved{}, err
	}
	r := resolved{state: notMember}
	switch v := reply.(type) {
	case *tg.ChatInvite:
		_, pricing := v.GetSubscriptionPricing()
		_, form := v.GetSubscriptionFormID()
		if pricing || form || v.CanRefulfillSubscription {
			return resolved{}, errPayment
		}
		r.target = target{PeerType: "chat", Kind: "group", Title: v.Title, Approval: v.RequestNeeded}
		if v.Channel || v.Broadcast || v.Megagroup {
			r.PeerType, r.Kind = "channel", channelKind(v.Broadcast, v.Megagroup)
		}
	case *tg.ChatInvitePeek:
		if channel, ok := v.Chat.(*tg.Channel); ok && channel != nil {
			if _, subscription := channel.GetSubscriptionUntilDate(); subscription {
				return resolved{}, errPayment
			}
		}
		r.target = chatTarget(v.Chat)
	case *tg.ChatInviteAlready:
		r.target = chatTarget(v.Chat)
		switch chat := v.Chat.(type) {
		case *tg.Channel:
			if chat.Left {
				return resolved{}, errParticipant
			}
		case *tg.Chat:
			if chat.Left {
				return resolved{}, errParticipant
			}
		}
		r.state = member
	default:
		return resolved{}, errTarget
	}
	if !r.target.valid() || strings.Contains(r.Title, hash) || inviteInTitle.MatchString(r.Title) {
		return resolved{}, errTarget
	}
	return r, nil
}

func chatTarget(raw tg.ChatClass) target {
	switch c := raw.(type) {
	case *tg.Channel:
		if c == nil || c.Min || c.Monoforum {
			break
		}
		return target{PeerType: "channel", PeerID: strconv.FormatInt(c.ID, 10),
			Kind: channelKind(c.Broadcast, c.Megagroup || c.Gigagroup), Title: c.Title, Approval: c.JoinRequest}
	case *tg.Chat:
		if c == nil || c.Deactivated || c.MigratedTo != nil {
			break
		}
		return target{PeerType: "chat", PeerID: strconv.FormatInt(c.ID, 10), Kind: "group", Title: c.Title}
	}
	return target{}
}

func channelKind(broadcast, supergroup bool) string {
	switch {
	case broadcast && !supergroup:
		return "broadcast"
	case supergroup && !broadcast:
		return "supergroup"
	default:
		return ""
	}
}

func (r resolved) membership(ctx context.Context, api telegramAPI, owner int64) (string, error) {
	if r.channel == nil {
		// checkChatInvite reports ChatInviteAlready for the current member.
		return r.state, nil
	}
	reply, err := api.ChannelsGetParticipant(ctx, &tg.ChannelsGetParticipantRequest{
		Channel: r.channel, Participant: &tg.InputPeerSelf{},
	})
	if tgerr.Is(err, "USER_NOT_PARTICIPANT") {
		return notMember, nil
	}
	if err != nil {
		return unknown, err
	}
	if reply == nil {
		return unknown, errParticipant
	}
	return participantState(reply.Participant, owner)
}

func participantState(p tg.ChannelParticipantClass, owner int64) (string, error) {
	var id int64
	state := member
	switch v := p.(type) {
	case *tg.ChannelParticipant:
		id = v.UserID
	case *tg.ChannelParticipantSelf:
		id = v.UserID
	case *tg.ChannelParticipantCreator:
		id = v.UserID
	case *tg.ChannelParticipantAdmin:
		id = v.UserID
	case *tg.ChannelParticipantLeft:
		id, state = userPeerID(v.Peer), notMember
	case *tg.ChannelParticipantBanned:
		id = userPeerID(v.Peer)
		if id == owner && v.BannedRights.ViewMessages {
			return notMember, errDenied
		}
		if v.Left {
			state = notMember
		}
	}
	if id == 0 || id != owner {
		return unknown, errParticipant
	}
	return state, nil
}

func userPeerID(peer tg.PeerClass) int64 {
	if user, ok := peer.(*tg.PeerUser); ok && user != nil {
		return user.UserID
	}
	return 0
}
