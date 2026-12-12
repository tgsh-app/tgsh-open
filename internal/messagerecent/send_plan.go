package messagerecent

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const (
	sendPlanFile      = "plan.json"
	sendIntentFile    = "intent.json"
	sendReceiptFile   = "receipt.json"
	sendConfirmedFile = "confirmed.json"
	maxSendText       = 4096
	maxPlanRecord     = 64 * 1024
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

func planDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func validHex(value string, length int) bool {
	if len(value) != 2*length {
		return false
	}
	decoded, err := hex.DecodeString(value)
	return err == nil && hex.EncodeToString(decoded) == value
}

func canonicalPlanPath(path string) (string, error) {
	if strings.TrimSpace(path) == "" || !utf8.ValidString(path) {
		return "", errors.New("--plan must name a directory")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(absolute))
	if err != nil {
		return "", fmt.Errorf("resolve plan parent directory: %w", err)
	}
	return filepath.Join(parent, filepath.Base(absolute)), nil
}

func saveSendPlan(plan sendPlan) (string, error) {
	if err := os.Mkdir(plan.Path, 0700); err != nil {
		return "", fmt.Errorf("create new --plan directory: %w", err)
	}
	root, err := openSendPlan(plan.Path)
	if err != nil {
		return "", err
	}
	defer root.Close()
	digest, err := writePlanRecord(root, sendPlanFile, plan)
	if err != nil {
		return "", err
	}
	parent, err := os.Open(filepath.Dir(plan.Path))
	if err != nil {
		return "", err
	}
	defer parent.Close()
	if err := parent.Sync(); err != nil {
		return "", fmt.Errorf("sync plan parent directory: %w", err)
	}
	return digest, nil
}

func openSendPlan(path string) (*os.Root, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("open --plan directory: %w", err)
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("--plan must be a private directory")
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) || opened.Mode().Perm()&0077 != 0 {
		root.Close()
		return nil, errors.New("--plan directory changed while opening it")
	}
	return root, nil
}

// Publish only complete, synced records, without replacing an existing record.
// The exclusive intent link is shared by confirmation and cancellation.
func writePlanRecord(root *os.Root, name string, value any) (string, error) {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return "", err
	}
	data = append(data, '\n')
	if len(data) > maxPlanRecord {
		return "", errors.New("plan record exceeds the size limit")
	}
	temp := ".pending-" + rand.Text()
	file, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	defer root.Remove(temp)
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return "", err
	}
	if err := root.Link(temp, name); err != nil {
		return "", err
	}
	dir, err := root.Open(".")
	if err != nil {
		return "", err
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return "", fmt.Errorf("sync plan directory: %w", err)
	}
	return planDigest(data), nil
}

func readPlanRecord(root *os.Root, name string, value any) (string, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return "", fmt.Errorf("%s must be a private regular file", name)
	}
	file, err := root.Open(name)
	if err != nil {
		return "", err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || opened.Mode().Perm()&0077 != 0 {
		return "", fmt.Errorf("%s changed while opening it", name)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxPlanRecord+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxPlanRecord || !utf8.Valid(data) || json.Unmarshal(data, value) != nil {
		return "", fmt.Errorf("invalid %s", name)
	}
	return planDigest(data), nil
}
