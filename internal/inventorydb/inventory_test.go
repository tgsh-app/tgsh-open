package inventorydb

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const examples = "../../docs/contracts/inventory-v1/examples"

func TestFolderSnapshotsAndInventoryCompatibility(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	importStatus(t, path, "A", "101", sample("a-complete"), "published")
	before := readBytes(t, path)
	dialogs := view(t, path, "A")
	if _, err := ShowFolders(ctx, path, "A"); err == nil || !strings.Contains(err.Error(), "no folder snapshot") {
		t.Fatalf("folders show before first save: %v", err)
	}
	if owner, err := FolderOwner(ctx, path, "A"); err != nil || owner != "101" {
		t.Fatalf("folder owner = %q, %v", owner, err)
	}
	empty := folderinventory.Snapshot{
		ObservedAt: time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC), Complete: true, Folders: []folderinventory.Folder{},
	}
	if _, err := SaveFolders(ctx, path, "A", "202", empty); err == nil || !strings.Contains(err.Error(), "bound to owner") {
		t.Fatalf("wrong owner save: %v", err)
	}
	if _, err := SaveFolders(ctx, path, "alias", "101", empty); err == nil || !strings.Contains(err.Error(), "already bound") {
		t.Fatalf("alias save: %v", err)
	}
	if !bytes.Equal(before, readBytes(t, path)) {
		t.Fatal("folder reads and rejected saves changed the database")
	}
	snapshot := empty
	snapshot.ObservedAt = empty.ObservedAt.Add(time.Nanosecond)
	key := inventory.Key{PeerType: "channel", PeerID: "123"}
	snapshot.Folders = []folderinventory.Folder{{
		ID: 2, Title: "Example", Kind: "shared", Status: inventory.Complete,
		Rules:   folderinventory.Rules{Pinned: []folderinventory.RulePeer{{Key: key}}},
		Members: []folderinventory.Member{{Key: key, Kind: "broadcast", Username: new("example"), Evidence: "pinned"}},
	}}
	saved, err := SaveFolders(ctx, path, "A", "101", snapshot)
	if err != nil {
		t.Fatal(err)
	}
	offline, err := ShowFolders(ctx, path, "A")
	if err != nil || !reflect.DeepEqual(saved, offline) {
		t.Fatalf("offline snapshot = %+v, %v, want %+v", offline, err, saved)
	}
	if got := view(t, path, "A"); !reflect.DeepEqual(got, dialogs) {
		t.Fatalf("folder save changed existing dialog inventory: %+v", got)
	}
	if _, err := SaveFolders(ctx, path, "A", "101", empty); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("stale folder save: %v", err)
	}
	partial := empty
	partial.ObservedAt = snapshot.ObservedAt.Add(time.Nanosecond)
	partial.Complete = false
	partial.Folders = []folderinventory.Folder{{
		ID: 2, Kind: "ordinary", Status: inventory.Partial,
		Members: []folderinventory.Member{}, Reasons: []string{"unknown_mute_state"},
	}}
	if _, err := SaveFolders(ctx, path, "A", "101", partial); err != nil {
		t.Fatal(err)
	}
	if got, err := ShowFolders(ctx, path, "A"); err != nil || !reflect.DeepEqual(got.Snapshot, partial) {
		t.Fatalf("newest partial snapshot = %+v, %v", got, err)
	}

	folderFirst := filepath.Join(t.TempDir(), "folders-first.sqlite")
	if _, err := SaveFolders(ctx, folderFirst, "B", "202", empty); err != nil {
		t.Fatal(err)
	}
	if _, err := Show(ctx, folderFirst, "B"); err == nil || !strings.Contains(err.Error(), "no dialog inventory snapshot") {
		t.Fatalf("dialog show for folders-only profile: %v", err)
	}
	importStatus(t, folderFirst, "B", "", sample("b-complete"), "published")
	if got, err := ShowFolders(ctx, folderFirst, "B"); err != nil || !reflect.DeepEqual(got.Snapshot, empty) {
		t.Fatalf("empty snapshot after dialog import = %+v, %v", got, err)
	}
	if _, err := ShowFolders(ctx, folderFirst, "A"); err == nil || !strings.Contains(err.Error(), "unknown profile") {
		t.Fatalf("folders show crossed profiles: %v", err)
	}
}

