package archivedb

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// DialogID identifies an ordinary private dialog in one verified account.
type DialogID string

func NewDialogID(owner, peer int64) (DialogID, error) {
	if owner <= 0 || peer <= 0 {
		return "", errors.New("private dialog requires positive owner and peer IDs")
	}
	return DialogID(fmt.Sprintf("user:%d:%d", owner, peer)), nil
}

func ParseDialogID(value string) (DialogID, error) {
	id := DialogID(value)
	if _, _, ok := id.users(); !ok {
		return "", errors.New("--dialog must be user:<owner_id>:<peer_id>")
	}
	return id, nil
}

func (id DialogID) users() (owner, peer int64, ok bool) {
	prefix, rest, _ := strings.Cut(string(id), ":")
	a, b, _ := strings.Cut(rest, ":")
	owner, errA := strconv.ParseInt(a, 10, 64)
	peer, errB := strconv.ParseInt(b, 10, 64)
	return owner, peer, prefix == "user" && errA == nil && errB == nil && owner > 0 && peer > 0 &&
		strconv.FormatInt(owner, 10) == a && strconv.FormatInt(peer, 10) == b
}

type UserProvenance struct {
	OwnerID       int64  `json:"owner_id"`
	ParticipantID int64  `json:"participant_id"`
	SenderID      int64  `json:"sender_id"`
	Direction     string `json:"direction"`
}

func (id DialogID) provenance(direction string) (*UserProvenance, error) {
	owner, peer, ok := id.users()
	p := UserProvenance{OwnerID: owner, ParticipantID: peer, Direction: direction}
	switch {
	case ok && direction == "outgoing":
		p.SenderID = owner
	case ok && direction == "incoming" && owner != peer:
		p.SenderID = peer
	default:
		return nil, errors.New("invalid private message provenance")
	}
	return &p, nil
}

type archiveTarget struct {
	channel int64
	dialog  DialogID
}

func (a archiveTarget) valid() bool {
	if a.dialog == "" {
		return ValidArchiveID(a.channel)
	}
	_, _, ok := a.dialog.users()
	return a.channel == 0 && ok
}

// STRICT ANY preserves the existing INTEGER keys and keeps TEXT keys distinct.
func (a archiveTarget) key() any {
	if a.dialog != "" {
		return string(a.dialog)
	}
	return a.channel
}

func readTarget(key any) (archiveTarget, error) {
	var target archiveTarget
	switch id := key.(type) {
	case int64:
		target.channel = id
	case string:
		target.dialog = DialogID(id)
	}
	if !target.valid() {
		return archiveTarget{}, errors.New("invalid archive identity in database")
	}
	return target, nil
}
