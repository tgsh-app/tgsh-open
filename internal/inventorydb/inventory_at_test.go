package inventorydb

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/tgsh-app/tgsh-open"
)

func inventoryAtTestRead(t *testing.T, path string, selector InventoryAtSelector) InventoryAtView {
	t.Helper()
	var got InventoryAtView
	err := readSnapshots(t.Context(), path, func(tx *sql.Tx, _ int32) error {
		var err error
		got, err = ReadInventoryAtTx(t.Context(), tx, selector, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
		if err != nil {
			return err
		}
		// The reader must leave the caller's transaction available for other blocks.
		var active int
		return tx.QueryRowContext(t.Context(), "SELECT 1").Scan(&active)
	})
	if err != nil {
		t.Fatal(err)
	}
	// Use the unchanged local contract, with no remote schema resolution.
	data, err := os.ReadFile("../../docs/contracts/account-overview-v1/schema.json")
	if err != nil {
		t.Fatal(err)
	}
	schemaDoc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	if err := compiler.AddResource("urn:account-overview:v1", schemaDoc); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile("urn:account-overview:v1")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(doc); err != nil {
		t.Fatalf("slice does not satisfy account-overview v1: %v", err)
	}
	return got
}

func inventoryAtTestDialog(t *testing.T, got InventoryAtView, key inventory.Key) InventoryAtDialog {
	t.Helper()
	for _, row := range got.Inventory.Dialogs {
		if row.Key == key {
			return row
		}
	}
	t.Fatalf("missing key %+v", key)
	return InventoryAtDialog{}
}

func TestInventoryAtTimelineAndNoFutureEvidence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	old, partial, next := snapshot(t, "a-complete"), snapshot(t, "a-partial"), snapshot(t, "a-next")
	partial.StartedAt, partial.FinishedAt = "2026-12-10T09:15:00Z", "2026-12-10T09:15:10Z"
	// A later subtype, title and optional flag must not fill a past entry.
	next.Folders.Archive.Dialogs[0].Kind = "supergroup"
	next.Folders.Archive.Dialogs[0].Title = new("Fictional future title")
	next.Folders.Archive.Dialogs[0].Forbidden = new(true)
	importStatus(t, path, "A", "101", save(t, old), "published")
	importStatus(t, path, "A", "", save(t, partial), "partial")
	importStatus(t, path, "A", "", save(t, next), "published")
	importStatus(t, path, "B", "202", sample("b-complete"), "published")
	before := readBytes(t, path)
	ordinary := view(t, path, "A")
	diffBefore, err := DiffSnapshots(t.Context(), path, "A", old.FinishedAt, next.FinishedAt)
	if err != nil {
		t.Fatal(err)
	}
	summaryBefore := summaryPair(t, path, SnapshotSelector{Profile: "A"}, SnapshotSelector{Profile: "B"})
	channel := inventory.Key{PeerType: "channel", PeerID: "1000123456"}
	for _, spec := range []struct{ cutoff, selected, attempt string }{
		{old.FinishedAt, old.FinishedAt, old.FinishedAt},
		{partial.FinishedAt, old.FinishedAt, partial.FinishedAt},
		{next.FinishedAt, next.FinishedAt, next.FinishedAt},
	} {
		got := inventoryAtTestRead(t, path, InventoryAtSelector{Profile: "A", AsOf: spec.cutoff})
		if got.OwnerUserID != "101" || got.Folders != nil || got.Truncated || len(got.Inventory.Dialogs) != 3 ||
			got.Inventory.Selected.FinishedAt != spec.selected || got.Inventory.LastAttempt.FinishedAt != spec.attempt ||
			got.Inventory.LastComplete == nil || got.Inventory.LastComplete.FinishedAt != spec.selected {
			t.Fatalf("slice at %s = %+v", spec.cutoff, got)
		}
		entry := inventoryAtTestDialog(t, got, channel)
		if spec.selected == old.FinishedAt {
			if !reflect.DeepEqual(entry.Lists, []string{"main"}) || entry.Kind != nil {
				t.Fatalf("future kind or placement in past: %+v", entry)
			}
			// An old row not overwritten by publication still proves its own kind.
			chat := inventoryAtTestDialog(t, got, inventory.Key{PeerType: "chat", PeerID: "733"})
			if chat.Kind == nil || *chat.Kind != "group" {
				t.Fatalf("retained historical kind lost: %+v", chat)
			}
		} else if entry.Kind == nil || *entry.Kind != "supergroup" || !reflect.DeepEqual(entry.Lists, []string{"archive"}) {
			t.Fatalf("current confirmed kind or placement lost: %+v", entry)
		}
		data, _ := json.Marshal(got)
		for _, forbidden := range []string{"title", "username", "forbidden", "role", "profile", path, "Fictional"} {
			if bytes.Contains(data, []byte(forbidden)) {
				t.Fatalf("slice disclosed %q", forbidden)
			}
		}
	}
	// Exact selection leaves the latest pointers relative to the cutoff.
	got := inventoryAtTestRead(t, path, InventoryAtSelector{Profile: "A", AsOf: next.FinishedAt, At: partial.FinishedAt})
	if got.Inventory.Selected.Complete || len(got.Inventory.Dialogs) != 2 ||
		got.Inventory.LastAttempt.FinishedAt != next.FinishedAt || got.Inventory.LastComplete.FinishedAt != next.FinishedAt {
		t.Fatalf("exact intermediate attempt = %+v", got)
	}
	for _, row := range got.Inventory.Dialogs {
		if row.Kind != nil {
			t.Fatalf("partial attempt acquired published attributes: %+v", row)
		}
	}
	if !reflect.DeepEqual(ordinary, view(t, path, "A")) ||
		!reflect.DeepEqual(summaryBefore, summaryPair(t, path, SnapshotSelector{Profile: "A"}, SnapshotSelector{Profile: "B"})) {
		t.Fatal("slice changed show or summary comparison")
	}
	diffAfter, err := DiffSnapshots(t.Context(), path, "A", old.FinishedAt, next.FinishedAt)
	if err != nil || !reflect.DeepEqual(diffBefore, diffAfter) || !bytes.Equal(before, readBytes(t, path)) {
		t.Fatalf("slice changed diff or database: %v", err)
	}
}