func sample(name string) string {
	return filepath.Join(examples, name+".json")
}

func snapshot(t *testing.T, name string) *inventory.Observation {
	t.Helper()
	o, err := inventory.ReadFile(sample(name))
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func save(t *testing.T, o *inventory.Observation) string {
	t.Helper()
	var buf bytes.Buffer
	if err := inventory.WriteJSON(&buf, o); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "snapshot.json")
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func importStatus(t *testing.T, db, profile, owner, file, want string) {
	t.Helper()
	result, err := Import(t.Context(), db, profile, owner, file)
	if err != nil || result.Status != want || result.Profile != profile {
		t.Fatalf("import %q into %q = %+v, %v, want %q", file, profile, result, err, want)
	}
}

func view(t *testing.T, db, profile string) View {
	t.Helper()
	result, err := Show(t.Context(), db, profile)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestImportProfilesAndOrdering(t *testing.T) {
	name := "my chats#%.sqlite"
	if runtime.GOOS != "windows" {
		name = "my chats?#%.sqlite"
	}
	db := filepath.Join(t.TempDir(), name)
	a, b, partial := sample("a-complete"), sample("b-complete"), sample("a-partial")
	if _, err := Import(t.Context(), db, "A", "", a); err == nil {
		t.Fatal("first import without owner succeeded")
	}
	if _, err := Import(t.Context(), db, "A", "202", a); err == nil {
		t.Fatal("first import with incorrect owner succeeded")
	}
	if _, err := os.Stat(db); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("failed first import created the database: %v", err)
	}
	importStatus(t, db, "A", "101", partial, "partial")
	attempt := view(t, db, "A")
	if attempt.LastComplete != nil || attempt.Dialogs != nil || attempt.LastAttempt.Complete ||
		attempt.LastAttempt.Archive.Reason != inventory.ReadError {
		t.Fatalf("unexpected partial-only state: %+v", attempt)
	}
	info, err := os.Stat(db)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("database mode %o, want 0600", info.Mode().Perm())
	}
	importStatus(t, db, "B", "202", b, "published")
	bView := view(t, db, "B")
	importStatus(t, db, "A", "", a, "published")
	importStatus(t, db, "A", "101", a, "replay")
	importStatus(t, db, "A", "", partial, "replay")
	aView := view(t, db, "A")
	if aView.OwnerUserID != "101" || !reflect.DeepEqual(aView.LastAttempt, attempt.LastAttempt) ||
		aView.LastComplete == nil || !aView.LastComplete.Complete || len(aView.Dialogs) != 3 {
		t.Fatalf("unexpected full state after a later partial: %+v", aView)
	}
	later := snapshot(t, "a-partial")
	later.FinishedAt = "2026-12-10T10:00:10.000000001Z"
	importStatus(t, db, "A", "", save(t, later), "partial")
	aView = view(t, db, "A")
	if aView.LastAttempt.FinishedAt != later.FinishedAt || len(aView.Dialogs) != 3 {
		t.Fatalf("later partial affected full state: %+v", aView)
	}
	for _, tt := range []struct{ profile, bind, file string }{
		{"A", "", b}, {"A", "202", b}, {"A", "202", a}, {"alias", "101", a}, {"C", "", a},
	} {
		if _, err := Import(t.Context(), db, tt.profile, tt.bind, tt.file); err == nil {
			t.Errorf("accepted incorrect binding %+v", tt)
		}
	}
	stale := snapshot(t, "a-complete")
	stale.FinishedAt = "2026-12-10T09:00:09.999999999Z"
	staleFile := save(t, stale)
	importStatus(t, db, "A", "", staleFile, "stale")
	importStatus(t, db, "A", "", staleFile, "replay")
	// A stale observation still reserves its finish time for conflict detection.
	stale.Folders.Main.Dialogs[0].Title = nil
	if _, err := Import(t.Context(), db, "A", "", save(t, stale)); err == nil || !strings.Contains(err.Error(), "conflicting inventory") {
		t.Fatalf("same-time stale conflict returned %v", err)
	}
	for profile, want := range map[string]View{"A": aView, "B": bView} {
		if got := view(t, db, profile); !reflect.DeepEqual(got, want) {
			t.Errorf("profile %q changed: %+v", profile, got)
		}
	}
	if _, err := Show(t.Context(), db, "alias"); err == nil {
		t.Fatal("conflicting bind created a profile")
	}
}

