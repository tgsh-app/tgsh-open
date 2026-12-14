package folderinventory

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open"
)

func diffFixture() Snapshot {
	a := inventory.Key{PeerType: "chat", PeerID: "7"}
	b := inventory.Key{PeerType: "user", PeerID: "7"}
	return Snapshot{ObservedAt: time.Date(2026, 12, 1, 10, 0, 0, 123, time.UTC), Complete: true,
		Folders: []Folder{
			{ID: 2, Title: "Example", Kind: "ordinary", Status: inventory.Complete,
				Rules:   Rules{Pinned: []RulePeer{{Key: a}, {Key: b}}, Include: []RulePeer{{Key: a}, {Key: b}}},
				Members: []Member{{Key: a, Evidence: "pinned"}, {Key: b, Evidence: "pinned"}}},
			{ID: 3, Title: "Example shared", Kind: "shared", Status: inventory.Complete, Members: []Member{}},
		}}
}

func cloneDiffSnapshot(t *testing.T, s Snapshot) Snapshot {
	t.Helper()
	payload, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var result Snapshot
	if err := json.Unmarshal(payload, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func mustFolderDiff(t *testing.T, a, b Snapshot) Difference {
	t.Helper()
	d, err := Diff("101", a, "101", b)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func diffFields(d DefinitionComparison) []string {
	fields := []string{}
	for _, change := range d.Changes {
		fields = append(fields, change.Field)
	}
	return fields
}

func assertNoFolderChanges(t *testing.T, d Difference) {
	t.Helper()
	for _, f := range d.Definitions {
		if len(f.Changes) != 0 {
			t.Fatalf("unexpected definition changes: %+v", f)
		}
	}
	for _, f := range d.Membership {
		if len(f.Added)+len(f.Removed)+len(f.UnknownInFrom)+len(f.UnknownInTo)+len(f.RuleLinks) != 0 {
			t.Fatalf("unexpected membership changes: %+v", f)
		}
	}
}

func TestFolderDiffIdentityOrderAndSetSemantics(t *testing.T) {
	a := diffFixture()
	before := cloneDiffSnapshot(t, a)
	b := cloneDiffSnapshot(t, a)
	b.ObservedAt = a.ObservedAt.Add(time.Nanosecond)
	b.Folders[0].Title = "Example renamed"
	slices.Reverse(b.Folders[0].Rules.Pinned)
	slices.Reverse(b.Folders[0].Rules.Include)
	b.Folders[0].Rules.Include = append(b.Folders[0].Rules.Include, b.Folders[0].Rules.Include[0])
	slices.Reverse(b.Folders)
	d := mustFolderDiff(t, a, b)
	if d.Definitions[0].FolderID != 2 || !reflect.DeepEqual(diffFields(d.Definitions[0]), []string{"position", "title", "pinned"}) ||
		!reflect.DeepEqual(diffFields(d.Definitions[1]), []string{"position"}) {
		t.Fatalf("identity/order/set diff: %+v", d.Definitions)
	}
	for _, m := range d.Membership {
		if len(m.Added)+len(m.Removed)+len(m.RuleLinks) != 0 {
			t.Fatalf("pin reordering changed membership: %+v", m)
		}
	}
	if !reflect.DeepEqual(a, before) {
		t.Fatal("diff mutated input")
	}
	assertNoFolderChanges(t, mustFolderDiff(t, a, a))
	// An explicitly empty shared folder is comparable, even without a dialog scan.
	if d.Membership[1].From.State != inventory.Complete || *d.Membership[1].From.Count != 0 {
		t.Fatalf("shared folder lost empty evidence: %+v", d.Membership[1])
	}
}

func TestFolderDiffDynamicObservationIsNotRuleEdit(t *testing.T) {
	key := inventory.Key{PeerType: "chat", PeerID: "7"}
	folders := []Folder{{ID: 2, Title: "Example unread", Kind: "ordinary", Rules: Rules{Groups: true, ExcludeRead: true}}}
	scan := &DialogScan{Main: ScanStatus{Status: inventory.Complete}, Archive: ScanStatus{Status: inventory.Complete}}
	at := diffFixture().ObservedAt
	observe := func(unread bool) Snapshot {
		return Evaluate(slices.Clone(folders), scan, map[inventory.Key]Dialog{key: {
			Member: Member{Key: key, Kind: "group"}, Category: Group, Unread: new(unread), Mention: new(false),
		}}, at)
	}
	a, b := observe(false), observe(true)
	b.ObservedAt = at.Add(time.Nanosecond)
	d := mustFolderDiff(t, a, b)
	if len(d.Definitions[0].Changes) != 0 || !reflect.DeepEqual(d.Membership[0].Added, []inventory.Key{key}) || len(d.Membership[0].RuleLinks) != 0 {
		t.Fatalf("read-state change reported as rule edit: %+v", d)
	}
	assertNoFolderChanges(t, mustFolderDiff(t, b, b))
	a.Complete, a.Folders[0].Status = false, inventory.Partial
	a.Folders[0].Reasons = []string{"unknown_read_state"}
	d = mustFolderDiff(t, a, b)
	if len(d.Membership[0].Added) != 0 || !reflect.DeepEqual(d.Membership[0].UnknownInFrom, []inventory.Key{key}) {
		t.Fatalf("old chat called new after partial first observation: %+v", d.Membership[0])
	}
	assertNoFolderChanges(t, mustFolderDiff(t, a, a))
}

func TestFolderDiffPartialUnavailableAndAbsent(t *testing.T) {
	a := diffFixture()
	for _, tc := range []struct {
		name          string
		edit          func(*Snapshot)
		state, reason string
	}{
		{"partial", func(s *Snapshot) {
			s.Complete = false
			s.Folders[0].Status = inventory.Partial
			s.Folders[0].Members = []Member{}
		}, inventory.Partial, "membership_not_complete"},
		{"legacy rows", func(s *Snapshot) { s.Folders[0].Members = nil }, "unavailable", "member_rows_unavailable"},
		{"partial list", func(s *Snapshot) { s.Complete = false; s.Folders = []Folder{} }, "unknown", "folder_unknown"},
		{"unavailable list", func(s *Snapshot) { s.Folders = nil }, "list_unavailable", "folder_list_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := cloneDiffSnapshot(t, a)
			tc.edit(&b)
			d := mustFolderDiff(t, a, b)
			m := d.Membership[0]
			if m.To.State != tc.state || !slices.Contains(m.To.Reasons, tc.reason) || len(m.Removed) != 0 || len(m.UnknownInTo) != 2 {
				t.Fatalf("unsafe absence inference: %+v", m)
			}
			if slices.Contains(diffFields(d.Definitions[0]), "observation") {
				t.Fatal("incomplete observation called folder disappearance")
			}
			reverse := mustFolderDiff(t, b, a).Membership[0]
			if len(reverse.Added) != 0 || len(reverse.UnknownInFrom) != 2 {
				t.Fatalf("incomplete first observation called arrival: %+v", reverse)
			}
		})
	}
	empty := a
	empty.Folders = []Folder{}
	for _, pair := range [][2]Snapshot{{a, empty}, {empty, a}} {
		d := mustFolderDiff(t, pair[0], pair[1])
		if !reflect.DeepEqual(diffFields(d.Definitions[0]), []string{"observation"}) {
			t.Fatalf("complete folder appearance/disappearance lost: %+v", d.Definitions[0])
		}
	}
	b := cloneDiffSnapshot(t, a)
	b.Folders[0].Members = []Member{}
	d := mustFolderDiff(t, a, b)
	if d.Membership[0].To.Count == nil || *d.Membership[0].To.Count != 0 || len(d.Membership[0].Removed) != 2 {
		t.Fatalf("confirmed empty composition lost: %+v", d.Membership[0])
	}
}

func TestFolderDiffRuleFieldsAndProvenLinks(t *testing.T) {
	a := diffFixture()
	b := cloneDiffSnapshot(t, a)
	key := inventory.Key{PeerType: "channel", PeerID: "42"}
	b.Folders[0].Rules.Include = append(b.Folders[0].Rules.Include, RulePeer{Key: key})
	b.Folders[0].Rules.Exclude = []RulePeer{{Key: a.Folders[0].Members[0].Key}}
	b.Folders[0].Members = append(b.Folders[0].Members[1:], Member{Key: key, Evidence: "include"})
	b.Folders[0].Rules.Contacts, b.Folders[0].Rules.NonContacts = true, true
	b.Folders[0].Rules.Groups, b.Folders[0].Rules.Broadcasts, b.Folders[0].Rules.Bots = true, true, true
	b.Folders[0].Rules.ExcludeMuted, b.Folders[0].Rules.ExcludeRead, b.Folders[0].Rules.ExcludeArchived = true, true, true
	b.DialogScan = &DialogScan{Main: ScanStatus{Status: inventory.Complete}, Archive: ScanStatus{Status: inventory.Complete}}
	d := mustFolderDiff(t, a, b)
	want := []string{"include", "exclude", "contacts", "non_contacts", "groups", "broadcasts", "bots", "exclude_muted", "exclude_read", "exclude_archived"}
	if !reflect.DeepEqual(diffFields(d.Definitions[0]), want) || len(d.Membership[0].Added) != 1 || len(d.Membership[0].Removed) != 1 || len(d.Membership[0].RuleLinks) != 2 {
		t.Fatalf("rules and direct links: %+v", d)
	}
	// Set ordering and duplicates are irrelevant for both includes and exclusions.
	c := cloneDiffSnapshot(t, b)
	c.Folders[0].Rules.Exclude = append(c.Folders[0].Rules.Exclude, c.Folders[0].Rules.Exclude[0])
	slices.Reverse(c.Folders[0].Rules.Include)
	assertNoFolderChanges(t, mustFolderDiff(t, b, c))
}

func TestFolderDiffOwnersAmbiguityAndUnknown(t *testing.T) {
	a := diffFixture()
	for _, owner := range []string{"", "202", "01"} {
		if _, err := Diff("101", a, owner, a); err == nil || !strings.Contains(err.Error(), "owner") {
			t.Fatalf("owner %q accepted: %v", owner, err)
		}
	}
	b := cloneDiffSnapshot(t, a)
	b.Folders = append(b.Folders, b.Folders[0])
	for _, pair := range [][2]Snapshot{{a, b}, {b, a}} {
		if _, err := Diff("101", pair[0], "101", pair[1]); err == nil || !strings.Contains(err.Error(), "ambiguous folder ID 2") {
			t.Fatalf("ambiguous identity accepted: %v", err)
		}
	}
	b = cloneDiffSnapshot(t, a)
	b.Folders[0].Kind = "unknown"
	b.Folders[0].Rules = Rules{}
	b.Folders[0].Title = ""
	b.Folders = append(b.Folders, Folder{Kind: "unknown"})
	d := mustFolderDiff(t, a, b)
	if d.To.UnmappedCount != 2 || d.To.FoldersState != inventory.Partial || d.Definitions[0].To.Title != nil || d.Definitions[0].To.Rules != nil ||
		!reflect.DeepEqual(diffFields(d.Definitions[0]), []string{"kind"}) || d.Membership[0].To.State != "unavailable" || len(d.Membership[0].Removed) != 0 {
		t.Fatalf("unknown filter manufactured empty rules or members: %+v", d)
	}
	b = cloneDiffSnapshot(t, a)
	b.Folders[0].Rules.Exclude = []RulePeer{{Key: inventory.Key{PeerType: "unknown"}, Constructor: "ExampleUnknownPeer"}}
	b.Folders[0].Members = []Member{}
	d = mustFolderDiff(t, a, b)
	if !slices.Contains(d.Definitions[0].UnavailableFields, "exclude") || len(d.Membership[0].Removed) != 0 || !slices.Contains(d.Membership[0].To.Reasons, "unsupported_rule_peer") {
		t.Fatalf("unknown exclusion treated as no exclusion: %+v", d)
	}
}

func TestFolderDiffSharedPinsAndConflictingEvidence(t *testing.T) {
	a := diffFixture()
	a.Folders[0].Kind = "shared"
	b := cloneDiffSnapshot(t, a)
	key := inventory.Key{PeerType: "channel", PeerID: "42"}
	b.Folders[0].Rules.Pinned = append(b.Folders[0].Rules.Pinned, RulePeer{Key: key})
	b.Folders[0].Members = append(b.Folders[0].Members, Member{Key: key, Evidence: "pinned"})
	d := mustFolderDiff(t, a, b)
	if !reflect.DeepEqual(diffFields(d.Definitions[0]), []string{"pinned"}) || len(d.Membership[0].RuleLinks) != 1 || d.Membership[0].RuleLinks[0].Evidence != "new_pinned_reference" {
		t.Fatalf("shared pin addition not linked to saved evidence: %+v", d)
	}
	b.Folders[0].Members = append(b.Folders[0].Members, Member{Key: key, Evidence: "category"})
	d = mustFolderDiff(t, a, b)
	if len(d.Membership[0].Added) != 1 || len(d.Membership[0].RuleLinks) != 0 || *d.Membership[0].To.Count != 3 {
		t.Fatalf("conflicting evidence manufactured a rule link or duplicate member: %+v", d.Membership[0])
	}
	b.Folders[0].Members = append(b.Folders[0].Members, Member{Key: inventory.Key{PeerType: "channel", PeerID: "01"}})
	d = mustFolderDiff(t, b, a)
	if d.Membership[0].From.State != inventory.Partial || !slices.Contains(d.Membership[0].From.Reasons, "invalid_member_key") || len(d.Membership[0].Removed) != 1 {
		t.Fatalf("invalid member key treated as comparable: %+v", d.Membership[0])
	}
}
