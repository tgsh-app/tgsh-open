package inventorydb

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/tgsh-app/tgsh-open"
)

const examples = "../../docs/contracts/inventory-v1/examples"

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
	old.Unread = &unread
	o.Folders.Main.Dialogs[1] = old
	importStatus(t, db, "A", "101", save(t, o), "published")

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
		{"foreign", "CREATE TABLE unrelated(x)", "does not belong"},
		{"version", fmt.Sprintf("PRAGMA application_id = %d; PRAGMA user_version = 99", applicationID), "schema version 99"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := filepath.Join(t.TempDir(), "inventory.sqlite")
			conn, err := sql.Open("sqlite", db)
			if err != nil {
				t.Fatal(err)
			}
			_, err = conn.Exec(tt.setup)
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
		})
	}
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