func TestInventoryAtNoCompletePartialConflictAndEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	partial := snapshot(t, "a-partial")
	partial.Folders.Archive.Dialogs = []inventory.Dialog{partial.Folders.Main.Dialogs[0]}
	partial.Folders.Archive.Count = "1"
	importStatus(t, path, "A", "101", save(t, partial), "partial")
	got := inventoryAtTestRead(t, path, InventoryAtSelector{Profile: "A", AsOf: partial.FinishedAt})
	if got.Inventory.LastComplete != nil || got.Inventory.Selected.Complete || len(got.Inventory.Dialogs) != 2 ||
		!reflect.DeepEqual(got.Inventory.Selected, got.Inventory.LastAttempt) ||
		got.Inventory.Selected.Placement.Archive.Reason == nil || *got.Inventory.Selected.Placement.Archive.Reason != inventory.Inconsistent {
		t.Fatalf("partial fallback/conflict metadata = %+v", got)
	}
	entry := inventoryAtTestDialog(t, got, partial.Folders.Main.Dialogs[0].Key)
	if !reflect.DeepEqual(entry.Lists, []string{"main", "archive"}) || entry.Kind != nil {
		t.Fatalf("conflict flattened: %+v", entry)
	}
	// A completed empty list and an unstarted list do not prove an empty set.
	partial.FinishedAt = "2026-12-10T11:00:00Z"
	partial.Folders.Main.Count, partial.Folders.Main.Dialogs = "0", []inventory.Dialog{}
	partial.Folders.Archive.Count, partial.Folders.Archive.Dialogs = "0", []inventory.Dialog{}
	partial.Folders.Archive.Reason = inventory.NotStarted
	importStatus(t, path, "A", "", save(t, partial), "partial")
	got = inventoryAtTestRead(t, path, InventoryAtSelector{Profile: "A", AsOf: partial.FinishedAt})
	if got.Inventory.Dialogs == nil || len(got.Inventory.Dialogs) != 0 || got.Inventory.Selected.Complete ||
		*got.Inventory.Selected.Placement.Archive.Reason != inventory.NotStarted {
		t.Fatalf("empty partial slice = %+v", got)
	}
	partial.FinishedAt = "2026-12-10T12:00:00Z"
	partial.Folders.Archive.Status, partial.Folders.Archive.Reason = inventory.Complete, ""
	importStatus(t, path, "A", "", save(t, partial), "published")
	got = inventoryAtTestRead(t, path, InventoryAtSelector{Profile: "A", AsOf: partial.FinishedAt})
	if got.Inventory.Dialogs == nil || len(got.Inventory.Dialogs) != 0 || !got.Inventory.Selected.Complete ||
		got.Inventory.LastComplete == nil || got.Inventory.Selected.Placement.Main.Reason != nil {
		t.Fatalf("confirmed empty inventory = %+v", got)
	}
	if ordinary := view(t, path, "A"); ordinary.Dialogs == nil || len(ordinary.Dialogs) != 0 {
		t.Fatalf("default empty show changed: %+v", ordinary)
	}
	// The complete observation after the boundary must not suppress fallback.
	past := inventoryAtTestRead(t, path, InventoryAtSelector{Profile: "A", AsOf: "2026-12-10T11:00:00Z"})
	if past.Inventory.LastComplete != nil || past.Inventory.Selected.Complete || past.Inventory.LastAttempt.FinishedAt != "2026-12-10T11:00:00Z" {
		t.Fatalf("future complete observation leaked across cutoff: %+v", past)
	}
}

