package inventorydb

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/tgsh-app/tgsh-open"
)

func summaryPair(t *testing.T, path string, first, second SnapshotSelector) ComparisonSummary {
	t.Helper()
	got, err := CompareSummary(t.Context(), path, first, second)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func summaryPeer(t *testing.T, got ComparisonSummary, peerType, id string) SummaryPeer {
	t.Helper()
	for _, peer := range got.Peers {
		if peer.PeerType == peerType && peer.PeerID == id {
			return peer
		}
	}
	t.Fatalf("missing typed peer %s:%s", peerType, id)
	return SummaryPeer{}
}

func TestInventorySummaryCompleteAndLatestPartial(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	a, b := SnapshotSelector{Profile: "A"}, SnapshotSelector{Profile: "B"}
	importStatus(t, path, "A", "101", sample("a-complete"), "published")
	importStatus(t, path, "B", "202", sample("b-complete"), "published")
	got := summaryPair(t, path, a, b)
	shared := summaryPeer(t, got, "channel", "1000123456")
	if got.Format != "tgsh-open.inventory-summary" || got.Version != 1 || got.SameOwner || len(got.Peers) != 5 ||
		shared.First.Presence != "observed" || shared.Second.Presence != "observed" ||
		shared.First.Kind == nil || *shared.First.Kind != "broadcast" ||
		shared.Second.Kind == nil || *shared.Second.Kind != "broadcast" {
		t.Fatalf("complete summary = %+v, peer = %+v", got, shared)
	}
	// Identical numbers in different types must not form an intersection.
	chat, user := summaryPeer(t, got, "chat", "733"), summaryPeer(t, got, "user", "733")
	if chat.First.Presence != "observed" || chat.Second.Presence != "absent" ||
		user.First.Presence != "absent" || user.Second.Presence != "observed" ||
		chat.First.StoredForbidden == nil || *chat.First.StoredForbidden {
		t.Fatalf("typed IDs collapsed: %+v, %+v", chat, user)
	}
	partial := snapshot(t, "a-partial")
	importStatus(t, path, "A", "", sample("a-partial"), "partial")
	before := readBytes(t, path)
	got = summaryPair(t, path, a, b)
	if !got.First.Selected.Complete || got.First.LastAttempt.Complete ||
		got.First.LastAttempt.FinishedAt != partial.FinishedAt || got.First.LastAttempt.Archive.Reason != inventory.ReadError ||
		got.First.LastComplete == nil || got.First.LastComplete.FinishedAt != got.First.Selected.FinishedAt ||
		got.First.LastSuccessfulRead.Main == nil || *got.First.LastSuccessfulRead.Main != partial.FinishedAt ||
		got.First.LastSuccessfulRead.Archive == nil || *got.First.LastSuccessfulRead.Archive != got.First.Selected.FinishedAt ||
		got.Second.LastSuccessfulRead.Main == nil || *got.Second.LastSuccessfulRead.Main != got.Second.Selected.FinishedAt ||
		got.Second.LastSuccessfulRead.Archive == nil || *got.Second.LastSuccessfulRead.Archive != got.Second.Selected.FinishedAt {
		t.Fatalf("latest failure or folder times hidden: %+v", got)
	}
	a.FinishedAt = partial.FinishedAt
	got = summaryPair(t, path, a, b)
	user = summaryPeer(t, got, "user", "733")
	shared = summaryPeer(t, got, "channel", "1000123456")
	if got.First.Selected.Complete || user.First.Presence != "unknown" ||
		shared.First.Presence != "observed" || shared.First.Kind != nil || shared.First.StoredForbidden != nil {
		t.Fatalf("partial summary inferred missing details: %+v, %+v", user, shared)
	}
	// No wall clock or network is consulted; repeated reads return identical data.
	if again := summaryPair(t, path, a, b); !reflect.DeepEqual(got, again) {
		t.Fatal("summary changed without a database change")
	}
	if !bytes.Equal(before, readBytes(t, path)) {
		t.Fatal("summary modified the database")
	}
	// Retained v4 historical rows keep identity but not the historical kind.
	importStatus(t, path, "A", "", sample("a-next"), "published")
	a.FinishedAt = "2026-12-10T09:00:10Z"
	got = summaryPair(t, path, a, b)
	shared = summaryPeer(t, got, "channel", "1000123456")
	if !got.First.Selected.MembershipAvailable || shared.First.Presence != "observed" || shared.First.Kind != nil {
		t.Fatalf("historical kind borrowed from published view: %+v", shared)
	}
}

func TestInventorySummaryPartialOnlyAndEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "partial.sqlite")
	partial := snapshot(t, "a-partial")
	partial.Folders.Archive.Count = "1"
	partial.Folders.Archive.Dialogs = []inventory.Dialog{partial.Folders.Main.Dialogs[0]}
	importStatus(t, path, "A", "101", save(t, partial), "partial")
	importStatus(t, path, "B", "202", sample("b-complete"), "published")
	a, b := SnapshotSelector{Profile: "A"}, SnapshotSelector{Profile: "B"}
	got := summaryPair(t, path, a, b)
	if got.First.LastComplete != nil || got.First.Selected.Complete || got.First.LastSuccessfulRead.Archive != nil || len(got.Peers) != 4 ||
		summaryPeer(t, got, "user", "733").First.Presence != "unknown" {
		t.Fatalf("partial-only summary = %+v", got)
	}
	if _, err := CompareProfiles(t.Context(), path, a, b); err == nil {
		t.Fatal("default comparison behavior changed for partial-only profile")
	}
	// Even an observed forbidden row is present; a false flag is also distinct
	// from no stored information. Neither flag is current permission evidence.
	complete := snapshot(t, "a-next")
	complete.Folders.Archive.Dialogs[0].Forbidden = new(true)
	importStatus(t, path, "A", "", save(t, complete), "published")
	got = summaryPair(t, path, a, b)
	peer := summaryPeer(t, got, "channel", "1000123456")
	if peer.First.Presence != "observed" || peer.First.StoredForbidden == nil || !*peer.First.StoredForbidden ||
		peer.Second.StoredForbidden != nil {
		t.Fatalf("forbidden confused with presence: %+v", peer)
	}
	// Publishing a later snapshot without that optional flag carries it forward.
	complete.FinishedAt = "2026-12-10T11:00:10Z"
	complete.Folders.Archive.Dialogs[0].Forbidden = nil
	importStatus(t, path, "A", "", save(t, complete), "published")
	got = summaryPair(t, path, a, b)
	if flag := summaryPeer(t, got, "channel", "1000123456").First.StoredForbidden; flag == nil || !*flag {
		t.Fatal("stored flag provenance changed")
	}
	empty := snapshot(t, "b-complete")
	empty.FinishedAt = "2026-12-10T12:00:00Z"
	empty.Folders.Main.Count, empty.Folders.Main.Dialogs = "0", []inventory.Dialog{}
	empty.Folders.Archive.Count, empty.Folders.Archive.Dialogs = "0", []inventory.Dialog{}
	importStatus(t, path, "B", "", save(t, empty), "published")
	got = summaryPair(t, path, a, b)
	if len(got.Peers) == 0 || got.Second.LastComplete == nil {
		t.Fatal("complete empty side not retained")
	}
	for _, peer := range got.Peers {
		if peer.Second.Presence != "absent" {
			t.Fatalf("complete empty side = %+v", peer)
		}
	}
	got = summaryPair(t, path, b, b)
	if !got.SameOwner || got.Peers == nil || len(got.Peers) != 0 {
		t.Fatalf("empty self comparison = %+v", got)
	}
}

