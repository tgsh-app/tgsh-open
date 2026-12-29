// Package planfile stores private operation records on a local Unix filesystem.
package planfile

import (
	"crypto/rand"
	"crypto/sha256"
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

const maxPlanRecord = 64 * 1024

func planDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func ValidHex(value string, length int) bool {
	if len(value) != 2*length {
		return false
	}
	decoded, err := hex.DecodeString(value)
	return err == nil && hex.EncodeToString(decoded) == value
}

func CanonicalPath(path string) (string, error) {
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

func Create(path, name string, plan any) (string, error) {
	if err := mkdirPrivate(path); err != nil {
		return "", fmt.Errorf("create new --plan directory: %w", err)
	}
	root, err := Open(path)
	if err != nil {
		return "", err
	}
	defer root.Close()
	digest, err := Write(root, name, plan)
	if err != nil {
		return "", err
	}
	parent, err := os.Open(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	defer parent.Close()
	if err := SyncDir(parent); err != nil {
		return "", fmt.Errorf("sync plan parent directory: %w", err)
	}
	return digest, nil
}

func Open(path string) (*os.Root, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("open --plan directory: %w", err)
	}
	if !info.IsDir() || !privateMode(info) {
		return nil, errors.New("--plan must be a private directory")
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	dir, err := root.Open(".")
	if err != nil {
		root.Close()
		return nil, errors.New("--plan directory changed while opening it")
	}
	opened, err := dir.Stat()
	if err != nil || !os.SameFile(info, opened) || !privateMode(opened) {
		dir.Close()
		root.Close()
		return nil, errors.New("--plan directory changed while opening it")
	}
	private := privateObject(dir)
	dir.Close()
	if !private {
		root.Close()
		return nil, errors.New("--plan must be a private directory")
	}
	return root, nil
}

// Publish only complete, synced records, without replacing an existing record.
// The exclusive link can serve as a durable claim before a mutation.
func Write(root *os.Root, name string, value any) (string, error) {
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
	if err := SyncDir(dir); err != nil {
		return "", fmt.Errorf("sync plan directory: %w", err)
	}
	return planDigest(data), nil
}

func Read(root *os.Root, name string, value any) (string, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || !privateMode(info) {
		return "", fmt.Errorf("%s must be a private regular file", name)
	}
	file, err := root.Open(name)
	if err != nil {
		return "", err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || !privateMode(opened) {
		return "", fmt.Errorf("%s changed while opening it", name)
	}
	if !privateObject(file) {
		return "", fmt.Errorf("%s must be a private regular file", name)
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
