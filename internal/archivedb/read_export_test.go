package archivedb

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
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
		return writeMessage(ctx, tx, archiveTarget{channel: 725}, 0, 42, Observation{Source: gotd, Date: 123, Text: "Example", Media: "document",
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

func TestExportV2KeysSurviveMediaMigration(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "v2.sqlite")
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	o := Observation{Source: gotd, Date: 123, Text: "Legacy"}
	normalized, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(legacySchema + coverageSchema +
		fmt.Sprintf("PRAGMA application_id = %d; PRAGMA user_version = 2;", applicationID) + `
		INSERT INTO channels VALUES (725);
		INSERT INTO channel_sources VALUES (725, 'gotd', 'example', '', '', '');`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO message_observations VALUES
		(725, 42, 'gotd', ?, 123, 'Legacy', '', '', '', '', '', NULL, NULL, NULL, NULL)`, digest(normalized)); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	window := Window{From: "1970-01-01", To: "1970-01-01", Timezone: "UTC"}
	before, err := Export(ctx, path, 725, window)
	if err != nil || len(before.Observations) != 1 {
		t.Fatalf("v2 export: %+v, %v", before, err)
	}
	input := writeFixture(t, filepath.Join(dir, "export.json"), `{"channel":"example","channel_id":725,"messages":[
		{"id":42,"date":123,"text":"Legacy"},
		{"id":43,"date":123,"text":"Album item","media":"photo","grouped_id":9007199254740993}
	]}`)
	if _, err := Import(ctx, path, gotd, input); err != nil {
		t.Fatal(err)
	}
	after, err := Export(ctx, path, 725, window)
	if err != nil || len(after.Observations) != 2 || !reflect.DeepEqual(before.Observations[0], after.Observations[0]) ||
		after.Observations[1].GroupedID != "9007199254740993" {
		t.Fatalf("v2 export after migration: %+v, %v", after, err)
	}
	if thread, err := ContextObservation(ctx, path, before.Observations[0].Key, 0, 0); err != nil || thread.Target.ID != 42 {
		t.Fatalf("legacy key no longer resolves: %+v, %v", thread, err)
	}
}

func TestV3ArchiveCanAddBasicChatWithChannelIDCollision(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "v3.sqlite")
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec(legacySchema+coverageSchema+mediaSchema+
		fmt.Sprintf("PRAGMA application_id = %d; PRAGMA user_version = 3;", applicationID)+`
		INSERT INTO channels VALUES (725);
		INSERT INTO channel_sources VALUES (725, 'gotd', 'example', '', '', '');
		INSERT INTO message_observations (channel_id, message_id, source, digest, date, text, media,
			file_status, file_path, original_name, mime_type, grouped_id)
		VALUES (725, 42, 'gotd', ?, 123, 'Old album item', '', '', '', '', '', '56');`,
		digest([]byte("fixture"))); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	window := Window{From: "1970-01-01", To: "1970-01-01", Timezone: "UTC"}
	before, err := Export(ctx, path, 725, window)
	if err != nil || len(before.Observations) != 1 || before.Observations[0].GroupedID != "56" {
		t.Fatalf("v3 export = %+v, %v", before, err)
	}
	attempt, err := BeginFetch(ctx, path, CoverageOptions{ChannelID: -725, Window: window,
		CoverageScope: CoverageScope{Account: "sample", OwnerID: 101}})
	if err != nil {
		t.Fatal(err)
	}
	input := writeFixture(t, filepath.Join(dir, "chat.json"),
		`{"channel":"chat:725","channel_id":-725,"from":"1970-01-01","to":"1970-01-01","timezone":"UTC",
		  "messages":[{"id":42,"date":124,"text":"New group message"}]}`)
	if _, err := attempt.Publish(ctx, input); err != nil {
		t.Fatal(err)
	}
	after, err := Export(ctx, path, 725, window)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("chat fetch changed v3 channel export: %+v, %v", after, err)
	}
	chat, err := Context(ctx, path, -725, 42, 0, 0)
	if err != nil || chat.Target.Text != "New group message" {
		t.Fatalf("offline basic chat = %+v, %v", chat, err)
	}
}
