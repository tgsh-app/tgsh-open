package folderinventory

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open"
)

func explainKey(kind, id string) inventory.Key {
	return inventory.Key{PeerType: kind, PeerID: id}
}

func TestExplainExplicitSubset(t *testing.T) {
	keys := []inventory.Key{explainKey("user", "7"), explainKey("chat", "7"), explainKey("channel", "42"), explainKey("channel", "43"), explainKey("user", "8")}
	f := Folder{ID: 2, Kind: "ordinary", Status: inventory.Partial, Reasons: []string{"unobserved_explicit_peer"}}
	for i, key := range keys {
		f.Rules.Include = append(f.Rules.Include, RulePeer{Key: key})
		if i < 4 {
			evidence := "include"
			if i == 0 {
				evidence = "pinned"
			}
			f.Members = append(f.Members, Member{Key: key, Evidence: evidence})
		}
	}
	f.Rules.Pinned = []RulePeer{{Key: keys[0]}}
	snapshot := Snapshot{ObservedAt: time.Date(2026, 12, 1, 10, 0, 0, 123, time.UTC), Folders: []Folder{f},
		DialogScan: &DialogScan{Main: ScanStatus{Status: inventory.Complete}, Archive: ScanStatus{Status: inventory.Partial, Reason: "read_error"}}}
	before, _ := json.Marshal(snapshot)
	got, err := Explain(snapshot, 2, &keys[4])
	if err != nil || got.MemberCount != 4 || len(got.Folder.Members) != 4 || got.SnapshotComplete || got.Folder.Status != inventory.Partial {
		t.Fatalf("proven subset = %+v, %v", got, err)
	}
	if !reflect.DeepEqual(got.Unresolved, keys[4:]) || len(got.References) != 6 || got.References[0].Outcome != "member" || got.References[1].Outcome != "member" || got.References[5].Outcome != "unresolved" {
		t.Fatalf("reference outcomes = %+v", got)
	}
	if got.Peer.Outcome != "unknown" || !slices.Contains(got.Peer.Reasons, "dialog_observation_not_retained") || !slices.Contains(got.Peer.Reasons, "incomplete_dialog_scan") {
		t.Fatalf("missing explicit peer = %+v", got.Peer)
	}
	for i, key := range keys[:4] {
		explanation, err := Explain(snapshot, 2, &key)
		if err != nil || explanation.Peer.Outcome != "member" || explanation.Peer.Evidence != f.Members[i].Evidence {
			t.Fatalf("known peer %d = %+v, %v", i, explanation, err)
		}
	}
	after, _ := json.Marshal(snapshot)
	if string(before) != string(after) {
		t.Fatal("explanation mutated the snapshot")
	}
}

func TestExplainProofAndMissingFacts(t *testing.T) {
	user, group, channel := explainKey("user", "7"), explainKey("chat", "7"), explainKey("channel", "42")
	unknown := RulePeer{Key: explainKey("unknown", ""), Constructor: "unsupported"}
	for _, tc := range []struct {
		name, kind, outcome, reason string
		rules                       Rules
		key                         inventory.Key
		facts                       []Member
	}{
		{"explicit exclusion", "ordinary", "excluded", "explicit_exclude", Rules{Pinned: []RulePeer{{Key: user}}, Include: []RulePeer{{Key: user}}, Exclude: []RulePeer{{Key: user}}}, user, nil},
		{"known exclusion beats unknown", "ordinary", "excluded", "explicit_exclude", Rules{Exclude: []RulePeer{{Key: user}, unknown}}, user, nil},
		{"unknown filter", "unknown", "unknown", "unsupported_filter", Rules{Include: []RulePeer{{Key: user}}}, user, nil},
		{"shared inclusion", "shared", "member", "", Rules{Include: []RulePeer{{Key: user}}}, user, []Member{{Key: user, Kind: "dm", Evidence: "include"}}},
		{"dynamic retained category", "ordinary", "member", "", Rules{Groups: true}, group, []Member{{Key: group, Kind: "group", Evidence: "category"}}},
		{"shared mismatch", "shared", "not_matched", "no_inclusion_rule", Rules{}, user, nil},
		{"unknown exclusion", "ordinary", "unknown", "unsupported_exclusion_peer", Rules{Include: []RulePeer{{Key: user}}, Exclude: []RulePeer{unknown}}, user, nil},
		{"unknown inclusion", "ordinary", "unknown", "unsupported_inclusion_peer", Rules{Include: []RulePeer{unknown}}, user, nil},
		{"known category mismatch", "ordinary", "not_matched", "category_not_enabled", Rules{Broadcasts: true}, group, nil},
		{"unknown contact", "ordinary", "unknown", "contact_status_not_retained", Rules{Contacts: true}, user, nil},
		{"unknown channel kind", "ordinary", "unknown", "channel_kind_not_retained", Rules{Groups: true}, channel, nil},
		{"archive exclusion", "ordinary", "excluded", "exclude_archived", Rules{Groups: true, ExcludeArchived: true}, group, nil},
		{"archive placement missing", "ordinary", "unknown", "archive_placement_not_retained", Rules{Broadcasts: true, ExcludeArchived: true}, channel, nil},
		{"read not retained", "ordinary", "unknown", "read_state_not_retained", Rules{Groups: true, ExcludeRead: true}, group, nil},
		{"mute not retained", "ordinary", "unknown", "mute_state_not_retained", Rules{Groups: true, ExcludeMuted: true}, group, nil},
		{"dynamic unknown observation", "ordinary", "unknown", "dialog_observation_not_retained", Rules{Groups: true}, group, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := Snapshot{Folders: []Folder{
				{ID: 2, Kind: tc.kind, Rules: tc.rules, Members: tc.facts},
				{ID: 3, Kind: "ordinary", Members: []Member{
					{Key: user, Kind: "dm"}, {Key: group, Kind: "group", Archived: new(true)},
				}},
			}, DialogScan: &DialogScan{Main: ScanStatus{Status: inventory.Complete}, Archive: ScanStatus{Status: inventory.Partial}}}
			got, err := Explain(snapshot, 2, &tc.key)
			if err != nil || got.Peer.Outcome != tc.outcome || tc.reason != "" && !slices.Contains(got.Peer.Reasons, tc.reason) {
				t.Fatalf("peer = %+v, %v", got.Peer, err)
			}
			if len(got.Unresolved) != 0 {
				t.Fatalf("invented missing reference = %+v", got.Unresolved)
			}
			if tc.name == "explicit exclusion" {
				for _, ref := range got.References {
					if ref.Outcome != "excluded" {
						t.Fatalf("exclusion reported as missing: %+v", ref)
					}
				}
			}
		})
	}
}

