package folderinventory

import (
	"errors"
	"slices"
	"time"

	"github.com/tgsh-app/tgsh-open"
)

// Explanation describes retained evidence, not a new evaluation or live state.
// The caller supplies exactly one owner's snapshot. No other inventory is needed.
type Explanation struct {
	ObservedAt        time.Time        `json:"observed_at"`
	SnapshotComplete  bool             `json:"snapshot_complete"`
	DialogScan        *DialogScan      `json:"dialog_scan"`
	Folder            Folder           `json:"folder"`
	MemberCount       int              `json:"member_count"`
	References        []ReferenceFate  `json:"references"`
	Unresolved        []inventory.Key  `json:"unresolved"`
	UnknownConditions []string         `json:"unknown_conditions"`
	UnavailableInputs []string         `json:"unavailable_inputs"`
	Peer              *PeerExplanation `json:"peer,omitempty"`
}

type ReferenceFate struct {
	Rule    string   `json:"rule"`
	Peer    RulePeer `json:"peer"`
	Outcome string   `json:"outcome"`
	Reasons []string `json:"reasons"`
}

type PeerExplanation struct {
	inventory.Key
	Outcome  string   `json:"outcome"`
	Evidence string   `json:"evidence,omitempty"`
	Reasons  []string `json:"reasons"`
}

// ValidPeerKey checks the exact typed key shared by references and CLI selectors.
func ValidPeerKey(key inventory.Key) bool {
	return inventory.ValidID(key.PeerID) && (key.PeerType == "user" || key.PeerType == "chat" || key.PeerType == "channel")
}

// Explain retains the proven member subset even when the folder is partial.
// Missing evaluator inputs are never reconstructed from another observation.
func Explain(snapshot Snapshot, folderID int, peer *inventory.Key) (Explanation, error) {
	if folderID <= 0 {
		return Explanation{}, errors.New("folder ID must be positive")
	}
	if peer != nil && !ValidPeerKey(*peer) {
		return Explanation{}, errors.New("peer requires an exact user, chat or channel key with a positive decimal ID")
	}
	var selected *Folder
	for i := range snapshot.Folders {
		if snapshot.Folders[i].ID == folderID {
			if selected != nil {
				return Explanation{}, errors.New("ambiguous folder ID in saved snapshot")
			}
			selected = &snapshot.Folders[i]
		}
	}
	if selected == nil {
		return Explanation{}, errors.New("folder not found in selected snapshot")
	}
	f := *selected
	// Copy before deduplication: explaining must not mutate the caller's snapshot.
	f.Members = make([]Member, 0, len(selected.Members))
	seen := make(map[inventory.Key]bool)
	for _, member := range selected.Members {
		if !seen[member.Key] {
			f.Members = append(f.Members, member)
			seen[member.Key] = true
		}
	}
	e := Explanation{ObservedAt: snapshot.ObservedAt, SnapshotComplete: snapshot.Complete,
		DialogScan: snapshot.DialogScan, Folder: f, MemberCount: len(f.Members),
		References: []ReferenceFate{}, Unresolved: []inventory.Key{},
		UnknownConditions: slices.Clone(f.Reasons), UnavailableInputs: []string{}}
	if e.UnknownConditions == nil {
		e.UnknownConditions = []string{}
	}
	add := func(reason string) {
		if !slices.Contains(e.UnknownConditions, reason) {
			e.UnknownConditions = append(e.UnknownConditions, reason)
		}
	}
	if !supportedFolder(f) {
		add("unsupported_filter")
	}
	if f.Rules.Dynamic() && (snapshot.DialogScan == nil || snapshot.DialogScan.Main.Status != inventory.Complete || snapshot.DialogScan.Archive.Status != inventory.Complete) {
		add("incomplete_dialog_scan")
	}
	if f.Rules.Contacts != f.Rules.NonContacts {
		e.UnavailableInputs = append(e.UnavailableInputs, "contact_status_not_retained")
	}
	if f.Rules.ExcludeRead {
		e.UnavailableInputs = append(e.UnavailableInputs, "read_state_not_retained", "mention_state_not_retained")
	}
	if f.Rules.ExcludeMuted {
		e.UnavailableInputs = append(e.UnavailableInputs, "mute_state_not_retained", "mention_state_not_retained")
	}
	for _, list := range []struct {
		name  string
		peers []RulePeer
	}{{"pinned", f.Rules.Pinned}, {"include", f.Rules.Include}, {"exclude", f.Rules.Exclude}} {
		for _, ref := range list.peers {
			fate := ReferenceFate{Rule: list.name, Peer: ref, Outcome: "unknown", Reasons: []string{}}
			if !ValidPeerKey(ref.Key) {
				fate.Reasons = append(fate.Reasons, "unsupported_rule_peer")
				add("unsupported_rule_peer")
			} else {
				p := explainPeer(snapshot, f, ref.Key)
				fate.Outcome, fate.Reasons = p.Outcome, p.Reasons
				if slices.Contains(p.Reasons, "unobserved_explicit_peer") {
					fate.Outcome = "unresolved"
					if !slices.Contains(e.Unresolved, ref.Key) {
						e.Unresolved = append(e.Unresolved, ref.Key)
					}
					add("unobserved_explicit_peer")
				}
			}
			e.References = append(e.References, fate)
		}
	}
	if peer != nil {
		p := explainPeer(snapshot, f, *peer)
		e.Peer = &p
	}
	slices.Sort(e.UnknownConditions)
	e.UnknownConditions = slices.Compact(e.UnknownConditions)
	slices.Sort(e.UnavailableInputs)
	e.UnavailableInputs = slices.Compact(e.UnavailableInputs)
	return e, nil
}

