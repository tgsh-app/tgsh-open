package folderinventory

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/tgsh-app/tgsh-open"
)

// Difference compares saved evidence only. It never reevaluates dynamic rules.
type Difference struct {
	OwnerUserID string                 `json:"owner_user_id"`
	From        DiffObservation        `json:"from"`
	To          DiffObservation        `json:"to"`
	Definitions []DefinitionComparison `json:"definitions"`
	Membership  []MembershipComparison `json:"membership"`
}

type DiffObservation struct {
	ObservedAt    time.Time   `json:"observed_at"`
	Complete      bool        `json:"complete"`
	DialogScan    *DialogScan `json:"dialog_scan"`
	FoldersState  string      `json:"folders_state"`
	UnmappedCount int         `json:"unmapped_count"`
	RulesVersion  *string     `json:"rules_version"`
}

type DefinitionObservation struct {
	State    string  `json:"state"`
	Position *int    `json:"position"`
	Kind     *string `json:"kind"`
	Title    *string `json:"title"`
	Rules    *Rules  `json:"rules"`
}

type FieldChange struct {
	Field  string `json:"field"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}

type DefinitionComparison struct {
	FolderID          int                   `json:"folder_id"`
	From              DefinitionObservation `json:"from"`
	To                DefinitionObservation `json:"to"`
	Changes           []FieldChange         `json:"changes"`
	UnavailableFields []string              `json:"unavailable_fields"`
}

type MembershipObservation struct {
	State   string   `json:"state"`
	Count   *int     `json:"count"`
	Reasons []string `json:"reasons"`
}

type RuleLink struct {
	inventory.Key
	Evidence string `json:"evidence"`
}

type MembershipComparison struct {
	FolderID      int                   `json:"folder_id"`
	From          MembershipObservation `json:"from"`
	To            MembershipObservation `json:"to"`
	Added         []inventory.Key       `json:"added"`
	Removed       []inventory.Key       `json:"removed"`
	UnknownInFrom []inventory.Key       `json:"unknown_in_from"`
	UnknownInTo   []inventory.Key       `json:"unknown_in_to"`
	RuleLinks     []RuleLink            `json:"rule_links"`
}

type diffFolder struct {
	folder   Folder
	position int
}

// Diff requires one verified owner on both sides. Folder IDs are scoped to that
// owner; a title change never changes identity. Unsupported ID-less records are
// counted, while duplicate positive IDs cannot be mapped safely.
func Diff(fromOwner string, from Snapshot, toOwner string, to Snapshot) (Difference, error) {
	if !inventory.ValidID(fromOwner) || !inventory.ValidID(toOwner) {
		return Difference{}, errors.New("folder diff requires a known verified owner on both sides")
	}
	if fromOwner != toOwner {
		return Difference{}, errors.New("folder diff requires the same owner; different owners' folder IDs cannot be compared")
	}
	if from.ObservedAt.IsZero() || to.ObservedAt.IsZero() {
		return Difference{}, errors.New("folder diff requires two observation times")
	}
	a, am, err := indexDiffFolders(from)
	if err != nil {
		return Difference{}, fmt.Errorf("from: %w", err)
	}
	b, bm, err := indexDiffFolders(to)
	if err != nil {
		return Difference{}, fmt.Errorf("to: %w", err)
	}
	result := Difference{OwnerUserID: fromOwner, From: am, To: bm,
		Definitions: []DefinitionComparison{}, Membership: []MembershipComparison{}}
	ids := make([]int, 0, len(a)+len(b))
	for id := range a {
		ids = append(ids, id)
	}
	for id := range b {
		if _, ok := a[id]; !ok {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		af, aok := a[id]
		bf, bok := b[id]
		ad, bd := diffDefinition(af, aok, am), diffDefinition(bf, bok, bm)
		result.Definitions = append(result.Definitions, compareDefinitions(id, ad, bd))
		as, ak := diffMembers(from, af.folder, ad.State)
		bs, bk := diffMembers(to, bf.folder, bd.State)
		_, onlyA, onlyB := inventory.PartitionKeys(ak, bk)
		m := MembershipComparison{FolderID: id, From: as, To: bs,
			Added: []inventory.Key{}, Removed: []inventory.Key{},
			UnknownInFrom: []inventory.Key{}, UnknownInTo: []inventory.Key{}, RuleLinks: []RuleLink{}}
		if as.State == inventory.Complete {
			m.Added = onlyB
		} else {
			m.UnknownInFrom = onlyB
		}
		if bs.State == inventory.Complete {
			m.Removed = onlyA
		} else {
			m.UnknownInTo = onlyA
		}
		// A link names direct evidence shared by both blocks, never a causal
		// claim that a person edited a rule or that a chat left the account.
		if ad.Rules != nil && bd.Rules != nil {
			fromPinned, unknownFromPinned := ruleKeys(ad.Rules.Pinned)
			fromInclude, unknownFromInclude := ruleKeys(ad.Rules.Include)
			fromExclude, unknownFromExclude := ruleKeys(ad.Rules.Exclude)
			toPinned, unknownToPinned := ruleKeys(bd.Rules.Pinned)
			toInclude, unknownToInclude := ruleKeys(bd.Rules.Include)
			toExclude, unknownToExclude := ruleKeys(bd.Rules.Exclude)
			if !unknownFromPinned && !unknownFromInclude && !unknownFromExclude && !unknownToPinned && !unknownToInclude && !unknownToExclude {
				for _, key := range m.Added {
					if toPinned[key] && !fromPinned[key] && !toExclude[key] && bk[key].Evidence == "pinned" {
						m.RuleLinks = append(m.RuleLinks, RuleLink{Key: key, Evidence: "new_pinned_reference"})
					} else if toInclude[key] && !fromInclude[key] && !toPinned[key] && !toExclude[key] && bk[key].Evidence == "include" {
						m.RuleLinks = append(m.RuleLinks, RuleLink{Key: key, Evidence: "new_include_reference"})
					}
				}
				for _, key := range m.Removed {
					if toExclude[key] && !fromExclude[key] {
						m.RuleLinks = append(m.RuleLinks, RuleLink{Key: key, Evidence: "new_explicit_exclusion"})
					}
				}
			}
		}
		result.Membership = append(result.Membership, m)
	}
	return result, nil
}

func indexDiffFolders(s Snapshot) (map[int]diffFolder, DiffObservation, error) {
	m := DiffObservation{ObservedAt: s.ObservedAt, Complete: s.Complete, DialogScan: s.DialogScan, FoldersState: inventory.Partial}
	if s.Folders == nil {
		m.FoldersState = "unavailable"
	} else if s.Complete {
		m.FoldersState = inventory.Complete
	}
	folders := make(map[int]diffFolder)
	for position, f := range s.Folders {
		if f.ID <= 0 {
			m.UnmappedCount++
			continue
		}
		if _, exists := folders[f.ID]; exists {
			return nil, m, fmt.Errorf("ambiguous folder ID %d in saved snapshot", f.ID)
		}
		folders[f.ID] = diffFolder{folder: f, position: position}
		if !supportedFolder(f) {
			m.UnmappedCount++
		}
	}
	if m.UnmappedCount > 0 && m.FoldersState == inventory.Complete {
		m.FoldersState = inventory.Partial
	}
	return folders, m, nil
}

func diffDefinition(f diffFolder, exists bool, meta DiffObservation) DefinitionObservation {
	if !exists {
		state := "unknown"
		if meta.FoldersState == "unavailable" {
			state = "list_unavailable"
		} else if meta.FoldersState == inventory.Complete {
			state = "not_observed"
		}
		return DefinitionObservation{State: state}
	}
	d := DefinitionObservation{State: "present", Position: new(f.position), Kind: new(f.folder.Kind)}
	if supportedFolder(f.folder) {
		d.Title, d.Rules = new(f.folder.Title), new(f.folder.Rules)
	}
	return d
}

func compareDefinitions(id int, a, b DefinitionObservation) DefinitionComparison {
	d := DefinitionComparison{FolderID: id, From: a, To: b, Changes: []FieldChange{}, UnavailableFields: []string{}}
	add := func(field string, before, after any) {
		if !reflect.DeepEqual(before, after) {
			d.Changes = append(d.Changes, FieldChange{Field: field, Before: before, After: after})
		}
	}
	if (a.State == "present" && b.State == "not_observed") || (a.State == "not_observed" && b.State == "present") {
		add("observation", a.State, b.State)
	}
	if a.State != "present" || b.State != "present" {
		if a.State == "unknown" || b.State == "unknown" || a.State == "list_unavailable" || b.State == "list_unavailable" {
			d.UnavailableFields = append(d.UnavailableFields, "observation")
		}
		d.UnavailableFields = append(d.UnavailableFields, "position", "kind", "title", "rules")
		return d
	}
	add("position", *a.Position, *b.Position)
	add("kind", *a.Kind, *b.Kind)
	if a.Title != nil && b.Title != nil {
		add("title", *a.Title, *b.Title)
	} else {
		d.UnavailableFields = append(d.UnavailableFields, "title")
	}
	if a.Rules == nil || b.Rules == nil {
		d.UnavailableFields = append(d.UnavailableFields, "rules")
		return d
	}
	for _, field := range []struct {
		name string
		a, b []RulePeer
	}{{"pinned", a.Rules.Pinned, b.Rules.Pinned}, {"include", a.Rules.Include, b.Rules.Include}, {"exclude", a.Rules.Exclude, b.Rules.Exclude}} {
		ak, ai := ruleKeys(field.a)
		bk, bi := ruleKeys(field.b)
		if ai || bi {
			d.UnavailableFields = append(d.UnavailableFields, field.name)
			continue
		}
		if field.name == "pinned" {
			// Compare typed keys in saved order. Constructor annotations do not
			// change the identity or order of supported references.
			ordered := func(refs []RulePeer) []inventory.Key {
				keys := make([]inventory.Key, 0, len(refs))
				for _, ref := range refs {
					keys = append(keys, ref.Key)
				}
				return keys
			}
			add(field.name, ordered(field.a), ordered(field.b))
		} else {
			_, before, _ := inventory.PartitionKeys(ak, map[inventory.Key]bool{})
			_, after, _ := inventory.PartitionKeys(bk, map[inventory.Key]bool{})
			add(field.name, before, after)
		}
	}
	for _, field := range []struct {
		name string
		a, b bool
	}{
		{"contacts", a.Rules.Contacts, b.Rules.Contacts}, {"non_contacts", a.Rules.NonContacts, b.Rules.NonContacts},
		{"groups", a.Rules.Groups, b.Rules.Groups}, {"broadcasts", a.Rules.Broadcasts, b.Rules.Broadcasts},
		{"bots", a.Rules.Bots, b.Rules.Bots}, {"exclude_muted", a.Rules.ExcludeMuted, b.Rules.ExcludeMuted},
		{"exclude_read", a.Rules.ExcludeRead, b.Rules.ExcludeRead}, {"exclude_archived", a.Rules.ExcludeArchived, b.Rules.ExcludeArchived},
	} {
		add(field.name, field.a, field.b)
	}
	return d
}

func diffMembers(s Snapshot, f Folder, definitionState string) (MembershipObservation, map[inventory.Key]Member) {
	m := MembershipObservation{State: "unavailable", Reasons: []string{}}
	keys := make(map[inventory.Key]Member)
	if definitionState != "present" {
		m.State = definitionState
		m.Reasons = append(m.Reasons, "folder_"+definitionState)
		return m, keys
	}
	if !supportedFolder(f) {
		m.Reasons = append(m.Reasons, "unsupported_filter")
		return m, keys
	}
	if f.Members == nil {
		m.Reasons = append(m.Reasons, "member_rows_unavailable")
		return m, keys
	}
	m.State, m.Reasons = f.Status, slices.Clone(f.Reasons)
	if m.Reasons == nil {
		m.Reasons = []string{}
	}
	for _, member := range f.Members {
		if !ValidPeerKey(member.Key) {
			m.Reasons = append(m.Reasons, "invalid_member_key")
			continue
		}
		if previous, exists := keys[member.Key]; exists && previous.Evidence != member.Evidence {
			// The key is still observed, but conflicting annotations cannot
			// establish a link to a particular rule.
			member.Evidence = ""
		}
		keys[member.Key] = member
	}
	for _, refs := range [][]RulePeer{f.Rules.Pinned, f.Rules.Include, f.Rules.Exclude} {
		if _, unknown := ruleKeys(refs); unknown {
			m.Reasons = append(m.Reasons, "unsupported_rule_peer")
		}
	}
	if f.Rules.Dynamic() && (s.DialogScan == nil || s.DialogScan.Main.Status != inventory.Complete || s.DialogScan.Archive.Status != inventory.Complete) {
		m.Reasons = append(m.Reasons, "incomplete_dialog_scan")
	}
	if m.State != inventory.Complete || len(m.Reasons) > 0 {
		m.State = inventory.Partial
		if len(m.Reasons) == 0 {
			m.Reasons = append(m.Reasons, "membership_not_complete")
		}
	}
	slices.Sort(m.Reasons)
	m.Reasons = slices.Compact(m.Reasons)
	m.Count = new(len(keys))
	return m, keys
}
