package collector

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/gotd/td/telegram/query/dialogs"
	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

func CollectFolders(ctx context.Context, opts Options, diagnostics io.Writer) (string, *folderinventory.Snapshot, error) {
	if err := gotdconfig.ValidateExpectedOwner(opts.ExpectedOwner); err != nil {
		return "", nil, SafeError(err, ArgumentsFailure)
	}
	client, err := gotdconfig.NewClient(ctx, opts.Config, opts.Account, opts.Proxy)
	if err != nil {
		return "", nil, SafeError(err, StartupFailure)
	}
	return observeFolders(ctx, client, opts.ExpectedOwner, diagnostics)
}

func observeFolders(ctx context.Context, client connection, expected string, diagnostics io.Writer) (string, *folderinventory.Snapshot, error) {
	var owner string
	var snapshot *folderinventory.Snapshot
	err := client.Run(ctx, func(ctx context.Context) error {
		verified, err := gotdconfig.ConfirmOwner(ctx, client, expected)
		if err != nil {
			return SafeError(err, IdentityFailure)
		}
		owner = verified
		started := time.Now().UTC()
		wire, err := client.API().MessagesGetDialogFilters(ctx)
		if err != nil {
			return SafeError(err, ReadFailure)
		}
		ruleAt := time.Now().UTC()
		folders := make([]folderinventory.Folder, 0, len(wire.Filters))
		needDialogs := false
		for _, raw := range wire.Filters {
			if _, isDefault := raw.(*tg.DialogFilterDefault); isDefault {
				continue
			}
			folder := mapFilter(raw, owner)
			r := folder.Rules
			needDialogs = needDialogs || r.Dynamic() || len(r.Pinned) > 0 || len(r.Include) > 0
			folders = append(folders, folder)
		}

		var scan *folderinventory.DialogScan
		observed := make(map[inventory.Key]folderinventory.Dialog)
		if needDialogs {
			add := func(elem dialogs.Elem, row inventory.Dialog, archived *bool, observedAt time.Time) {
				facts := dialogFacts(elem, row, archived, observedAt)
				if earlier, duplicate := observed[row.Key]; duplicate {
					facts = mergeDialogFacts(earlier, facts)
				}
				observed[row.Key] = facts
			}
			main := readFolderWithFacts(ctx, client.API(), 0, 0, add)
			archive := readFolderWithFacts(ctx, client.API(), 1, 0, add)
			markPlacementConflicts(&main, &archive)
			scan = &folderinventory.DialogScan{
				Main:    folderinventory.ScanStatus{Status: main.folder.Status, Reason: main.folder.Reason},
				Archive: folderinventory.ScanStatus{Status: archive.folder.Status, Reason: archive.folder.Reason},
			}
			for _, failure := range []struct {
				name string
				folderResult
			}{{"main", main}, {"archive", archive}} {
				if failure.folder.Status == inventory.Partial {
					writeFolderDiagnostic(diagnostics, failure.name, failure.folderResult)
				}
			}
		}
		finished := time.Now().UTC()
		if ruleAt.Before(started) || finished.Before(ruleAt) {
			return SafeError(errors.New("clock changed"), ClockFailure)
		}
		result := folderinventory.Evaluate(folders, scan, observed, finished)
		result.Evidence = folderinventory.RetainEvidence(owner, started, ruleAt, result, observed)
		snapshot = &result
		return nil
	})
	if snapshot != nil {
		if err != nil {
			fmt.Fprintf(diagnostics, "connection ended after observation: %s\n", SafeError(err, ConnectionFailure))
		}
		return owner, snapshot, nil
	}
	if err != nil {
		return "", nil, SafeError(err, ConnectionFailure)
	}
	if ctx.Err() != nil {
		return "", nil, SafeError(ctx.Err(), ConnectionFailure)
	}
	return "", nil, SafeError(io.ErrUnexpectedEOF, ConnectionFailure)
}

func mapFilter(raw tg.DialogFilterClass, owner string) folderinventory.Folder {
	folder := folderinventory.Folder{Kind: "unknown"}
	var pinned, include, exclude []tg.InputPeerClass
	switch f := raw.(type) {
	case *tg.DialogFilter:
		folder.ID, folder.Title, folder.Kind = f.ID, f.Title.Text, "ordinary"
		folder.Rules = folderinventory.Rules{
			Contacts: f.Contacts, NonContacts: f.NonContacts, Groups: f.Groups, Broadcasts: f.Broadcasts, Bots: f.Bots,
			ExcludeMuted: f.ExcludeMuted, ExcludeRead: f.ExcludeRead, ExcludeArchived: f.ExcludeArchived,
		}
		pinned, include, exclude = f.PinnedPeers, f.IncludePeers, f.ExcludePeers
	case *tg.DialogFilterChatlist:
		folder.ID, folder.Title, folder.Kind = f.ID, f.Title.Text, "shared"
		pinned, include = f.PinnedPeers, f.IncludePeers
	default:
		folder.Constructor = fmt.Sprintf("%T", raw)
	}
	folder.Rules.Pinned = mapRulePeers(pinned, owner)
	folder.Rules.Include = mapRulePeers(include, owner)
	folder.Rules.Exclude = mapRulePeers(exclude, owner)
	return folder
}

