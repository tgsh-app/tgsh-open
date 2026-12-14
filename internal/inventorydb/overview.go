package inventorydb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
)

// Overview is the complete, unfiltered account-overview v1 reconciliation file.
// Its blocks describe independently selected observations in one read transaction.
type Overview struct {
	Format      string            `json:"format"`
	Version     int               `json:"version"`
	Source      string            `json:"source"`
	OwnerUserID string            `json:"owner_user_id"`
	AsOf        string            `json:"as_of"`
	GeneratedAt string            `json:"generated_at"`
	Truncated   bool              `json:"truncated"`
	Inventory   *InventoryAtBlock `json:"inventory"`
	Folders     *OverviewFolders  `json:"folders"`
}

type OverviewFolders struct {
	ObservedAt    string                `json:"observed_at"`
	Scan          *InventoryAtPlacement `json:"scan"`
	Complete      bool                  `json:"complete"`
	Items         []OverviewFolder      `json:"items"`
	UnmappedCount int                   `json:"unmapped_count"`
}

type OverviewFolder struct {
	FolderID   int                    `json:"folder_id"`
	Position   int                    `json:"position"`
	Kind       string                 `json:"kind"`
	Rules      OverviewRules          `json:"rules"`
	Status     string                 `json:"status"`
	Reasons    []string               `json:"reasons"`
	Members    []OverviewFolderMember `json:"members"`
	Unresolved []inventory.Key        `json:"unresolved"`
}

type OverviewRules struct {
	Pinned  []inventory.Key `json:"pinned"`
	Include []inventory.Key `json:"include"`
	Exclude []inventory.Key `json:"exclude"`
	Flags   []string        `json:"flags"`
}

type OverviewFolderMember struct {
	Key      inventory.Key `json:"key"`
	Evidence string        `json:"evidence"`
}

// ReadOverview never migrates storage or opens a session. No document is returned
// when neither block is available; an available empty block is different.
func ReadOverview(ctx context.Context, path, profile, asOf string) (Overview, error) {
	if err := validateTarget(path, profile); err != nil {
		return Overview{}, err
	}
	generated := time.Now().UTC()
	var result Overview
	err := readSnapshots(ctx, path, func(tx *sql.Tx, version int32) error {
		var err error
		result, err = readOverviewTx(ctx, tx, version, profile, asOf, generated)
		return err
	})
	if err != nil {
		return Overview{}, fmt.Errorf("db overview: %w", err)
	}
	return result, nil
}

func readOverviewTx(ctx context.Context, tx *sql.Tx, version int32, profile, asOf string, generated time.Time) (Overview, error) {
	view, err := ReadInventoryAtTx(ctx, tx, InventoryAtSelector{Profile: profile, AsOf: asOf}, generated)
	if err != nil && !errors.Is(err, ErrNoInventoryAt) {
		return Overview{}, err
	}
	result := Overview{Format: "account-overview", Version: 1, Source: legacySource,
		GeneratedAt: generated.UTC().Format(time.RFC3339Nano), AsOf: asOf}
	if result.AsOf == "" {
		result.AsOf = result.GeneratedAt
	}
	if err == nil {
		result.OwnerUserID, result.Inventory = view.OwnerUserID, &view.Inventory
	} else if err := readFolderOwner(ctx, tx, profile, &result.OwnerUserID); err != nil {
		return Overview{}, err
	}
	// InventoryAt validated the owner and cutoff even when there were no dialogs.
	result.Folders, err = readOverviewFolders(ctx, tx, version, profile, result.AsOf)
	if err != nil {
		return Overview{}, err
	}
	if result.Inventory == nil && result.Folders == nil {
		return Overview{}, errors.New("no inventory or folder data at or before the cutoff")
	}
	return result, nil
}

func readOverviewFolders(ctx context.Context, tx *sql.Tx, version int32, profile, asOf string) (*OverviewFolders, error) {
	if version == dialogSchemaVersion {
		return nil, nil
	}
	table := "folder_snapshots"
	if version >= folderHistorySchemaVersion {
		table = "folder_snapshot_history"
	}
	// Stored folder keys have fixed nanoseconds; the cutoff may have more digits.
	// Compare canonical full-precision instant keys, not raw SQLite strings.
	cutoff, err := inventoryAtTimeKey(asOf)
	if err != nil {
		return nil, fmt.Errorf("--as-of: %w", err)
	}
	rows, err := tx.QueryContext(ctx, "SELECT observed_key, snapshot_json FROM "+table+" WHERE profile = ? ORDER BY observed_key DESC", profile)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var stored string
		var payload []byte
		if err := rows.Scan(&stored, &payload); err != nil {
			return nil, err
		}
		key, err := inventoryAtTimeKey(stored)
		if err != nil {
			return nil, errors.New("invalid folder observation time")
		}
		if key > cutoff {
			continue
		}
		var snapshot folderinventory.Snapshot
		if err := json.Unmarshal(payload, &snapshot); err != nil {
			return nil, err
		}
		if snapshot.ObservedAt.IsZero() || snapshot.ObservedAt.UTC().Format(folderTimeLayout) != stored {
			return nil, errors.New("folder observation time differs from stored key")
		}
		return projectOverviewFolders(snapshot)
	}
	return nil, rows.Err()
}

