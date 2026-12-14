package inventorydb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
)

type FolderDifference struct {
	Profile string `json:"profile"`
	folderinventory.Difference
}

// DiffFolders reads both exact observations and their owner in one read-only
// transaction. Older schemas are read in place; missing history is not rebuilt.
func DiffFolders(ctx context.Context, path, profile string, from, to time.Time) (FolderDifference, error) {
	if err := validateTarget(path, profile); err != nil {
		return FolderDifference{}, err
	}
	if from.IsZero() || to.IsZero() {
		return FolderDifference{}, errors.New("folder diff requires both exact observation times")
	}
	result := FolderDifference{Profile: profile}
	err := readSnapshots(ctx, path, func(tx *sql.Tx, version int32) error {
		var owner string
		if err := readFolderOwner(ctx, tx, profile, &owner); err != nil {
			return err
		}
		if version == dialogSchemaVersion {
			return errors.New("legacy database has no folder snapshot rows; exact folder observations are unavailable")
		}
		table, rules := "folder_snapshots", "NULL"
		if version >= folderHistorySchemaVersion {
			table, rules = "folder_snapshot_history", "rules_version"
		}
		var snapshots [2]folderinventory.Snapshot
		var versions [2]*string
		for i, at := range []time.Time{from, to} {
			var payload []byte
			err := tx.QueryRowContext(ctx, "SELECT snapshot_json, "+rules+" FROM "+table+" WHERE profile = ? AND observed_key = ?",
				profile, at.UTC().Format(folderTimeLayout)).Scan(&payload, &versions[i])
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("profile %q has no folder snapshot at %s; exact selection never falls back (legacy databases retain at most one observation)", profile, at.UTC().Format(time.RFC3339Nano))
			}
			if err != nil {
				return err
			}
			if err := json.Unmarshal(payload, &snapshots[i]); err != nil {
				return err
			}
			if !snapshots[i].ObservedAt.Equal(at) {
				return errors.New("saved folder observation time disagrees with its exact selection key")
			}
		}
		var err error
		result.Difference, err = folderinventory.Diff(owner, snapshots[0], owner, snapshots[1])
		if err == nil {
			result.From.RulesVersion, result.To.RulesVersion = versions[0], versions[1]
		}
		return err
	})
	if err != nil {
		return FolderDifference{}, err
	}
	return result, nil
}
