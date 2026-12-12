package archivedb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"time"

	"github.com/tgsh-app/tgsh-open"
)

// This optional archive table leaves the coverage schema readable by older clients.
const folderCompositionSchema = `
CREATE TABLE IF NOT EXISTS folder_compositions (
    account TEXT NOT NULL,
    owner_id INTEGER NOT NULL,
    profile TEXT NOT NULL,
    folder_id INTEGER NOT NULL,
    snapshot_json TEXT NOT NULL,
    PRIMARY KEY (account, owner_id, profile, folder_id)
) STRICT;
`

type FolderScope struct {
	CoverageScope
	Profile  string
	FolderID int
}

type FolderObservation struct {
	ObservedAt time.Time `json:"observed_at"`
	Complete   bool      `json:"complete"`
}

type FolderCompositionChange struct {
	Previous      *FolderObservation `json:"previous,omitempty"`
	OlderSnapshot bool               `json:"older_snapshot,omitempty"`
	NewlyObserved []inventory.Key    `json:"newly_observed"`
	Removed       []inventory.Key    `json:"removed"`
	NotObserved   []inventory.Key    `json:"not_observed"`
}

type folderComposition struct {
	FolderObservation
	Members []inventory.Key `json:"members"`
	Known   []inventory.Key `json:"known"`
}

type FolderPeerCoverage struct {
	Days              []CoverageDay
	BasicChatConflict bool
}

// FolderCoverageDays checks ownership and reads coverage for the saved archive
// IDs in one read-only transaction. A missing archive has no coverage.
func FolderCoverageDays(ctx context.Context, path string, scope CoverageScope, window Window,
	ids []int64) (map[int64]FolderPeerCoverage, error) {
	dates, err := window.parse()
	if err != nil {
		return nil, err
	}
	observations := make(map[int64][]CoverageObservation, len(ids))
	coverage := make(map[int64]FolderPeerCoverage, len(ids))
	err = transaction(ctx, path, "ro", false, func(tx *sql.Tx) error {
		version, err := readSchemaVersion(ctx, tx)
		if err != nil {
			return err
		}
		for _, id := range ids {
			err := checkBasicChatOwner(ctx, tx, id, scope.OwnerID, version)
			if errors.Is(err, ErrBasicChatOwnerConflict) {
				coverage[id] = FolderPeerCoverage{BasicChatConflict: true}
				continue
			}
			if err != nil {
				return err
			}
			rows, err := readTargetCoverage(ctx, tx, archiveTarget{channel: id}, dates.Bounds(), version)
			if err != nil {
				return err
			}
			observations[id] = rows
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, id := range ids {
		if coverage[id].BasicChatConflict {
			continue
		}
		report, err := summarizeCoverage(ctx, CoverageOptions{ChannelID: id, CoverageScope: scope, Window: window},
			dates, observations[id])
		if err != nil {
			return nil, err
		}
		coverage[id] = FolderPeerCoverage{Days: report.Days}
	}
	return coverage, ctx.Err()
}

// RecordFolderComposition compares and remembers membership atomically, before
// the history reads. Partial observations retain evidence of earlier members.
func RecordFolderComposition(ctx context.Context, path string, scope FolderScope, observation FolderObservation,
	members []inventory.Key) (FolderCompositionChange, error) {
	change := FolderCompositionChange{
		NewlyObserved: []inventory.Key{}, Removed: []inventory.Key{}, NotObserved: []inventory.Key{},
	}
	err := importTransaction(ctx, path, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, folderCompositionSchema); err != nil {
			return err
		}
		var payload []byte
		err := tx.QueryRowContext(ctx, `
SELECT snapshot_json FROM folder_compositions WHERE account = ? AND owner_id = ? AND profile = ? AND folder_id = ?`,
			scope.Account, scope.OwnerID, scope.Profile, scope.FolderID).Scan(&payload)
		current := folderComposition{FolderObservation: observation, Members: members, Known: members}
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		default:
			var previous folderComposition
			if err := json.Unmarshal(payload, &previous); err != nil {
				return err
			}
			change.Previous = &previous.FolderObservation
			if current.ObservedAt.Before(previous.ObservedAt) {
				change.OlderSnapshot = true
				return nil
			}
			change.NewlyObserved = missingMembers(members, previous.Members)
			missing := missingMembers(previous.Known, members)
			if current.Complete {
				change.Removed = missing
			} else {
				change.NotObserved = missing
				current.Known = append(append([]inventory.Key{}, members...), missing...)
			}
		}
		payload, err = json.Marshal(current)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `
INSERT INTO folder_compositions (account, owner_id, profile, folder_id, snapshot_json)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (account, owner_id, profile, folder_id) DO UPDATE SET snapshot_json = excluded.snapshot_json
WHERE folder_compositions.snapshot_json <> excluded.snapshot_json`,
			scope.Account, scope.OwnerID, scope.Profile, scope.FolderID, string(payload))
		return err
	})
	return change, err
}

func missingMembers(members, observed []inventory.Key) []inventory.Key {
	present := make(map[inventory.Key]bool, len(observed))
	for _, key := range observed {
		present[key] = true
	}
	missing := []inventory.Key{}
	for _, key := range members {
		if !present[key] {
			missing = append(missing, key)
		}
	}
	return missing
}