func TestInventorySummaryStaleAliasAndExactIDs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	large := "9007199254740993"
	for _, spec := range []struct{ profile, owner, fixture, title string }{
		{"A", "101", "a-next", "synthetic private A"}, {"B", "202", "b-complete", "synthetic private B"},
	} {
		o := snapshot(t, spec.fixture)
		for i := range o.Folders.Archive.Dialogs {
			row := &o.Folders.Archive.Dialogs[i]
			if row.PeerType == "channel" {
				row.PeerID, row.Title, row.Username = large, &spec.title, new("synthetic_name")
			}
		}
		importStatus(t, path, spec.profile, spec.owner, save(t, o), "published")
	}
	// An older import cannot replace the later selected observation or details.
	importStatus(t, path, "A", "", sample("a-complete"), "stale")
	a, b := SnapshotSelector{Profile: "A"}, SnapshotSelector{Profile: "B"}
	got := summaryPair(t, path, a, b)
	peer := summaryPeer(t, got, "channel", large)
	if peer.First.Kind == nil || peer.Second.Kind == nil || peer.PeerID != large ||
		got.First.LastAttempt.FinishedAt != "2026-12-10T09:30:10Z" {
		t.Fatalf("stale import or large ID: %+v, %+v", got, peer)
	}
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"synthetic", "profile", "title", "username", "path", "text"} {
		if bytes.Contains(data, []byte(forbidden)) {
			t.Fatalf("summary disclosed %q", forbidden)
		}
	}
	if !bytes.Contains(data, []byte(`"peer_id":"9007199254740993"`)) {
		t.Fatal("ID was converted to a number")
	}
	// An alias cannot manufacture a second account: existing imports reject it.
	if _, err := Import(t.Context(), path, "alias", "101", sample("a-complete")); err == nil {
		t.Fatal("duplicate owner accepted")
	}
	if !summaryPair(t, path, a, a).SameOwner {
		t.Fatal("same owner presented as two accounts")
	}
	// Validate deterministic type/decimal ordering, using the existing partitioner.
	keys := map[inventory.Key]string{}
	for _, peer := range got.Peers {
		keys[peer.Key] = ""
	}
	_, ordered, _ := inventory.PartitionKeys(keys, map[inventory.Key]string{})
	for i, key := range ordered {
		if got.Peers[i].Key != key {
			t.Fatal("summary order differs from inventory key order")
		}
	}
}

