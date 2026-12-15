// Package folderinventory evaluates custom folder rules against observed dialogs.
package folderinventory

import (
	"cmp"
	"slices"
	"time"

	"github.com/tgsh-app/tgsh-open"
)

type Snapshot struct {
	ObservedAt time.Time   `json:"observed_at"`
	Complete   bool        `json:"complete"`
	DialogScan *DialogScan `json:"dialog_scan,omitempty"`
	Folders    []Folder    `json:"folders"`
	// Evidence is internal storage metadata, never part of a public v1 output.
	// Nil means that scan inputs were not retained, including legacy snapshots.
	Evidence *Evidence `json:"-"`
}

type DialogScan struct {
	Main    ScanStatus `json:"main"`
	Archive ScanStatus `json:"archive"`
}

type ScanStatus struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

type Folder struct {
	ID          int      `json:"id"`
	Title       string   `json:"title"`
	Kind        string   `json:"kind"`
	Constructor string   `json:"constructor,omitempty"`
	Rules       Rules    `json:"rules"`
	Status      string   `json:"status"`
	Reasons     []string `json:"reasons,omitempty"`
	Members     []Member `json:"members"`
}

type Rules struct {
	Pinned          []RulePeer `json:"pinned"`
	Include         []RulePeer `json:"include"`
	Exclude         []RulePeer `json:"exclude"`
	Contacts        bool       `json:"contacts"`
	NonContacts     bool       `json:"non_contacts"`
	Groups          bool       `json:"groups"`
	Broadcasts      bool       `json:"broadcasts"`
	Bots            bool       `json:"bots"`
	ExcludeMuted    bool       `json:"exclude_muted"`
	ExcludeRead     bool       `json:"exclude_read"`
	ExcludeArchived bool       `json:"exclude_archived"`
}

func (r Rules) Dynamic() bool {
	return r.Contacts || r.NonContacts || r.Groups || r.Broadcasts || r.Bots
}

type RulePeer struct {
	inventory.Key
	Constructor string `json:"constructor,omitempty"`
}

type Member struct {
	inventory.Key
	Kind     string  `json:"kind"`
	Title    *string `json:"title,omitempty"`
	Username *string `json:"username,omitempty"`
	Archived *bool   `json:"archived,omitempty"`
	Evidence string  `json:"evidence"`
}

type Category uint8

const (
	UnknownCategory Category = iota
	Contact
	NonContact
	Group
	Broadcast
	Bot
)

// Dialog holds folder-specific facts separately from Inventory v1. A nil
// boolean means the response did not establish the fact, or reads disagreed.
type Dialog struct {
	Member
	Category Category
	Unread   *bool
	Mention  *bool
	Muted    *bool
	// Facts preserves raw O1 inputs independently of the v1 evaluator above.
	Facts Fact
}

func Evaluate(folders []Folder, scan *DialogScan, dialogs map[inventory.Key]Dialog, observedAt time.Time) Snapshot {
	result := Snapshot{ObservedAt: observedAt, Complete: true, DialogScan: scan, Folders: folders}
	ids := make(map[int]int)
	for _, folder := range folders {
		ids[folder.ID]++
	}
	for i := range result.Folders {
		f := &result.Folders[i]
		if f.Kind != "ordinary" && f.Kind != "shared" {
			f.addReason("unsupported_filter")
		} else {
			if f.ID <= 0 {
				f.addReason("invalid_folder_id")
			}
			if ids[f.ID] > 1 {
				f.addReason("duplicate_folder_id")
			}
			f.evaluateMembers(scan, dialogs)
		}
		if f.Members == nil {
			f.Members = []Member{}
		}
		f.Status = inventory.Complete
		if len(f.Reasons) > 0 {
			slices.Sort(f.Reasons)
			f.Status = inventory.Partial
			result.Complete = false
		}
	}
	return result
}

func (f *Folder) addReason(reason string) {
	if !slices.Contains(f.Reasons, reason) {
		f.Reasons = append(f.Reasons, reason)
	}
}

func ruleKeys(peers []RulePeer) (map[inventory.Key]bool, bool) {
	keys := make(map[inventory.Key]bool, len(peers))
	unknown := false
	for _, p := range peers {
		if !inventory.ValidID(p.PeerID) || (p.PeerType != "user" && p.PeerType != "chat" && p.PeerType != "channel") {
			unknown = true
			continue
		}
		keys[p.Key] = true
	}
	return keys, unknown
}

func (f *Folder) evaluateMembers(scan *DialogScan, dialogs map[inventory.Key]Dialog) {
	excluded, unknownExclude := ruleKeys(f.Rules.Exclude)
	included, unknownInclude := ruleKeys(f.Rules.Include)
	pinned, unknownPinned := ruleKeys(f.Rules.Pinned)
	if unknownInclude || unknownPinned || unknownExclude {
		f.addReason("unsupported_rule_peer")
	}
	dynamic := f.Rules.Dynamic()
	if dynamic && (scan == nil || scan.Main.Status != inventory.Complete || scan.Archive.Status != inventory.Complete) {
		f.addReason("incomplete_dialog_scan")
	}
	for key := range pinned {
		included[key] = true
	}
	for key := range included {
		if _, observed := dialogs[key]; !observed && !excluded[key] {
			f.addReason("unobserved_explicit_peer")
		}
	}
	if unknownExclude {
		// An unresolved exclusion might refer to any candidate in the folder.
		return
	}
	for key, dialog := range dialogs {
		if excluded[key] {
			continue
		}
		member := dialog.Member
		switch {
		case pinned[key]:
			member.Evidence = "pinned"
		case included[key]:
			member.Evidence = "include"
		case dynamic && f.matches(dialog):
			member.Evidence = "category"
		default:
			continue
		}
		f.Members = append(f.Members, member)
	}
	slices.SortFunc(f.Members, func(a, b Member) int {
		return cmp.Or(cmp.Compare(a.PeerType, b.PeerType), cmp.Compare(len(a.PeerID), len(b.PeerID)), cmp.Compare(a.PeerID, b.PeerID))
	})
}

func (r Rules) categoryEnabled(category Category) *bool {
	switch category {
	case Contact:
		return new(r.Contacts)
	case NonContact:
		return new(r.NonContacts)
	case Group:
		return new(r.Groups)
	case Broadcast:
		return new(r.Broadcasts)
	case Bot:
		return new(r.Bots)
	default:
		return nil
	}
}

func (f *Folder) matches(dialog Dialog) bool {
	category := f.Rules.categoryEnabled(dialog.Category)
	if no(category) || (f.Rules.ExcludeArchived && yes(dialog.Archived)) {
		return false
	}
	read := no(dialog.Unread) && no(dialog.Mention)
	if f.Rules.ExcludeRead && read {
		return false
	}
	muteException := yes(dialog.Mention) && no(dialog.Archived)
	if f.Rules.ExcludeMuted && yes(dialog.Muted) && (no(dialog.Mention) || yes(dialog.Archived)) {
		return false
	}

	known := true
	if category == nil {
		f.addReason("unknown_category")
		known = false
	}
	if f.Rules.ExcludeArchived && dialog.Archived == nil {
		f.addReason("unknown_archive_placement")
		known = false
	}
	if f.Rules.ExcludeRead && !yes(dialog.Unread) && !yes(dialog.Mention) {
		f.addReason("unknown_read_state")
		known = false
	}
	if f.Rules.ExcludeMuted && !no(dialog.Muted) && !muteException {
		f.addReason("unknown_mute_state")
		known = false
	}
	return known
}

func yes(value *bool) bool { return value != nil && *value }
func no(value *bool) bool  { return value != nil && !*value }