func supportedFolder(f Folder) bool { return f.Kind == "ordinary" || f.Kind == "shared" }

func explainPeer(snapshot Snapshot, f Folder, key inventory.Key) PeerExplanation {
	p := PeerExplanation{Key: key, Outcome: "unknown", Reasons: []string{}}
	if !supportedFolder(f) {
		p.Reasons = append(p.Reasons, "unsupported_filter")
		return p
	}
	excluded, unknownExclude := ruleKeys(f.Rules.Exclude)
	if excluded[key] {
		p.Outcome, p.Reasons = "excluded", []string{"explicit_exclude"}
		return p
	}
	for _, member := range f.Members {
		if member.Key == key {
			p.Outcome, p.Evidence = "member", member.Evidence
			return p
		}
	}
	if unknownExclude {
		p.Reasons = append(p.Reasons, "unsupported_exclusion_peer")
		return p
	}
	included, unknownInclude := ruleKeys(f.Rules.Include)
	pinned, unknownPinned := ruleKeys(f.Rules.Pinned)
	if included[key] || pinned[key] {
		p.Reasons = append(p.Reasons, "unobserved_explicit_peer", "dialog_observation_not_retained")
		if snapshot.DialogScan == nil || snapshot.DialogScan.Main.Status != inventory.Complete || snapshot.DialogScan.Archive.Status != inventory.Complete {
			p.Reasons = append(p.Reasons, "incomplete_dialog_scan")
		}
		return p
	}
	if unknownInclude || unknownPinned {
		p.Reasons = append(p.Reasons, "unsupported_inclusion_peer")
		return p
	}
	if !f.Rules.Dynamic() {
		p.Outcome, p.Reasons = "not_matched", []string{"no_inclusion_rule"}
		return p
	}
	// Only kind and archive placement survive in members. Other folders may
	// supply these facts only within this very same snapshot, never a later list.
	kind, archived := retainedFacts(snapshot, key)
	category, missing := retainedCategory(f.Rules, key, kind)
	if no(category) {
		p.Outcome, p.Reasons = "not_matched", []string{"category_not_enabled"}
		return p
	}
	if f.Rules.ExcludeArchived && yes(archived) {
		p.Outcome, p.Reasons = "excluded", []string{"exclude_archived"}
		return p
	}
	if category == nil {
		p.Reasons = append(p.Reasons, missing)
		if key.PeerType == "user" && f.Rules.Contacts != f.Rules.NonContacts && missing != "contact_status_not_retained" {
			p.Reasons = append(p.Reasons, "contact_status_not_retained")
		}
	}
	if f.Rules.ExcludeArchived && archived == nil {
		p.Reasons = append(p.Reasons, "archive_placement_not_retained")
	}
	if f.Rules.ExcludeRead {
		p.Reasons = append(p.Reasons, "read_state_not_retained", "mention_state_not_retained")
	}
	if f.Rules.ExcludeMuted {
		p.Reasons = append(p.Reasons, "mute_state_not_retained", "mention_state_not_retained")
	}
	if len(p.Reasons) == 0 {
		p.Reasons = append(p.Reasons, "dialog_observation_not_retained")
	}
	if snapshot.DialogScan == nil || snapshot.DialogScan.Main.Status != inventory.Complete || snapshot.DialogScan.Archive.Status != inventory.Complete {
		p.Reasons = append(p.Reasons, "incomplete_dialog_scan")
	}
	slices.Sort(p.Reasons)
	p.Reasons = slices.Compact(p.Reasons)
	return p
}

func retainedFacts(snapshot Snapshot, key inventory.Key) (string, *bool) {
	var first, kindConflict, archiveConflict bool
	var kind string
	var archived *bool
	for _, folder := range snapshot.Folders {
		for _, member := range folder.Members {
			if member.Key != key {
				continue
			}
			if !first {
				kind, archived, first = member.Kind, member.Archived, true
				continue
			}
			kindConflict = kindConflict || kind != member.Kind
			archiveConflict = archiveConflict || archived == nil || member.Archived == nil || *archived != *member.Archived
		}
	}
	if kindConflict {
		kind = ""
	}
	if archiveConflict {
		archived = nil
	}
	return kind, archived
}

func retainedCategory(r Rules, key inventory.Key, kind string) (*bool, string) {
	switch key.PeerType {
	case "chat":
		return new(r.Groups), ""
	case "channel":
		switch kind {
		case "supergroup":
			return new(r.Groups), ""
		case "broadcast":
			return new(r.Broadcasts), ""
		}
		if r.Groups == r.Broadcasts {
			return new(r.Groups), ""
		}
		return nil, "channel_kind_not_retained"
	case "user":
		if kind == "bot" {
			return new(r.Bots), ""
		}
		if kind == "dm" {
			if r.Contacts == r.NonContacts {
				return new(r.Contacts), ""
			}
			return nil, "contact_status_not_retained"
		}
		if r.Contacts == r.NonContacts && r.Contacts == r.Bots {
			return new(r.Contacts), ""
		}
		return nil, "user_category_not_retained"
	}
	return nil, "category_not_retained"
}