func TestInventoryAtTypedKeysAndExplicitUnknownKind(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	o := snapshot(t, "a-complete")
	o.Folders.Main.Dialogs[0].PeerID = "9007199254740993"
	o.Folders.Main.Dialogs[0].Kind = "unknown"
	o.Folders.Archive.Dialogs[0].PeerID = "733"
	importStatus(t, path, "A", "101", save(t, o), "published")
	got := inventoryAtTestRead(t, path, InventoryAtSelector{Profile: "A", AsOf: o.FinishedAt})
	if len(got.Inventory.Dialogs) != 3 {
		t.Fatalf("typed keys collapsed: %+v", got)
	}
	channel := inventoryAtTestDialog(t, got, o.Folders.Main.Dialogs[0].Key)
	chat := inventoryAtTestDialog(t, got, inventory.Key{PeerType: "chat", PeerID: "733"})
	user := inventoryAtTestDialog(t, got, inventory.Key{PeerType: "user", PeerID: "733"})
	if channel.Kind == nil || *channel.Kind != "unknown" || chat.Kind == nil || *chat.Kind != "group" || user.Kind == nil || *user.Kind != "dm" {
		t.Fatalf("explicit unknown or typed kinds lost: %+v, %+v, %+v", channel, chat, user)
	}
	data, _ := json.Marshal(got)
	if !bytes.Contains(data, []byte(`"peer_id":"9007199254740993"`)) {
		t.Fatal("large decimal ID was converted to a number")
	}
	// Ordering follows the shared typed/decimal key order and is deterministic.
	keys := make(map[inventory.Key]string)
	for _, entry := range got.Inventory.Dialogs {
		keys[entry.Key] = ""
	}
	_, ordered, _ := inventory.PartitionKeys(keys, map[inventory.Key]string{})
	for i, key := range ordered {
		if got.Inventory.Dialogs[i].Key != key {
			t.Fatal("slice ordering differs from inventory key order")
		}
	}
	if again := inventoryAtTestRead(t, path, InventoryAtSelector{Profile: "A", AsOf: o.FinishedAt}); !reflect.DeepEqual(got, again) {
		t.Fatal("unchanged source and generation time produced a different slice")
	}
}

func TestInventoryAtLegacyUnavailableKeys(t *testing.T) {
	for _, version := range []int32{dialogSchemaVersion, folderSchemaVersion} {
		path := filepath.Join(t.TempDir(), "legacy.sqlite")
		makeLegacySnapshotDB(t, path, version)
		before := readBytes(t, path)
		for _, spec := range []InventoryAtSelector{
			{Profile: "A", AsOf: "2026-12-10T09:00:10Z"},
			{Profile: "A", AsOf: "2026-12-10T11:00:00Z", At: "2026-12-10T09:00:10Z"},
			{Profile: "A", AsOf: "2026-12-10T11:00:00Z", At: "2026-12-10T10:00:10Z"},
		} {
			got := inventoryAtTestRead(t, path, spec)
			if got.Inventory.Dialogs != nil {
				t.Fatalf("schema %d borrowed historical keys from today: %+v", version, got)
			}
		}
		current := inventoryAtTestRead(t, path, InventoryAtSelector{Profile: "A", AsOf: "2026-12-10T11:00:00Z"})
		if len(current.Inventory.Dialogs) != 3 || current.Inventory.LastAttempt.Complete || !current.Inventory.Selected.Complete {
			t.Fatalf("legacy current complete and later failed attempt = %+v", current)
		}
		empty := inventoryAtTestRead(t, path, InventoryAtSelector{Profile: "B", AsOf: "2026-12-10T11:00:00Z"})
		if empty.Inventory.Dialogs == nil || len(empty.Inventory.Dialogs) != 0 || !empty.Inventory.Selected.Complete {
			t.Fatalf("legacy empty inventory = %+v", empty)
		}
		if !bytes.Equal(before, readBytes(t, path)) {
			t.Fatal("legacy slice migrated or modified the database")
		}
	}
}

