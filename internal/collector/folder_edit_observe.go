package collector

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/gotd/td/telegram/query/dialogs"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
)

var errEditPeerUnavailable = errors.New("peer_unavailable")

type editObservation struct {
	filter  *tg.DialogFilter
	state   editState
	scan    folderinventory.DialogScan
	dialogs map[inventory.Key]folderinventory.Dialog
	peer    tg.InputPeerClass
}

func observeEdit(ctx context.Context, api *tg.Client, id int, target inventory.Key, owner string, expected *editState) (*editObservation, error) {
	first, err := readEditFilter(ctx, api, id)
	if err != nil {
		return nil, err
	}
	state, err := snapshotEditFilter(first, target, owner)
	if err != nil {
		return nil, err
	}
	if expected != nil && state != *expected {
		return nil, errEditFolderChanged
	}
	observation := &editObservation{state: state, dialogs: make(map[inventory.Key]folderinventory.Dialog)}
	targetCount := 0
	add := func(elem dialogs.Elem, row inventory.Dialog, archived *bool, observedAt time.Time) {
		facts := dialogFacts(elem, row, archived, observedAt)
		if previous, ok := observation.dialogs[row.Key]; ok {
			facts = mergeDialogFacts(previous, facts)
		}
		observation.dialogs[row.Key] = facts
		if row.Key == target {
			targetCount++
			observation.peer = editInputPeer(elem, row, owner)
		}
	}
	main := readFolderWithFacts(ctx, api, 0, 0, add)
	if _, flood := tgerr.AsFloodWait(main.err); flood {
		return nil, main.err
	}
	archive := readFolderWithFacts(ctx, api, 1, 0, add)
	if _, flood := tgerr.AsFloodWait(archive.err); flood {
		return nil, archive.err
	}
	markPlacementConflicts(&main, &archive)
	observation.scan = folderinventory.DialogScan{
		Main:    folderinventory.ScanStatus{Status: main.folder.Status, Reason: main.folder.Reason},
		Archive: folderinventory.ScanStatus{Status: archive.folder.Status, Reason: archive.folder.Reason},
	}
	if targetCount != 1 {
		observation.peer = nil
	}
	// Bracket dialog collection and use the latest filter for the write,
	// including fresh input peers for every entry we leave in place.
	observation.filter, err = readEditFilter(ctx, api, id)
	if err != nil {
		return nil, err
	}
	last, err := snapshotEditFilter(observation.filter, target, owner)
	if err != nil {
		return nil, err
	}
	if last != state {
		return nil, errEditFolderChanged
	}
	if targetCount == 0 && (main.err != nil || archive.err != nil) {
		return observation, errors.Join(main.err, archive.err)
	}
	return observation, nil
}

func editInputPeer(elem dialogs.Elem, row inventory.Dialog, owner string) tg.InputPeerClass {
	id, _ := strconv.ParseInt(row.PeerID, 10, 64)
	switch row.PeerType {
	case "user":
		if row.PeerID == owner {
			return &tg.InputPeerSelf{}
		}
		if u, ok := elem.Entities.User(id); ok && !u.Min && !u.Deleted && u.AccessHash != 0 {
			return &tg.InputPeerUser{UserID: id, AccessHash: u.AccessHash}
		}
	case "chat":
		if c, ok := elem.Entities.Chat(id); ok && !c.Left && !c.Deactivated &&
			row.Forbidden != nil && !*row.Forbidden {
			return &tg.InputPeerChat{ChatID: id}
		}
	case "channel":
		if c, ok := elem.Entities.Channel(id); ok && !c.Min && !c.Left && c.AccessHash != 0 &&
			row.Forbidden != nil && !*row.Forbidden {
			return &tg.InputPeerChannel{ChannelID: id, AccessHash: c.AccessHash}
		}
	}
	return nil
}

type folderEditMembership struct {
	Rule       string `json:"rule"`
	Pinned     bool   `json:"pinned"`
	Membership string `json:"membership"`
	Evidence   string `json:"evidence,omitempty"`
}

func (o *editObservation) folder(owner string) folderinventory.Folder {
	f := mapFilter(o.filter, owner)
	return folderinventory.Evaluate([]folderinventory.Folder{f}, &o.scan, o.dialogs, time.Now().UTC()).Folders[0]
}

func (o *editObservation) membership(filter *tg.DialogFilter, state editState, target inventory.Key, owner string) folderEditMembership {
	m := folderEditMembership{Rule: state.rule(), Pinned: state.Pinned, Membership: "unknown"}
	if state.Exclude != 0 {
		m.Membership, m.Evidence = "absent", "exclude"
		return m
	}
	if o.peer == nil {
		return m
	}
	f := mapFilter(filter, owner)
	// For this check the scan only needs to establish the target dialog.
	f.Rules.Pinned, f.Rules.Include, f.Rules.Exclude = nil, nil, nil
	rule := []folderinventory.RulePeer{{Key: target}}
	if state.Pinned {
		f.Rules.Pinned = rule
	}
	if state.Include != 0 {
		f.Rules.Include = rule
	}
	scan := folderinventory.DialogScan{
		Main:    folderinventory.ScanStatus{Status: inventory.Complete},
		Archive: folderinventory.ScanStatus{Status: inventory.Complete},
	}
	f = folderinventory.Evaluate([]folderinventory.Folder{f}, &scan,
		map[inventory.Key]folderinventory.Dialog{target: o.dialogs[target]}, time.Now().UTC()).Folders[0]
	if len(f.Members) == 1 {
		m.Membership, m.Evidence = "present", f.Members[0].Evidence
	} else if f.Status == inventory.Complete {
		m.Membership = "absent"
	}
	return m
}