func TestInventorySummaryBothPartialAndOwnerMismatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "partial.sqlite")
	importStatus(t, path, "A", "101", sample("a-partial"), "partial")
	b := snapshot(t, "b-complete")
	b.Folders.Main.Status, b.Folders.Main.Reason = inventory.Partial, inventory.Limit
	b.Folders.Main.Count, b.Folders.Main.Dialogs = "0", []inventory.Dialog{}
	importStatus(t, path, "B", "202", save(t, b), "partial")
	got := summaryPair(t, path, SnapshotSelector{Profile: "A"}, SnapshotSelector{Profile: "B"})
	if summaryPeer(t, got, "chat", "733").Second.Presence != "unknown" ||
		got.First.LastComplete != nil || got.Second.LastComplete != nil {
		t.Fatalf("two partial observations = %+v", got)
	}
	// A damaged binding must fail instead of attributing rows to another owner.
	db, err := open(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "UPDATE profiles SET owner_user_id = '303' WHERE profile = 'A'"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := CompareSummary(t.Context(), path, SnapshotSelector{Profile: "A"}, SnapshotSelector{Profile: "B"}); err == nil {
		t.Fatal("owner mismatch accepted")
	}
}

func TestInventorySummaryLegacyUnavailableAndHistoricalKind(t *testing.T) {
	for _, version := range []int32{dialogSchemaVersion, folderSchemaVersion} {
		path := filepath.Join(t.TempDir(), "legacy.sqlite")
		makeLegacySnapshotDB(t, path, version)
		before := readBytes(t, path)
		a := SnapshotSelector{Profile: "A", FinishedAt: "2026-12-10T09:00:10Z"}
		b := SnapshotSelector{Profile: "A"}
		got := summaryPair(t, path, a, b)
		if !got.SameOwner || got.First.Selected.MembershipAvailable || !got.Second.Selected.MembershipAvailable {
			t.Fatalf("legacy availability = %+v", got)
		}
		for _, peer := range got.Peers {
			if peer.First.Presence != "unknown" || peer.First.Kind != nil {
				t.Fatalf("summary-only treated as empty or given a newer kind: %+v", peer)
			}
		}
		if !bytes.Equal(before, readBytes(t, path)) {
			t.Fatal("legacy summary changed schema or data")
		}
	}
}