func projectOverviewFolders(snapshot folderinventory.Snapshot) (*OverviewFolders, error) {
	result := &OverviewFolders{ObservedAt: snapshot.ObservedAt.UTC().Format(time.RFC3339Nano),
		Complete: snapshot.Complete, Items: []OverviewFolder{}}
	if snapshot.DialogScan != nil {
		project := func(s folderinventory.ScanStatus) (InventoryAtScan, error) {
			if !summaryFolder(inventory.FolderSummary{Status: s.Status, Reason: s.Reason}) {
				return InventoryAtScan{}, errors.New("invalid folder dialog scan")
			}
			r := InventoryAtScan{Status: s.Status}
			if s.Reason != "" {
				r.Reason = &s.Reason
			}
			return r, nil
		}
		main, err := project(snapshot.DialogScan.Main)
		if err != nil {
			return nil, err
		}
		archive, err := project(snapshot.DialogScan.Archive)
		if err != nil {
			return nil, err
		}
		result.Scan = &InventoryAtPlacement{Main: main, Archive: archive}
	}
	ids := map[int]int{}
	for _, f := range snapshot.Folders {
		ids[f.ID]++
	}
	for position, f := range snapshot.Folders {
		if f.ID <= 0 || ids[f.ID] != 1 || (f.Kind != "ordinary" && f.Kind != "shared") ||
			(f.Status != inventory.Complete && f.Status != inventory.Partial) {
			result.UnmappedCount++
			result.Complete = false
			continue
		}
		e, err := folderinventory.Explain(snapshot, f.ID, nil)
		if err != nil {
			return nil, err
		}
		item := OverviewFolder{FolderID: f.ID, Position: position, Kind: f.Kind,
			Reasons: []string{}, Members: []OverviewFolderMember{}, Unresolved: []inventory.Key{}}
		addReason := func(reason string) {
			if !validOverviewReason(reason) {
				reason = "invalid_folder_reason"
			}
			if !slices.Contains(item.Reasons, reason) {
				item.Reasons = append(item.Reasons, reason)
			}
		}
		for _, reason := range e.UnknownConditions {
			addReason(reason)
		}
		item.Rules = OverviewRules{Pinned: []inventory.Key{}, Include: []inventory.Key{}, Exclude: []inventory.Key{}, Flags: []string{}}
		for _, list := range []struct {
			refs []folderinventory.RulePeer
			out  *[]inventory.Key
		}{{f.Rules.Pinned, &item.Rules.Pinned}, {f.Rules.Include, &item.Rules.Include}, {f.Rules.Exclude, &item.Rules.Exclude}} {
			for _, ref := range list.refs {
				if !folderinventory.ValidPeerKey(ref.Key) {
					addReason("unsupported_rule_peer")
					continue
				}
				if !slices.Contains(*list.out, ref.Key) {
					*list.out = append(*list.out, ref.Key)
				}
			}
		}
		for _, flag := range []struct {
			name string
			on   bool
		}{{"contacts", f.Rules.Contacts}, {"non_contacts", f.Rules.NonContacts}, {"groups", f.Rules.Groups},
			{"broadcasts", f.Rules.Broadcasts}, {"bots", f.Rules.Bots}, {"exclude_muted", f.Rules.ExcludeMuted},
			{"exclude_read", f.Rules.ExcludeRead}, {"exclude_archived", f.Rules.ExcludeArchived}} {
			if flag.on {
				item.Rules.Flags = append(item.Rules.Flags, flag.name)
			}
		}
		for _, member := range e.Folder.Members {
			if !folderinventory.ValidPeerKey(member.Key) {
				addReason("invalid_member")
				continue
			}
			// Definitions determine precedence even for older retained evaluations.
			if slices.Contains(item.Rules.Exclude, member.Key) {
				continue
			}
			evidence := member.Evidence
			switch {
			case slices.Contains(item.Rules.Pinned, member.Key):
				evidence = "pinned"
			case slices.Contains(item.Rules.Include, member.Key):
				evidence = "include"
			case evidence != "category" || !f.Rules.Dynamic():
				addReason("invalid_member_evidence")
				continue
			}
			item.Members = append(item.Members, OverviewFolderMember{Key: member.Key, Evidence: evidence})
		}
		// Explain identifies unresolved valid explicit keys, respecting exclusions.
		item.Unresolved = append(item.Unresolved, e.Unresolved...)
		if f.Status == inventory.Partial && len(item.Reasons) == 0 {
			addReason("incomplete_folder")
		}
		slices.Sort(item.Reasons)
		item.Status = inventory.Complete
		if len(item.Reasons) != 0 || len(item.Unresolved) != 0 {
			item.Status, result.Complete = inventory.Partial, false
		}
		result.Items = append(result.Items, item)
	}
	// An unexplained incomplete snapshot cannot establish a complete empty set.
	if !snapshot.Complete && result.UnmappedCount == 0 {
		allComplete := true
		for _, f := range result.Items {
			allComplete = allComplete && f.Status == inventory.Complete
		}
		if allComplete {
			return nil, errors.New("incomplete folder snapshot has no partial or unmapped records")
		}
	}
	return result, nil
}

func validOverviewReason(s string) bool {
	if len(s) == 0 || len(s) > 64 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for _, c := range s[1:] {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}
