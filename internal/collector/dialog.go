package collector

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/tgsh-app/tgsh-open"

	"github.com/gotd/td/telegram/query/dialogs"
	"github.com/gotd/td/tg"
)

func dialogKey(kind string, id int64) inventory.Key {
	return inventory.Key{PeerType: kind, PeerID: strconv.FormatInt(id, 10)}
}

func forbiddenChats(chats tg.ChatClassArray) map[inventory.Key]tg.ChatClass {
	forbidden := make(map[inventory.Key]tg.ChatClass)
	for _, chat := range chats {
		switch c := chat.(type) {
		case *tg.ChatForbidden:
			forbidden[dialogKey("chat", c.ID)] = c
		case *tg.ChannelForbidden:
			forbidden[dialogKey("channel", c.ID)] = c
		}
	}
	return forbidden
}

func mapDialog(e dialogs.Elem, forbidden map[inventory.Key]tg.ChatClass, now time.Time) (inventory.Dialog, bool) {
	d, ok := e.Dialog.(*tg.Dialog)
	if !ok {
		return inventory.Dialog{}, false
	}
	row := inventory.Dialog{Kind: "unknown", Pinned: new(d.Pinned)}
	switch p := d.Peer.(type) {
	case *tg.PeerUser:
		row.Key = dialogKey("user", p.UserID)
		if user, ok := e.Entities.User(p.UserID); ok {
			switch {
			case user.Bot:
				row.Kind = "bot"
			case !user.Min && !user.Deleted:
				row.Kind = "dm"
			}
			row.Title = nonempty(strings.TrimSpace(user.FirstName + " " + user.LastName))
			row.Username = username(user.Username)
		}
	case *tg.PeerChat:
		row.Key = dialogKey("chat", p.ChatID)
		if f, ok := forbidden[row.Key].(*tg.ChatForbidden); ok {
			row.Kind, row.Title, row.Forbidden = "group", nonempty(f.Title), new(true)
		} else if chat, ok := e.Entities.Chat(p.ChatID); ok {
			row.Kind, row.Title, row.Forbidden = "group", nonempty(chat.Title), new(false)
		}
	case *tg.PeerChannel:
		row.Key = dialogKey("channel", p.ChannelID)
		if f, ok := forbidden[row.Key].(*tg.ChannelForbidden); ok {
			row.Kind, row.Title, row.Forbidden = channelKind(f.Broadcast, f.Megagroup), nonempty(f.Title), new(true)
		} else if channel, ok := e.Entities.Channel(p.ChannelID); ok {
			row.Kind = channelKind(channel.Broadcast, channel.Megagroup || channel.Gigagroup)
			row.Title, row.Username = nonempty(channel.Title), username(channel.Username)
			if !channel.Min {
				row.Forbidden = new(false)
			}
		}
	default:
		return inventory.Dialog{}, false
	}

	if until, present := d.NotifySettings.GetMuteUntil(); present {
		row.Muted = new(int64(until) > now.Unix())
	}
	if d.UnreadCount >= 0 {
		row.Unread = new(json.Number(strconv.Itoa(d.UnreadCount)))
	}
	return row, inventory.ValidID(row.PeerID)
}

func channelKind(broadcast, supergroup bool) string {
	switch {
	case broadcast && !supergroup:
		return "broadcast"
	case supergroup && !broadcast:
		return "supergroup"
	default:
		return "unknown"
	}
}

func nonempty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func username(s string) *string {
	if !inventory.ValidUsername(s) {
		return nil
	}
	return &s
}