func TestExplainFolderReasonIsNotPeerEvidence(t *testing.T) {
	key := explainKey("user", "7")
	snapshot := Snapshot{Folders: []Folder{
		{ID: 2, Kind: "ordinary", Status: inventory.Partial, Reasons: []string{"unknown_read_state"}, Rules: Rules{Contacts: true}},
		{ID: 3, Members: []Member{{Key: key, Kind: "dm"}}},
	}}
	got, err := Explain(snapshot, 2, &key)
	if err != nil || got.Peer.Outcome != "unknown" || !slices.Contains(got.Peer.Reasons, "contact_status_not_retained") || slices.Contains(got.Peer.Reasons, "unknown_read_state") || !slices.Contains(got.UnknownConditions, "unknown_read_state") {
		t.Fatalf("folder-wide reason was assigned to a chat: %+v, %v", got, err)
	}
}

func TestExplainUnknownExclusionRetainsKnownMembers(t *testing.T) {
	key := explainKey("chat", "7")
	snapshot := Snapshot{Folders: []Folder{{ID: 2, Kind: "ordinary", Status: inventory.Partial,
		Rules:   Rules{Include: []RulePeer{{Key: key}}, Exclude: []RulePeer{{Key: explainKey("unknown", "")}}},
		Members: []Member{{Key: key, Evidence: "include"}, {Key: key, Evidence: "include"}}}}}
	got, err := Explain(snapshot, 2, &key)
	if err != nil || got.MemberCount != 1 || got.Peer.Outcome != "member" || got.References[1].Outcome != "unknown" || len(got.Unresolved) != 0 {
		t.Fatalf("known subset = %+v, %v", got, err)
	}
}

func TestExplainConflictingFactsAndSelectors(t *testing.T) {
	key := explainKey("channel", "42")
	snapshot := Snapshot{Folders: []Folder{
		{ID: 2, Kind: "ordinary", Rules: Rules{Groups: true, ExcludeArchived: true}},
		{ID: 3, Members: []Member{{Key: key, Kind: "supergroup", Archived: new(true)}}},
		{ID: 4, Members: []Member{{Key: key, Kind: "broadcast", Archived: new(false)}}},
	}}
	got, err := Explain(snapshot, 2, &key)
	if err != nil || got.Peer.Outcome != "unknown" || !slices.Contains(got.Peer.Reasons, "channel_kind_not_retained") || !slices.Contains(got.Peer.Reasons, "archive_placement_not_retained") {
		t.Fatalf("conflicting retained facts = %+v, %v", got, err)
	}
	for _, id := range []int{0, -1, 9} {
		if _, err := Explain(snapshot, id, nil); err == nil {
			t.Fatalf("accepted folder %d", id)
		}
	}
	snapshot.Folders = append(snapshot.Folders, snapshot.Folders[0])
	if _, err := Explain(snapshot, 2, nil); err == nil {
		t.Fatal("accepted ambiguous folder")
	}
	for _, key := range []inventory.Key{explainKey("unknown", "7"), explainKey("user", "07"), explainKey("chat", "-7"), explainKey("channel", "9223372036854775808")} {
		if _, err := Explain(snapshot, 3, &key); err == nil {
			t.Fatalf("accepted key %+v", key)
		}
	}
}
