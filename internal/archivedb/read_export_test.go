package archivedb

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestExportLegacyArchive(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "legacy.sqlite")
	payload := []byte("legacy attachment")
	if err := create(ctx, path, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DROP TABLE coverage_observations; PRAGMA user_version = 1"); err != nil {
			return err
		}
		if err := writeChannel(ctx, tx, 725, ChannelSource{Source: gotd, Name: "example"}); err != nil {
			return err
		}
		return writeMessage(ctx, tx, 725, 42, Observation{Source: gotd, Date: 123, Text: "Example", Media: "document",
			Attachment: &Attachment{Kind: "document", Status: stored, SHA256: digest(payload)}}, payload)
	}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	result, err := Export(ctx, path, 725, Window{From: "1970-01-01", To: "1970-01-01", Timezone: "UTC"})
	if err != nil || len(result.Observations) != 1 || len(result.Coverage.Unattributed) != 1 ||
		result.Coverage.Unattributed[0].Origin != "legacy" || len(result.Coverage.Days) != 1 ||
		result.Coverage.Days[0].Status != "need_check" {
		t.Fatalf("legacy export = %+v, %v", result, err)
	}
	var out bytes.Buffer
	if err := ExtractObservation(ctx, path, result.Observations[0].Key, &out); err != nil || !bytes.Equal(out.Bytes(), payload) {
		t.Fatalf("legacy extract = %q, %v", out.Bytes(), err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("offline reads changed legacy archive bytes: %v", err)
	}
}