func TestPublishTypedRowsAndEmptyComplete(t *testing.T) {
	db := filepath.Join(t.TempDir(), "inventory.sqlite")
	o := snapshot(t, "a-complete")
	old := o.Folders.Main.Dialogs[1]
	unread := json.Number("18446744073709551616")
	username, pinned, muted := "sample_a", true, false
	old.Username, old.Pinned, old.Muted = &username, &pinned, &muted
	old.Unread = &unread
	o.Folders.Main.Dialogs[1] = old
	importStatus(t, db, "A", "101", save(t, o), "published")

	b := snapshot(t, "b-complete")
	bUsername := "sample_b"
	b.Folders.Main.Dialogs[0].Key = old.Key // The same typed key in a different profile.
	b.Folders.Main.Dialogs[0].Username = &bUsername
	importStatus(t, db, "B", "202", save(t, b), "published")
	bView := view(t, db, "B")

	o.FinishedAt = "2026-12-10T09:00:11Z"
	o.Folders.Main.Count = "1"
	o.Folders.Main.Dialogs = []inventory.Dialog{{Key: inventory.Key{PeerType: "user", PeerID: "733"}, Kind: "dm"}}
	o.Folders.Archive.Dialogs = []inventory.Dialog{{Key: old.Key, Kind: old.Kind}}
	importStatus(t, db, "A", "", save(t, o), "published")
	got := view(t, db, "A")
	want := []inventory.LocatedDialog{
		{Folder: "main", Dialog: o.Folders.Main.Dialogs[0]},
		{Folder: "archive", Dialog: old},
	}
	if !reflect.DeepEqual(got.Dialogs, want) {
		t.Fatalf("current rows = %+v, want %+v", got.Dialogs, want)
	}
	conn, err := open(db, false)
	if err != nil {
		t.Fatal(err)
	}
	var peerType, peerID, folder, count string
	err = conn.QueryRow(`
SELECT peer_type, peer_id, folder, unread FROM dialogs
WHERE profile = 'A' AND peer_type = 'chat' AND peer_id = '733'`).Scan(&peerType, &peerID, &folder, &count)
	conn.Close()
	if err != nil || peerType != "chat" || peerID != "733" || folder != "archive" || count != unread.String() {
		t.Fatalf("direct row = %q %q %q %q, %v", peerType, peerID, folder, count, err)
	}

	o.FinishedAt = "2026-12-10T09:00:12Z"
	empty := inventory.Folder{Status: inventory.Complete, Count: "0", Dialogs: []inventory.Dialog{}}
	o.Folders = inventory.Folders{Main: empty, Archive: empty}
	importStatus(t, db, "A", "", save(t, o), "published")
	got = view(t, db, "A")
	if got.LastComplete == nil || got.LastComplete.Main.Count != 0 || got.LastComplete.Archive.Count != 0 ||
		got.Dialogs == nil || len(got.Dialogs) != 0 {
		t.Fatalf("empty complete: %+v", got)
	}
	conn, err = open(db, false)
	if err != nil {
		t.Fatal(err)
	}
	var aRows, bRows int
	err = conn.QueryRow(`SELECT count(*) FILTER (WHERE profile = 'A'),
    count(*) FILTER (WHERE profile = 'B') FROM dialogs`).Scan(&aRows, &bRows)
	conn.Close()
	if err != nil || aRows != 0 || bRows != 3 {
		t.Fatalf("direct rows after disappearance: A = %d, B = %d, %v", aRows, bRows, err)
	}

	o.FinishedAt = "2026-12-10T09:00:13Z"
	o.Folders.Main.Count = "1"
	o.Folders.Main.Dialogs = []inventory.Dialog{{Key: old.Key, Kind: old.Kind}}
	importStatus(t, db, "A", "", save(t, o), "published")
	if got, want := view(t, db, "A").Dialogs, []inventory.LocatedDialog{{Folder: "main", Dialog: old}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("returning rows = %+v, want %+v", got, want)
	}
	if got := view(t, db, "B"); !reflect.DeepEqual(got, bView) {
		t.Fatalf("profile B changed: %+v", got)
	}
}

