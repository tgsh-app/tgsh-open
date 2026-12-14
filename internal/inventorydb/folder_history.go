package inventorydb

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
)

const folderTimeLayout = "2006-01-02T15:04:05.000000000Z"

// Identifies the evaluation semantics used for newly saved folder observations.
// Legacy records have no recorded evaluator version and keep NULL instead.
const folderRulesVersion = "folder-rules-v1"

const folderHistorySchema = `
CREATE TABLE folder_snapshot_history (
    profile TEXT NOT NULL REFERENCES profiles(profile),
    observed_key TEXT NOT NULL,
    snapshot_order INTEGER NOT NULL CHECK (snapshot_order > 0),
    complete INTEGER NOT NULL CHECK (complete IN (0, 1)),
    rules_version TEXT,
    snapshot_json TEXT NOT NULL,
    PRIMARY KEY (profile, observed_key),
    UNIQUE (profile, snapshot_order)
) STRICT;

CREATE INDEX folder_history_complete ON folder_snapshot_history(profile, observed_key) WHERE complete = 1;
`

func migrateFolderHistory(ctx context.Context, tx *sql.Tx) error {
	version, err := readSchemaVersion(ctx, tx)
	if err != nil || version >= folderHistorySchemaVersion {
		return err
	}
	// Copy the original JSON verbatim. It is the only retained observation;
	// neither old rules versions nor observations before it can be reconstructed.
	_, err = tx.ExecContext(ctx, folderHistorySchema+`
INSERT INTO folder_snapshot_history (profile, observed_key, snapshot_order, complete, rules_version, snapshot_json)
SELECT profile, observed_key, 1, json_extract(snapshot_json, '$.complete'), NULL, snapshot_json
FROM folder_snapshots;
DROP TABLE folder_snapshots;
`+fmt.Sprintf("PRAGMA user_version = %d;", folderHistorySchemaVersion))
	return err
}

type FolderSnapshotInfo struct {
	ObservedAt   time.Time `json:"observed_at"`
	Order        int64     `json:"order"`
	Complete     bool      `json:"complete"`
	RulesVersion *string   `json:"rules_version"`
}

type FolderSnapshots struct {
	Profile     string               `json:"profile"`
	OwnerUserID string               `json:"owner_user_id"`
	Snapshots   []FolderSnapshotInfo `json:"snapshots"`
}

// ListFolderSnapshots reads history in acceptance order without migrating.
// An existing profile without observations has an empty list, not an empty snapshot.
func ListFolderSnapshots(ctx context.Context, path, profile string) (FolderSnapshots, error) {
	if err := validateTarget(path, profile); err != nil {
		return FolderSnapshots{}, err
	}
	result := FolderSnapshots{Profile: profile, Snapshots: []FolderSnapshotInfo{}}
	err := readSnapshots(ctx, path, func(tx *sql.Tx, version int32) error {
		if err := readFolderOwner(ctx, tx, profile, &result.OwnerUserID); err != nil {
			return err
		}
		if version == dialogSchemaVersion {
			return nil
		}
		query := "SELECT snapshot_json, 1, NULL FROM folder_snapshots WHERE profile = ?"
		if version >= folderHistorySchemaVersion {
			query = "SELECT snapshot_json, snapshot_order, rules_version FROM folder_snapshot_history WHERE profile = ? ORDER BY snapshot_order"
		}
		rows, err := tx.QueryContext(ctx, query, profile)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var payload []byte
			var info FolderSnapshotInfo
			if err := rows.Scan(&payload, &info.Order, &info.RulesVersion); err != nil {
				return err
			}
			var snapshot folderinventory.Snapshot
			if err := json.Unmarshal(payload, &snapshot); err != nil {
				return err
			}
			info.ObservedAt, info.Complete = snapshot.ObservedAt, snapshot.Complete
			result.Snapshots = append(result.Snapshots, info)
		}
		return rows.Err()
	})
	if err != nil {
		return FolderSnapshots{}, err
	}
	return result, nil
}