func mapRulePeers(raw []tg.InputPeerClass, owner string) []folderinventory.RulePeer {
	peers := make([]folderinventory.RulePeer, 0, len(raw))
	for _, wire := range raw {
		var p folderinventory.RulePeer
		switch v := wire.(type) {
		case *tg.InputPeerSelf:
			p.Key = inventory.Key{PeerType: "user", PeerID: owner}
		case *tg.InputPeerUser:
			p.Key = dialogKey("user", v.UserID)
		case *tg.InputPeerUserFromMessage:
			p.Key = dialogKey("user", v.UserID)
		case *tg.InputPeerChat:
			p.Key = dialogKey("chat", v.ChatID)
		case *tg.InputPeerChannel:
			p.Key = dialogKey("channel", v.ChannelID)
		case *tg.InputPeerChannelFromMessage:
			p.Key = dialogKey("channel", v.ChannelID)
		default:
			p.PeerType = "unknown"
			p.Constructor = fmt.Sprintf("%T", wire)
		}
		peers = append(peers, p)
	}
	return peers
}

func dialogFacts(elem dialogs.Elem, row inventory.Dialog, archived *bool, observedAt time.Time) folderinventory.Dialog {
	wire := elem.Dialog.(*tg.Dialog)
	facts := folderinventory.Dialog{
		Member: folderinventory.Member{
			Key: row.Key, Kind: row.Kind, Title: row.Title, Username: row.Username, Archived: archived,
		},
		Muted: row.Muted,
	}
	if wire.UnreadMark || wire.UnreadCount >= 0 {
		facts.Unread = new(wire.UnreadMark || wire.UnreadCount > 0)
	}
	if wire.UnreadMentionsCount >= 0 {
		facts.Mention = new(wire.UnreadMentionsCount > 0)
	}
	switch p := wire.Peer.(type) {
	case *tg.PeerUser:
		if user, ok := elem.Entities.User(p.UserID); ok {
			switch {
			case user.Bot:
				facts.Category = folderinventory.Bot
			case !user.Min && user.Contact:
				facts.Category = folderinventory.Contact
			case !user.Min:
				// Full user records carry the contact flag even for deleted accounts.
				facts.Category = folderinventory.NonContact
			}
			facts.Username = publicUsername(facts.Username, user.Usernames)
		}
	case *tg.PeerChat:
		facts.Kind = "group"
		facts.Category = folderinventory.Group
	case *tg.PeerChannel:
		switch facts.Kind {
		case "supergroup":
			facts.Category = folderinventory.Group
		case "broadcast":
			facts.Category = folderinventory.Broadcast
		}
		if channel, ok := elem.Entities.Channel(p.ChannelID); ok {
			facts.Username = publicUsername(facts.Username, channel.Usernames)
		}
	}
	// Retain the raw inputs separately: v1's Unread combines count and mark,
	// and v1's basic-group category is more permissive than retained evidence.
	observedAt = observedAt.UTC()
	facts.Facts = folderinventory.Fact{Key: row.Key, ListedAt: observedAt, ObservedAt: observedAt, Archived: archived, Muted: row.Muted,
		UnreadMark: new(wire.UnreadMark), Mention: facts.Mention, Conflicts: []string{}}
	if wire.UnreadCount >= 0 {
		facts.Facts.UnreadCount = new(wire.UnreadCount)
	}
	if _, present := wire.GetFolderID(); present && archived == nil {
		facts.Facts.Conflicts = append(facts.Facts.Conflicts, "archived")
	}
	switch facts.Category {
	case folderinventory.Contact:
		facts.Facts.Category = new("contact")
	case folderinventory.NonContact:
		facts.Facts.Category = new("non_contact")
	case folderinventory.Bot:
		facts.Facts.Category = new("bot")
	case folderinventory.Broadcast:
		facts.Facts.Category = new("broadcast")
	case folderinventory.Group:
		if p, basic := wire.Peer.(*tg.PeerChat); basic {
			_, hasMetadata := elem.Entities.Chat(p.ChatID)
			if hasMetadata || (row.Forbidden != nil && *row.Forbidden) {
				facts.Facts.Category = new("group")
			}
		} else {
			facts.Facts.Category = new("group")
		}
	}
	return facts
}

func publicUsername(primary *string, aliases []tg.Username) *string {
	if primary != nil {
		return primary
	}
	for _, alias := range aliases {
		if active := username(alias.Username); alias.Active && active != nil {
			return active
		}
	}
	return nil
}

func mergeDialogFacts(a, b folderinventory.Dialog) folderinventory.Dialog {
	a.Facts = folderinventory.MergeFacts(a.Facts, b.Facts)
	if a.Category != b.Category {
		a.Category = folderinventory.UnknownCategory
	}
	if a.Kind != b.Kind {
		a.Kind = "unknown"
	}
	a.Title = agreed(a.Title, b.Title)
	a.Username = agreed(a.Username, b.Username)
	a.Archived = agreed(a.Archived, b.Archived)
	a.Unread = agreed(a.Unread, b.Unread)
	a.Mention = agreed(a.Mention, b.Mention)
	a.Muted = agreed(a.Muted, b.Muted)
	return a
}

func agreed[T comparable](a, b *T) *T {
	if a == nil || b == nil || *a != *b {
		return nil
	}
	return a
}