func TestFinishTimeOrder(t *testing.T) {
	db := filepath.Join(t.TempDir(), "inventory.sqlite")
	o := snapshot(t, "a-complete")
	o.StartedAt = "2016-12-31T23:59:59Z"
	for _, tt := range []struct{ finish, bind, status string }{
		{"2016-12-31T23:59:59.999999999Z", "101", "published"},
		{"2016-12-31T23:59:60Z", "", "published"},
		{"2016-12-31T23:59:60.000000002Z", "", "published"},
		{"2016-12-31T23:59:60.000000001Z", "", "stale"},
		{"2017-01-01T00:00:00Z", "", "published"},
		{"2016-12-31T23:59:60.999999999Z", "", "stale"},
	} {
		o.FinishedAt = tt.finish
		importStatus(t, db, "A", tt.bind, save(t, o), tt.status)
	}
	// This spelling refers to an already imported instant but has different bytes.
	o.FinishedAt = "2017-01-01T00:00:00.0Z"
	before := readBytes(t, db)
	if _, err := Import(t.Context(), db, "A", "", save(t, o)); err == nil || !strings.Contains(err.Error(), "conflicting inventory") {
		t.Fatalf("equivalent finish time returned %v", err)
	}
	if after := readBytes(t, db); !bytes.Equal(before, after) {
		t.Fatal("same-time conflict changed the SQLite file")
	}
}

func TestRejectUnsupportedDatabases(t *testing.T) {
	for _, tt := range []struct{ name, setup, message string }{
		{"foreign", "", "does not belong"},
		{"candidate-v1", fmt.Sprintf("PRAGMA application_id = %d; PRAGMA user_version = 1", applicationID), "schema version 1"},
		{"version", fmt.Sprintf("PRAGMA application_id = %d; PRAGMA user_version = 99", applicationID), "schema version 99"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := filepath.Join(t.TempDir(), "inventory.sqlite")
			conn, err := sql.Open("sqlite", db)
			if err != nil {
				t.Fatal(err)
			}
			_, err = conn.Exec(`CREATE TABLE observations(summary_json TEXT);
INSERT INTO observations VALUES ('committed'); ` + tt.setup)
			conn.Close()
			if err != nil {
				t.Fatal(err)
			}
			before := readBytes(t, db)
			if _, err := Show(t.Context(), db, "A"); err == nil || !strings.Contains(err.Error(), tt.message) {
				t.Fatalf("show returned %v, want %q", err, tt.message)
			}
			if _, err := Import(t.Context(), db, "A", "101", sample("a-complete")); err == nil || !strings.Contains(err.Error(), tt.message) {
				t.Fatalf("import returned %v, want %q", err, tt.message)
			}
			if after := readBytes(t, db); !bytes.Equal(before, after) {
				t.Fatal("unsupported database changed")
			}

			makeHotJournal(t, db)
			before = readBytes(t, db)
			journal := readBytes(t, db+"-journal")
			if _, err := Import(t.Context(), db, "A", "101", sample("a-complete")); err == nil || !strings.Contains(err.Error(), tt.message) {
				t.Fatalf("import with hot journal returned %v, want %q", err, tt.message)
			}
			if !bytes.Equal(before, readBytes(t, db)) || !bytes.Equal(journal, readBytes(t, db+"-journal")) {
				t.Fatal("import changed unsupported database or journal")
			}
		})
	}
}

