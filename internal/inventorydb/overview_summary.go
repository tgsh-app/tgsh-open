package inventorydb

import (
	"errors"
	"slices"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
)

// OverviewOptions apply only to presentations, never to the reconciliation file.
type OverviewOptions struct {
	Kind      string         `json:"kind,omitempty"`
	Folder    int            `json:"folder,omitempty"`
	Placement string         `json:"placement,omitempty"`
	Problem   string         `json:"problem,omitempty"`
	Peer      *inventory.Key `json:"peer,omitempty"`
	Limit     int            `json:"limit"`
}

func (o OverviewOptions) Validate() error {
	if o.Limit < 0 || o.Limit > 1000 || o.Folder < 0 {
		return errors.New("--limit must be between 0 and 1000 and --folder must be positive")
	}
	if o.Kind != "" && o.Kind != "unavailable" && !slices.Contains([]string{"unknown", "dm", "bot", "group", "broadcast", "supergroup"}, o.Kind) {
		return errors.New("--kind must be dm, bot, group, broadcast, supergroup, unknown or unavailable")
	}
	if !slices.Contains([]string{"", "main", "archive", "conflict", "unknown"}, o.Placement) {
		return errors.New("--placement must be main, archive, conflict or unknown")
	}
	if !slices.Contains([]string{"", "unknown-kind", "placement-conflict", "folder-partial", "unresolved", "outside-folders", "outside-explicit", "unknown-folders", "unknown-explicit"}, o.Problem) {
		return errors.New("invalid --problem; see db overview --help")
	}
	if o.Peer != nil && !folderinventory.ValidPeerKey(*o.Peer) {
		return errors.New("--peer-type and --peer-id require an exact user, chat or channel key")
	}
	return nil
}

type OverviewCounts struct {
	ObservedUnique  int            `json:"observed_unique"`
	InventoryUnique *int           `json:"inventory_unique"`
	Main            *int           `json:"main"`
	Archive         *int           `json:"archive"`
	Conflicts       *int           `json:"placement_conflicts"`
	Kinds           map[string]int `json:"kinds"`
	KindUnavailable *int           `json:"kind_unavailable"`
	FolderUnique    *int           `json:"folder_unique"`
	Overlapping     *int           `json:"overlapping"`
	OutsideFolders  *int           `json:"outside_folders"`
	UnknownFolders  *int           `json:"unknown_folders"`
	OutsideExplicit *int           `json:"outside_explicit"`
	UnknownExplicit *int           `json:"unknown_explicit"`
}

type OverviewDetail struct {
	Key                 inventory.Key `json:"key"`
	Inventory           string        `json:"inventory"`
	Lists               []string      `json:"lists"`
	Kind                *string       `json:"kind"`
	FolderIDs           []int         `json:"folder_ids"`
	UnresolvedFolderIDs []int         `json:"unresolved_folder_ids"`
	OutsideFolders      string        `json:"outside_folders"`
	OutsideExplicit     string        `json:"outside_explicit"`
	Problems            []string      `json:"problems"`
}

type OverviewFolderCount struct {
	FolderID   int      `json:"folder_id"`
	Position   int      `json:"position"`
	Status     string   `json:"status"`
	Reasons    []string `json:"reasons"`
	Members    int      `json:"members"`
	Unresolved int      `json:"unresolved"`
}

type OverviewInventoryInfo struct {
	Selected      InventoryAtObservation  `json:"selected"`
	LastAttempt   InventoryAtObservation  `json:"last_attempt"`
	LastComplete  *InventoryAtObservation `json:"last_complete"`
	KeysAvailable bool                    `json:"keys_available"`
}

type OverviewFolderInfo struct {
	ObservedAt    string                `json:"observed_at"`
	Scan          *InventoryAtPlacement `json:"scan"`
	Complete      bool                  `json:"complete"`
	UnmappedCount int                   `json:"unmapped_count"`
	Count         int                   `json:"count"`
}

// OverviewSummary counts the whole selected observations before filters. Details
// use the union of inventory keys, folder members and unresolved keys, once per key.
type OverviewSummary struct {
	Format        string                 `json:"format"`
	Version       int                    `json:"version"`
	OwnerUserID   string                 `json:"owner_user_id"`
	AsOf          string                 `json:"as_of"`
	GeneratedAt   string                 `json:"generated_at"`
	Scope         string                 `json:"scope"`
	Filters       OverviewOptions        `json:"filters"`
	Inventory     *OverviewInventoryInfo `json:"inventory"`
	Folders       *OverviewFolderInfo    `json:"folders"`
	Counts        OverviewCounts         `json:"counts"`
	Matched       int                    `json:"matched"`
	Returned      int                    `json:"returned"`
	Truncated     bool                   `json:"truncated"`
	Details       []OverviewDetail       `json:"details"`
	FolderCounts  []OverviewFolderCount  `json:"folder_counts"`
	FolderMatched int                    `json:"folder_matched"`
}

