package assignment

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

var errRecordChanged = errors.New("assignment record changed")

// replaceRecord atomically persists progress while the caller holds the
// assignment directory's exclusive lock. expected is the digest read under
// that lock. The old record survives any failure before rename.
func replaceRecord(root *os.Root, expected string, rec Record) error {
	if !validRecord(rec) || rec.Schema != Schema {
		return errors.New("invalid assignment record")
	}
	var previous Record
	digest, err := planfile.Read(root, RecordName, &previous)
	if err != nil {
		return err
	}
	if digest != expected {
		return errRecordChanged
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	// Keep the same bound as planfile.Read; never publish an unreadable record.
	if len(data) > 64*1024 {
		return errors.New("assignment record exceeds the size limit")
	}
	name := ".pending-" + rand.Text()
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(name)
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := root.Rename(name, RecordName); err != nil {
		return err
	}
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := planfile.SyncDir(dir); err != nil {
		return fmt.Errorf("sync assignment directory: %w", err)
	}
	return nil
}
