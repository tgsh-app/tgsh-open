package collector

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

var (
	errEditFolderMissing = errors.New("folder_missing")
	errEditFolderKind    = errors.New("unsupported_folder")
	errEditFilterShape   = errors.New("unsupported_filter_shape")
	errEditFolderChanged = errors.New("folder_changed")
	errEditTargetPinned  = errors.New("target_pinned")
)

// Positions are one-based. Zero means the peer was absent from that list.
type editPositions struct {
	Include int `json:"include_position"`
	Exclude int `json:"exclude_position"`
}

func (p editPositions) valid() bool {
	return p.Include >= 0 && p.Exclude >= 0 && (p.Include == 0 || p.Exclude == 0)
}

type editState struct {
	Remainder string `json:"remainder_sha256"`
	Pinned    bool   `json:"pinned"`
	editPositions
}

func (s editState) valid() bool {
	return planfile.ValidHex(s.Remainder, sha256.Size) && s.editPositions.valid()
}

func (p editPositions) rule() string {
	switch {
	case p.Include != 0:
		return "include"
	case p.Exclude != 0:
		return "exclude"
	default:
		return "neither"
	}
}

func readEditFilter(ctx context.Context, api *tg.Client, id int) (*tg.DialogFilter, error) {
	reply, err := api.MessagesGetDialogFilters(ctx)
	if err != nil {
		return nil, err
	}
	if reply == nil {
		return nil, errEditFilterShape
	}
	var selected *tg.DialogFilter
	for _, raw := range reply.Filters {
		switch f := raw.(type) {
		case *tg.DialogFilter:
			if f.ID == id {
				if selected != nil {
					return nil, errEditFilterShape
				}
				selected = f
			}
		case *tg.DialogFilterChatlist:
			if f.ID == id {
				return nil, errEditFolderKind
			}
		}
	}
	if selected == nil {
		return nil, errEditFolderMissing
	}
	return selected, nil
}

// Fingerprint the entire wire shape apart from access hashes and the target's
// two editable entries. Keep the entries' positions separately for restoration.
func snapshotEditFilter(f *tg.DialogFilter, target inventory.Key, owner string) (editState, error) {
	shape := *f
	var state editState
	for _, list := range []struct {
		source []tg.InputPeerClass
		dest   *[]tg.InputPeerClass
		pos    *int
	}{
		{f.PinnedPeers, &shape.PinnedPeers, nil},
		{f.IncludePeers, &shape.IncludePeers, &state.Include},
		{f.ExcludePeers, &shape.ExcludePeers, &state.Exclude},
	} {
		*list.dest = make([]tg.InputPeerClass, 0, len(list.source))
		for i, raw := range list.source {
			peer, key := peerWithoutAccessHash(raw, owner)
			if peer == nil || !inventory.ValidID(key.PeerID) {
				return editState{}, errEditFilterShape
			}
			if key == target {
				if list.pos == nil {
					state.Pinned = true
				} else {
					if *list.pos != 0 {
						return editState{}, errEditFilterShape
					}
					*list.pos = i + 1
					continue
				}
			}
			*list.dest = append(*list.dest, peer)
		}
	}
	if !state.editPositions.valid() {
		return editState{}, errEditFilterShape
	}
	var wire bin.Buffer
	if err := shape.Encode(&wire); err != nil {
		return editState{}, errEditFilterShape
	}
	digest := sha256.Sum256(wire.Buf)
	state.Remainder = hex.EncodeToString(digest[:])
	return state, nil
}

func peerWithoutAccessHash(raw tg.InputPeerClass, owner string) (tg.InputPeerClass, inventory.Key) {
	switch p := raw.(type) {
	case *tg.InputPeerSelf:
		return &tg.InputPeerSelf{}, inventory.Key{PeerType: "user", PeerID: owner}
	case *tg.InputPeerUser:
		return &tg.InputPeerUser{UserID: p.UserID}, dialogKey("user", p.UserID)
	case *tg.InputPeerChat:
		return &tg.InputPeerChat{ChatID: p.ChatID}, dialogKey("chat", p.ChatID)
	case *tg.InputPeerChannel:
		return &tg.InputPeerChannel{ChannelID: p.ChannelID}, dialogKey("channel", p.ChannelID)
	case *tg.InputPeerUserFromMessage:
		ref, key := peerWithoutAccessHash(p.Peer, owner)
		if ref != nil && inventory.ValidID(key.PeerID) && p.MsgID > 0 {
			return &tg.InputPeerUserFromMessage{Peer: ref, MsgID: p.MsgID, UserID: p.UserID}, dialogKey("user", p.UserID)
		}
	case *tg.InputPeerChannelFromMessage:
		ref, key := peerWithoutAccessHash(p.Peer, owner)
		if ref != nil && inventory.ValidID(key.PeerID) && p.MsgID > 0 {
			return &tg.InputPeerChannelFromMessage{Peer: ref, MsgID: p.MsgID, ChannelID: p.ChannelID}, dialogKey("channel", p.ChannelID)
		}
	}
	return nil, inventory.Key{}
}

func changeEditFilter(f *tg.DialogFilter, before, after editPositions, peer tg.InputPeerClass) (*tg.DialogFilter, error) {
	candidate := *f
	for _, list := range []struct {
		slice      *[]tg.InputPeerClass
		old, fresh int
	}{
		{&candidate.IncludePeers, before.Include, after.Include},
		{&candidate.ExcludePeers, before.Exclude, after.Exclude},
	} {
		if list.old == list.fresh {
			continue
		}
		peers := slices.Clone(*list.slice)
		if list.old != 0 {
			peers = slices.Delete(peers, list.old-1, list.old)
		}
		if list.fresh != 0 {
			if peer == nil || list.fresh > len(peers)+1 {
				return nil, errEditFilterShape
			}
			peers = slices.Insert(peers, list.fresh-1, peer)
		}
		*list.slice = peers
	}
	return &candidate, nil
}