func SummarizeOverview(view Overview, options OverviewOptions) (OverviewSummary, error) {
	if err := options.Validate(); err != nil {
		return OverviewSummary{}, err
	}
	result := OverviewSummary{Format: "account-overview-summary", Version: 1, OwnerUserID: view.OwnerUserID,
		AsOf: view.AsOf, GeneratedAt: view.GeneratedAt, Scope: "counts: selected observations; outside groups: inventory keys; details: inventory keys union folder members union unresolved keys",
		Filters: options, Details: []OverviewDetail{}, FolderCounts: []OverviewFolderCount{}}
	rows := map[inventory.Key]OverviewDetail{}
	newRow := func(key inventory.Key) OverviewDetail {
		return OverviewDetail{Key: key, Inventory: "unknown", FolderIDs: []int{}, UnresolvedFolderIDs: []int{},
			OutsideFolders: "unknown", OutsideExplicit: "unknown", Problems: []string{}}
	}
	c := &result.Counts
	if view.Inventory != nil {
		i := view.Inventory
		result.Inventory = &OverviewInventoryInfo{Selected: i.Selected, LastAttempt: i.LastAttempt,
			LastComplete: i.LastComplete, KeysAvailable: i.Dialogs != nil}
		if i.Dialogs != nil {
			c.InventoryUnique, c.Main, c.Archive, c.Conflicts, c.KindUnavailable = new(len(i.Dialogs)), new(0), new(0), new(0), new(0)
			c.OutsideFolders, c.UnknownFolders, c.OutsideExplicit, c.UnknownExplicit = new(0), new(0), new(0), new(0)
			c.Kinds = map[string]int{"dm": 0, "bot": 0, "group": 0, "broadcast": 0, "supergroup": 0, "unknown": 0}
			for _, d := range i.Dialogs {
				r := newRow(d.Key)
				r.Inventory, r.Lists, r.Kind = "observed", d.Lists, d.Kind
				if slices.Contains(d.Lists, "main") {
					*c.Main++
				}
				if slices.Contains(d.Lists, "archive") {
					*c.Archive++
				}
				if len(d.Lists) == 2 {
					*c.Conflicts++
					r.Problems = append(r.Problems, "placement-conflict")
				}
				if d.Kind == nil {
					*c.KindUnavailable++
				} else {
					c.Kinds[*d.Kind]++
				}
				rows[d.Key] = r
			}
		}
	}
	if view.Folders != nil {
		f := view.Folders
		result.Folders = &OverviewFolderInfo{ObservedAt: f.ObservedAt, Scan: f.Scan, Complete: f.Complete,
			UnmappedCount: f.UnmappedCount, Count: len(f.Items)}
		c.FolderUnique, c.Overlapping = new(0), new(0)
		found := options.Folder == 0
		for _, folder := range f.Items {
			if options.Folder == 0 || options.Folder == folder.FolderID {
				found = true
				result.FolderMatched++
				if len(result.FolderCounts) < options.Limit {
					result.FolderCounts = append(result.FolderCounts, OverviewFolderCount{FolderID: folder.FolderID,
						Position: folder.Position, Status: folder.Status, Reasons: folder.Reasons,
						Members: len(folder.Members), Unresolved: len(folder.Unresolved)})
				}
			}
			for _, m := range folder.Members {
				r, ok := rows[m.Key]
				if !ok {
					r = newRow(m.Key)
				}
				r.FolderIDs = append(r.FolderIDs, folder.FolderID)
				rows[m.Key] = r
			}
			for _, key := range folder.Unresolved {
				r, ok := rows[key]
				if !ok {
					r = newRow(key)
				}
				r.UnresolvedFolderIDs = append(r.UnresolvedFolderIDs, folder.FolderID)
				rows[key] = r
			}
		}
		if !found {
			return OverviewSummary{}, errors.New("folder ID unavailable or ambiguous in selected snapshot")
		}
	} else if options.Folder != 0 {
		return OverviewSummary{}, errors.New("no folder snapshot at the cutoff")
	}
	keys := map[inventory.Key]string{}
	for key, r := range rows {
		keys[key] = ""
		if r.Inventory != "observed" && view.Inventory != nil && view.Inventory.Dialogs != nil && view.Inventory.Selected.Complete {
			r.Inventory = "absent"
		}
		if r.Kind == nil || *r.Kind == "unknown" {
			r.Problems = append(r.Problems, "unknown-kind")
		}
		slices.Sort(r.FolderIDs)
		slices.Sort(r.UnresolvedFolderIDs)
		if r.Inventory == "observed" || len(r.FolderIDs) > 0 {
			c.ObservedUnique++
		}
		if view.Folders != nil {
			if len(r.FolderIDs) > 0 {
				*c.FolderUnique++
			}
			if len(r.FolderIDs) > 1 {
				*c.Overlapping++
			}
			for _, f := range view.Folders.Items {
				if f.Status == inventory.Partial && slices.Contains(r.FolderIDs, f.FolderID) {
					r.Problems = append(r.Problems, "folder-partial")
				}
				if slices.Contains(f.Unresolved, key) {
					r.Problems = append(r.Problems, "unresolved")
				}
			}
		}
		// Outside groups are scoped to retained inventory keys. Folder-only keys
		// have no selected inventory placement or subtype; do not borrow either.
		if r.Inventory == "observed" {
			r.OutsideFolders, r.OutsideExplicit = overviewOutside(view.Folders, key, r.FolderIDs)
			for _, group := range []struct {
				state, outside, unknown string
				no, unsure              *int
			}{
				{r.OutsideFolders, "outside-folders", "unknown-folders", c.OutsideFolders, c.UnknownFolders},
				{r.OutsideExplicit, "outside-explicit", "unknown-explicit", c.OutsideExplicit, c.UnknownExplicit},
			} {
				if group.state == "yes" {
					*group.no++
					r.Problems = append(r.Problems, group.outside)
				}
				if group.state == "unknown" {
					*group.unsure++
					r.Problems = append(r.Problems, group.unknown)
				}
			}
		}
		slices.Sort(r.Problems)
		r.Problems = slices.Compact(r.Problems)
		rows[key] = r
	}
	_, ordered, _ := inventory.PartitionKeys(keys, map[inventory.Key]string{})
	for _, key := range ordered {
		r := rows[key]
		if options.Peer != nil && *options.Peer != key {
			continue
		}
		if options.Kind != "" && ((r.Kind == nil && options.Kind != "unavailable") || (r.Kind != nil && options.Kind != *r.Kind)) {
			continue
		}
		if options.Folder != 0 && !slices.Contains(r.FolderIDs, options.Folder) && !slices.Contains(r.UnresolvedFolderIDs, options.Folder) {
			continue
		}
		if options.Placement == "unknown" && r.Lists != nil {
			continue
		}
		if options.Placement == "conflict" && len(r.Lists) != 2 {
			continue
		}
		if (options.Placement == "main" || options.Placement == "archive") && !slices.Contains(r.Lists, options.Placement) {
			continue
		}
		if options.Problem != "" && !slices.Contains(r.Problems, options.Problem) {
			continue
		}
		result.Matched++
		if len(result.Details) < options.Limit {
			result.Details = append(result.Details, r)
		}
	}
	result.Returned = len(result.Details)
	result.Truncated = result.Returned < result.Matched || len(result.FolderCounts) < result.FolderMatched
	return result, nil
}

func overviewOutside(folders *OverviewFolders, key inventory.Key, memberships []int) (string, string) {
	outside, explicit := "unknown", "unknown"
	if folders == nil {
		return outside, explicit
	}
	if len(memberships) > 0 {
		outside = "no"
	} else if folders.Complete {
		outside = "yes"
	}
	// Partial member scans do not invalidate identifiable rule definitions.
	// Unsupported references or unmapped records can hide an explicit inclusion.
	uncertain := folders.UnmappedCount > 0
	for _, f := range folders.Items {
		unsupported := slices.Contains(f.Reasons, "unsupported_rule_peer")
		uncertain = uncertain || unsupported
		if !slices.Contains(f.Rules.Exclude, key) && (slices.Contains(f.Rules.Include, key) || slices.Contains(f.Rules.Pinned, key)) {
			if !unsupported {
				return outside, "no"
			}
		}
	}
	if !uncertain {
		explicit = "yes"
	}
	return outside, explicit
}