func TestInventoryAtFullPrecisionAndExactSelection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	o := snapshot(t, "a-complete")
	o.FinishedAt = "2026-12-10T09:00:10.000000001Z"
	importStatus(t, path, "A", "101", save(t, o), "published")
	first := o.FinishedAt
	o.FinishedAt = "2026-12-10T09:00:10.000000002Z"
	o.Folders.Main.Dialogs[0].Kind = "supergroup"
	importStatus(t, path, "A", "", save(t, o), "published")
	// Imported observations use at most nine fractional digits; selectors can
	// express an equivalent instant or a cutoff between adjacent nanoseconds.
	got := inventoryAtTestRead(t, path, InventoryAtSelector{Profile: "A", AsOf: "2026-12-10T09:00:10.0000000015Z", At: "2026-12-10T09:00:10.00000000100Z"})
	if got.Inventory.Selected.FinishedAt != first || got.Inventory.LastAttempt.FinishedAt != first {
		t.Fatalf("fractional precision lost: %+v", got)
	}
	got = inventoryAtTestRead(t, path, InventoryAtSelector{Profile: "A", AsOf: o.FinishedAt})
	if got.Inventory.Selected.FinishedAt != o.FinishedAt || got.Inventory.LastAttempt.FinishedAt != o.FinishedAt {
		t.Fatalf("adjacent nanosecond boundary lost: %+v", got)
	}
	for _, spec := range []struct {
		selector InventoryAtSelector
		want     string
		noData   bool
	}{
		{InventoryAtSelector{Profile: "A", AsOf: "2026-12-10T09:00:10.0000000009Z"}, "no inventory data", true},
		{InventoryAtSelector{Profile: "A", At: "2026-12-10T09:00:10.000000003Z"}, "no snapshot at --at", false},
		{InventoryAtSelector{Profile: "A", At: "2026-12-10T09:00:10.0000000015Z"}, "no snapshot at --at", false},
		{InventoryAtSelector{Profile: "A", AsOf: first, At: o.FinishedAt}, "--at must not be later", false},
		{InventoryAtSelector{Profile: "B", AsOf: first}, "unknown inventory profile", false},
		{InventoryAtSelector{Profile: "A", AsOf: "2028-01-01T00:00:00Z"}, "--as-of must not be later", false},
	} {
		err := readSnapshots(t.Context(), path, func(tx *sql.Tx, _ int32) error {
			_, err := ReadInventoryAtTx(t.Context(), tx, spec.selector, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
			return err
		})
		if err == nil || !strings.Contains(err.Error(), spec.want) || (spec.noData && !errors.Is(err, ErrNoInventoryAt)) {
			t.Fatalf("selector %+v: %v", spec.selector, err)
		}
	}
	for _, value := range []string{"", "2026-12-10", "2026-12-10T09:00:10+00:00", "2026-12-10T09:00:10,1Z", "2026-12-10T9:00:10Z", "2026-12-10T09:00:10.Z"} {
		if _, err := inventoryAtTimeKey(value); err == nil {
			t.Errorf("invalid UTC timestamp accepted: %q", value)
		}
	}
}

func TestInventoryAtOwnerAndMembershipValidation(t *testing.T) {
	for _, mutation := range []string{
		"UPDATE profiles SET owner_user_id = '303' WHERE profile = 'A'",
		"UPDATE observation_dialogs SET peer_id = '0' WHERE profile = 'A' AND peer_type = 'channel'",
		"DELETE FROM observation_dialogs WHERE profile = 'A' AND peer_type = 'channel'",
	} {
		path := filepath.Join(t.TempDir(), "inventory.sqlite")
		importStatus(t, path, "A", "101", sample("a-complete"), "published")
		db, err := open(path, true)
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.ExecContext(t.Context(), mutation)
		db.Close()
		if err != nil {
			t.Fatal(err)
		}
		before := readBytes(t, path)
		if _, err := InventoryAt(t.Context(), path, InventoryAtSelector{Profile: "A"}); err == nil {
			t.Fatalf("damaged source accepted after %s", mutation)
		}
		if !bytes.Equal(before, readBytes(t, path)) {
			t.Fatal("rejected read changed source")
		}
	}
}