func TestImportRecoversHotJournal(t *testing.T) {
	db := filepath.Join(t.TempDir(), "inventory.sqlite")
	importStatus(t, db, "A", "101", sample("a-complete"), "published")
	want := view(t, db, "A")

	makeHotJournal(t, db)
	before, journal := readBytes(t, db), readBytes(t, db+"-journal")
	if _, err := Show(t.Context(), db, "A"); err == nil {
		t.Fatal("show succeeded on a database requiring rollback")
	}
	if !bytes.Equal(before, readBytes(t, db)) || !bytes.Equal(journal, readBytes(t, db+"-journal")) {
		t.Fatal("show changed the database or journal")
	}

	importStatus(t, db, "A", "", sample("a-partial"), "partial")
	want.LastAttempt = snapshot(t, "a-partial").Summary()
	if got := view(t, db, "A"); !reflect.DeepEqual(got, want) {
		t.Fatalf("view after recovery = %+v, want %+v", got, want)
	}
	if _, err := os.Stat(db + "-journal"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("hot journal remained after recovery: %v", err)
	}
}

const (
	hotJournalDBEnv = "TGSH_OPEN_TEST_HOT_JOURNAL_DB"
	hotJournalExit  = 42
	spillMarker     = "interrupted inventory write"
)

func makeHotJournal(t *testing.T, path string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHotJournalWriter$")
	cmd.Env = append(os.Environ(), hotJournalDBEnv+"="+path)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != hotJournalExit {
		t.Fatalf("interrupted writer: %v\n%s", err, out)
	}
	if !bytes.Contains(readBytes(t, path), []byte(spillMarker)) {
		t.Fatal("uncommitted update never reached the database file")
	}
	var sqliteErr *sqlite.Error
	if err := inspect(t.Context(), path); !errors.As(err, &sqliteErr) || sqliteErr.Code() != sqlite3.SQLITE_READONLY_ROLLBACK {
		t.Fatalf("read-only inspect: %v, want SQLITE_READONLY_ROLLBACK", err)
	}
}

func TestHotJournalWriter(t *testing.T) {
	path := os.Getenv(hotJournalDBEnv)
	if path == "" {
		t.Skip("subprocess fixture")
	}
	conn, err := open(path, true)
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.ExecContext(t.Context(), `
PRAGMA journal_mode = DELETE;
PRAGMA synchronous = FULL;
PRAGMA cache_size = 1;
PRAGMA cache_spill = ON;
BEGIN IMMEDIATE;
UPDATE observations SET summary_json = '`+spillMarker+`';
CREATE TABLE spill (payload BLOB);
WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i < 128)
INSERT INTO spill SELECT zeroblob(4096) FROM n;`)
	if err != nil {
		t.Fatal(err)
	}
	// Exit without committing, rolling back, or closing the connection.
	os.Exit(hotJournalExit)
}

func readBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestConcurrentImports(t *testing.T) {
	db := filepath.Join(t.TempDir(), "inventory.sqlite")
	type imported struct {
		result ImportResult
		err    error
	}
	start := make(chan struct{})
	imports := []struct{ profile, owner, file string }{
		{"A", "101", sample("a-complete")}, {"A", "101", sample("a-complete")},
		{"A", "101", sample("a-partial")}, {"B", "202", sample("b-complete")},
	}
	done := make(chan imported, len(imports))
	for _, task := range imports {
		go func() {
			<-start
			result, err := Import(t.Context(), db, task.profile, task.owner, task.file)
			done <- imported{result, err}
		}()
	}
	close(start)
	counts := map[string]int{}
	for range imports {
		response := <-done
		if response.err != nil {
			t.Error(response.err)
		}
		counts[response.result.Status]++
	}
	if !reflect.DeepEqual(counts, map[string]int{"published": 2, "replay": 1, "partial": 1}) {
		t.Fatalf("concurrent statuses = %v", counts)
	}
	a, b := view(t, db, "A"), view(t, db, "B")
	if a.OwnerUserID != "101" || b.OwnerUserID != "202" || a.LastComplete == nil || b.LastComplete == nil ||
		a.LastAttempt.Complete || !b.LastAttempt.Complete || len(a.Dialogs) != 3 || len(b.Dialogs) != 3 {
		t.Fatalf("concurrent A = %+v, B = %+v", a, b)
	}
}
