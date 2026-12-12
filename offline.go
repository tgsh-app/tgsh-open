package inventory

import (
	"cmp"
	"errors"
	"regexp"
	"slices"
)

type LocatedDialog struct {
	Folder string `json:"folder"`
	Dialog
}

type FolderSummary struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
	Count  int    `json:"count"`
}

type Summary struct {
	OwnerUserID        string        `json:"owner_user_id"`
	StartedAt          string        `json:"started_at"`
	FinishedAt         string        `json:"finished_at"`
	Main               FolderSummary `json:"main"`
	Archive            FolderSummary `json:"archive"`
	Complete           bool          `json:"complete"`
	PlacementConflicts []Key         `json:"placement_conflicts"`
}

type SearchResult struct {
	Observation Summary         `json:"observation"`
	Matches     []LocatedDialog `json:"matches"`
}

type Comparison struct {
	First      Summary `json:"first"`
	Second     Summary `json:"second"`
	Common     []Key   `json:"common"`
	OnlyFirst  []Key   `json:"only_first"`
	OnlySecond []Key   `json:"only_second"`
	Scope      string  `json:"scope"`
}

func (o *Observation) Search(title, id string) (SearchResult, error) {
	if (title == "") == (id == "") {
		return SearchResult{}, errors.New("provide exactly one of --title or --id")
	}
	if id != "" && !ValidID(id) {
		return SearchResult{}, errors.New("--id must be a positive decimal inventory ID")
	}
	pattern, err := regexp.Compile("(?i)" + regexp.QuoteMeta(title))
	if err != nil {
		return SearchResult{}, err
	}
	result := SearchResult{Observation: o.Summary(), Matches: []LocatedDialog{}}
	for _, folder := range o.namedFolders() {
		for _, row := range folder.Dialogs {
			if (id != "" && id == row.PeerID) ||
				(title != "" && row.Title != nil && pattern.MatchString(*row.Title)) {
				result.Matches = append(result.Matches, LocatedDialog{Folder: folder.name, Dialog: row})
			}
		}
	}
	return result, nil
}

func Compare(first, second *Observation) (Comparison, error) {
	if first.OwnerUserID == second.OwnerUserID {
		return Comparison{}, errors.New("comparison requires different owner_user_id values")
	}
	a, b := first.placements(), second.placements()
	result := Comparison{
		First: first.summary(a), Second: second.summary(b),
		Scope: "Keys observed in the supplied files.",
	}
	if !result.First.Complete || !result.Second.Complete {
		result.Scope = "At least one observation is partial. A key missing from a partial file may still be visible to its owner."
	}
	result.Common, result.OnlyFirst, result.OnlySecond = PartitionKeys(a, b)
	return result, nil
}

// PartitionKeys returns the sorted intersection and the keys unique to each map.
func PartitionKeys[V any](first, second map[Key]V) (common, onlyFirst, onlySecond []Key) {
	common, onlyFirst, onlySecond = []Key{}, []Key{}, []Key{}
	for key := range first {
		if _, found := second[key]; found {
			common = append(common, key)
		} else {
			onlyFirst = append(onlyFirst, key)
		}
	}
	for key := range second {
		if _, found := first[key]; !found {
			onlySecond = append(onlySecond, key)
		}
	}
	sortKeys(common)
	sortKeys(onlyFirst)
	sortKeys(onlySecond)
	return common, onlyFirst, onlySecond
}

func (o *Observation) Summary() Summary {
	return o.summary(o.placements())
}

func (o *Observation) summary(keys map[Key]int) Summary {
	conflicts := []Key{}
	for key, placements := range keys {
		if placements > 1 {
			conflicts = append(conflicts, key)
		}
	}
	sortKeys(conflicts)
	main, archive := o.Folders.Main, o.Folders.Archive
	return Summary{
		OwnerUserID: o.OwnerUserID, StartedAt: o.StartedAt, FinishedAt: o.FinishedAt,
		Main:               FolderSummary{Status: main.Status, Reason: main.Reason, Count: len(main.Dialogs)},
		Archive:            FolderSummary{Status: archive.Status, Reason: archive.Reason, Count: len(archive.Dialogs)},
		Complete:           main.Status == Complete && archive.Status == Complete && len(conflicts) == 0,
		PlacementConflicts: conflicts,
	}
}

type namedFolder struct {
	name string
	Folder
}

func (o *Observation) namedFolders() [2]namedFolder {
	return [2]namedFolder{{"main", o.Folders.Main}, {"archive", o.Folders.Archive}}
}

func (o *Observation) placements() map[Key]int {
	keys := make(map[Key]int)
	for _, folder := range o.namedFolders() {
		for _, row := range folder.Dialogs {
			keys[row.Key]++
		}
	}
	return keys
}

func sortKeys(keys []Key) {
	slices.SortFunc(keys, func(a, b Key) int {
		return cmp.Or(
			cmp.Compare(a.PeerType, b.PeerType),
			cmp.Compare(len(a.PeerID), len(b.PeerID)),
			cmp.Compare(a.PeerID, b.PeerID),
		)
	})
}
