package messagerecent

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

const (
	sendPlanFile      = "plan.json"
	sendIntentFile    = "intent.json"
	sendReceiptFile   = "receipt.json"
	sendConfirmedFile = "confirmed.json"
	maxSendText       = 4096
)

type sendPlan struct {
	Version     int    `json:"version"`
	Path        string `json:"plan_path"`
	Account     string `json:"account"`
	Owner       string `json:"owner_user_id"`
	Peer        peerID `json:"peer"`
	Text        string `json:"text"`
	OperationID string `json:"operation_id"`
	RandomID    int64  `json:"random_id,string"`
}

type sendIntent struct {
	Confirmation string `json:"confirmation"`
	Action       string `json:"action"`
	BaselineID   int    `json:"baseline_id,omitempty"`
}

type sendReceipt struct {
	Confirmation   string `json:"confirmation"`
	MessageID      int    `json:"message_id,omitempty"`
	Reason         string `json:"reason,omitempty"`
	RetryAfterSecs int64  `json:"retry_after_seconds,omitempty"`
}

func readSendText(input io.Reader) (string, error) {
	if input == nil {
		return "", errors.New("preview requires text on stdin")
	}
	raw, err := io.ReadAll(io.LimitReader(input, 4*maxSendText+1))
	if err != nil {
		return "", fmt.Errorf("read message text from stdin: %w", err)
	}
	if !validSendText(string(raw)) {
		return "", errors.New("stdin must contain nonblank UTF-8 text of at most 4096 characters")
	}
	return string(raw), nil
}

func validSendText(text string) bool {
	return len(text) <= 4*maxSendText && utf8.ValidString(text) &&
		utf8.RuneCountInString(text) <= maxSendText && strings.TrimSpace(text) != ""
}

func newSendPlan(path string, opts SendOptions, target peerID, text string) sendPlan {
	var operation [16]byte
	var random [8]byte
	rand.Read(operation[:])
	for binary.LittleEndian.Uint64(random[:]) == 0 {
		rand.Read(random[:])
	}
	return sendPlan{
		Version: 1, Path: path, Account: opts.Account, Owner: opts.ExpectedOwner,
		Peer: target, Text: text, OperationID: hex.EncodeToString(operation[:]),
		RandomID: int64(binary.LittleEndian.Uint64(random[:])),
	}
}
