package inventorydb

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/tgsh-app/tgsh-open"
)

// Inventory v1 required this source even when the database stored only a summary.
const legacySource = "gotd"

const legacyCurrent = `o.complete = 1 AND o.finished_key = (
    SELECT max(finished_key) FROM observations WHERE profile = o.profile AND complete = 1
)`

// A populated membership_source marks a retained membership, including an empty one.
const membershipSchema = `
ALTER TABLE observations ADD COLUMN membership_source TEXT;

CREATE TABLE observation_dialogs (
    profile TEXT NOT NULL,
    finished_key TEXT NOT NULL,
    folder TEXT NOT NULL CHECK (folder IN ('main', 'archive')),
    peer_type TEXT NOT NULL,
    peer_id TEXT NOT NULL,
    PRIMARY KEY (profile, finished_key, folder, peer_type, peer_id),
    FOREIGN KEY (profile, finished_key) REFERENCES observations(profile, finished_key)
) STRICT;
`

func migrateMembership(ctx context.Context, tx *sql.Tx) error {
	version, err := readSchemaVersion(ctx, tx)
	if err != nil || version == schemaVersion {
		return err
	}
	if version < folderSchemaVersion {
		if _, err := tx.ExecContext(ctx, folderSchema); err != nil {
			return err
		}
	}
	// The legacy dialogs view has exactly the latest complete membership per profile.
	// Older rows in known_dialogs may have been overwritten by later observations.
	_, err = tx.ExecContext(ctx, membershipSchema+`
UPDATE observations AS o SET membership_source = '`+legacySource+`' WHERE `+legacyCurrent+`;
INSERT INTO observation_dialogs (profile, finished_key, folder, peer_type, peer_id)
SELECT profile, finished_key, folder, peer_type, peer_id FROM dialogs;
`+fmt.Sprintf("PRAGMA user_version = %d;", schemaVersion))
	return err
}

func saveMembership(ctx context.Context, tx *sql.Tx, profile, key string, o *inventory.Observation) error {
	result, err := tx.ExecContext(ctx, `
UPDATE observations SET membership_source = ?
WHERE profile = ? AND finished_key = ? AND membership_source IS NULL`, o.Source, profile, key)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil || changed == 0 {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO observation_dialogs (profile, finished_key, folder, peer_type, peer_id)
VALUES (?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, folder := range []struct {
		name string
		rows []inventory.Dialog
	}{{"main", o.Folders.Main.Dialogs}, {"archive", o.Folders.Archive.Dialogs}} {
		for _, row := range folder.rows {
			if _, err := stmt.ExecContext(ctx, profile, key, folder.name, row.PeerType, row.PeerID); err != nil {
				return err
			}
		}
	}
	return nil
}
