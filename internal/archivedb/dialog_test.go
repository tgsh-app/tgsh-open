package archivedb

import (
	"bytes"
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
)

func TestV4ArchiveMigrationWithOverlappingPrivateIDs(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "v4.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE channels` + archiveIDColumn + archiveTables + coverageSchema + mediaSchema +
		fmt.Sprintf("PRAGMA application_id = %d; PRAGMA user_version = 4;", applicationID) + `
		INSERT INTO channels VALUES (725), (-725);
		INSERT INTO channel_sources VALUES
			(725, 'gotd', 'example', '2026-01-01', '2026-01-01', 'UTC'),
			(-725, 'gotd', 'chat:725', '2026-01-01', '2026-01-01', 'UTC');
		INSERT INTO coverage_observations VALUES
			('channel-attempt', 725, 'gotd', 'sample', 101, 'live', 'request',
			 '2026-01-01', '2026-01-01', 'UTC', 1767225600, 1767312000, 'complete', 1767312000, 1767312060),
			('chat-attempt', -725, 'gotd', 'sample', 101, 'live', 'request',
			 '2026-01-01', '2026-01-01', 'UTC', 1767225600, 1767312000, 'complete', 1767312000, 1767312060);`); err != nil {
		t.Fatal(err)
	}
	blobHash := digest([]byte{1, 2, 3})
	if _, err := db.Exec(`INSERT INTO blobs VALUES (?, X'010203')`, blobHash); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO message_observations VALUES
			(725, 42, 'gotd', ?, 1767225600, 'numeric channel', 'document', 'stored', '42.bin',
			 'payload.bin', '', 3, NULL, NULL, ?, '86', '63', '', ''),
			(-725, 42, 'gotd', ?, 1767225600, 'numeric chat', '', '', '', '', '',
			 NULL, NULL, NULL, NULL, '', '', '', '');`,
		digest([]byte("channel")), blobHash, digest([]byte("chat"))); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	window := Window{From: "2026-01-01", To: "2026-01-01", Timezone: "UTC"}
	before := make(map[int64]ArchiveExport)
	for _, id := range []int64{725, -725} {
		exported, err := Export(ctx, path, id, window)
		if err != nil || len(exported.Observations) != 1 || len(exported.Coverage.Observations) != 1 {
			t.Fatalf("v4 export for %d = %+v, %v", id, exported, err)
		}
		before[id] = exported
	}

	for _, owner := range []int64{101, 102} {
		dialog, err := NewDialogID(owner, 725)
		if err != nil {
			t.Fatal(err)
		}
		scope := CoverageOptions{DialogID: dialog, Window: window, CoverageScope: CoverageScope{Account: "sample", OwnerID: owner}}
		attempt, err := BeginFetch(ctx, path, scope)
		if err != nil {
			t.Fatal(err)
		}
		staged := writeFixture(t, filepath.Join(dir, fmt.Sprintf("staged-%d.json", owner)), fmt.Sprintf(
			`{"channel":"user:725","dialog_id":%q,"from":"2026-01-01","to":"2026-01-01","timezone":"UTC",
			  "messages":[{"id":42,"date":1767225600,"text":"private %d","direction":"incoming"}]}`, dialog, owner))
		if _, err := attempt.Publish(ctx, staged); err != nil {
			t.Fatal(err)
		}
		view, err := ShowDialog(ctx, path, dialog)
		if err != nil || len(view.Messages) != 1 || view.Messages[0].Text != fmt.Sprintf("private %d", owner) {
			t.Fatalf("view after migration for %s = %+v, %v", dialog, view, err)
		}
	}
	for id, original := range before {
		exported, err := Export(ctx, path, id, window)
		if err != nil || !reflect.DeepEqual(exported, original) {
			t.Fatalf("migration changed export for %d: %+v, %v", id, exported, err)
		}
	}
	var data bytes.Buffer
	if err := ExtractObservation(ctx, path, before[725].Observations[0].Key, &data); err != nil || !bytes.Equal(data.Bytes(), []byte{1, 2, 3}) {
		t.Fatalf("migration changed attachment: %x, %v", data.Bytes(), err)
	}
}

func TestPrivateImportRequiresVerifiedScopeAndProvenance(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.sqlite")
	scope := CoverageOptions{DialogID: "user:101:725", Window: Window{From: "2026-01-01", To: "2026-01-01", Timezone: "UTC"},
		CoverageScope: CoverageScope{Account: "sample", OwnerID: 102}}
	if _, err := BeginFetch(ctx, path, scope); err == nil {
		t.Fatal("attempt accepted another owner")
	}
	scope.OwnerID = 101
	attempt, err := BeginFetch(ctx, path, scope)
	if err != nil {
		t.Fatal(err)
	}
	for i, dialog := range []DialogID{"user:102:725", "user:101:726", scope.DialogID} {
		staged := writeFixture(t, filepath.Join(dir, fmt.Sprintf("staged-%d.json", i)), fmt.Sprintf(
			`{"channel":"user:725","dialog_id":%q,"from":"2026-01-01","to":"2026-01-01","timezone":"UTC",
			  "messages":[{"id":42,"date":1767225600,"text":"valid","direction":"incoming"},
			              {"id":43,"date":1767225600,"text":"missing direction"}]}`, dialog))
		if _, err := Import(ctx, path, gotd, staged); err == nil {
			t.Fatal("local import accepted private staging data")
		}
		if _, err := attempt.Publish(ctx, staged); err == nil {
			t.Fatalf("invalid staging accepted for %s", dialog)
		}
		if _, err := ShowDialog(ctx, path, scope.DialogID); err == nil {
			t.Fatalf("invalid staging published rows for %s", dialog)
		}
	}
}
