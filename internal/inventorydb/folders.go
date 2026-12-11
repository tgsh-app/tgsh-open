package inventorydb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
)

const folderSchema = `
CREATE TABLE folder_snapshots (
    profile TEXT PRIMARY KEY NOT NULL REFERENCES profiles(profile),
    observed_key TEXT NOT NULL,
    snapshot_json TEXT NOT NULL
) STRICT;
`

type FolderView struct {
	Profile     string `json:"profile"`
	OwnerUserID string `json:"owner_user_id"`
	folderinventory.Snapshot
}

// FolderOwner checks the local target before collection. An empty owner means
// the explicit profile can be bound on the first successful save.
func FolderOwner(ctx context.Context, path, profile string) (string, error) {
	if err := validateTarget(path, profile); err != nil {
		return "", err
	}
	sqliteFiles.RLock()
	defer sqliteFiles.RUnlock()
	db, err := open(path, false)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer db.Close()
	if err := checkSchema(ctx, db); err != nil {
		return "", err
	}
	var owner string
	err = db.QueryRowContext(ctx, "SELECT owner_user_id FROM profiles WHERE profile = ?", profile).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return owner, err
}

// SaveFolders publishes the latest observation and binds a new profile in the
// same transaction. The caller supplies the owner verified by Telegram.
func SaveFolders(ctx context.Context, path, profile, owner string, snapshot folderinventory.Snapshot) (FolderView, error) {
	if err := validateTarget(path, profile); err != nil {
		return FolderView{}, err
	}
	if !inventory.ValidID(owner) || snapshot.ObservedAt.IsZero() {
		return FolderView{}, errors.New("folder snapshot requires a verified owner and observation time")
	}
	payload, err := json.Marshal(snapshot)
	if err != nil {
		return FolderView{}, err
	}
	key := snapshot.ObservedAt.UTC().Format("2006-01-02T15:04:05.000000000Z")
	err = writeInventory(ctx, path, true, func(tx *sql.Tx) error {
		if err := bindProfile(ctx, tx, profile, owner, true); err != nil {
			return err
		}
		version, err := readSchemaVersion(ctx, tx)
		if err != nil {
			return err
		}
		if version == dialogSchemaVersion {
			migration := folderSchema + fmt.Sprintf("PRAGMA user_version = %d;", schemaVersion)
			if _, err := tx.ExecContext(ctx, migration); err != nil {
				return err
			}
		}
		var currentKey, currentPayload string
		err = tx.QueryRowContext(ctx, "SELECT observed_key, snapshot_json FROM folder_snapshots WHERE profile = ?", profile).
			Scan(&currentKey, &currentPayload)
		switch {
		case err != nil && !errors.Is(err, sql.ErrNoRows):
			return err
		case currentKey > key:
			return fmt.Errorf("profile %q already has a newer folder observation", profile)
		case currentKey == key:
			if currentPayload != string(payload) {
				return fmt.Errorf("conflicting folder observation for profile %q at %s", profile, key)
			}
			return nil
		}
		_, err = tx.ExecContext(ctx, `
INSERT INTO folder_snapshots (profile, observed_key, snapshot_json)
VALUES (?, ?, ?)
ON CONFLICT (profile) DO UPDATE SET observed_key = excluded.observed_key, snapshot_json = excluded.snapshot_json`,
			profile, key, string(payload))
		return err
	})
	if err != nil {
		return FolderView{}, fmt.Errorf("save folders: %w", err)
	}
	return FolderView{Profile: profile, OwnerUserID: owner, Snapshot: snapshot}, nil
}

func ShowFolders(ctx context.Context, path, profile string) (FolderView, error) {
	if err := validateTarget(path, profile); err != nil {
		return FolderView{}, err
	}
	sqliteFiles.RLock()
	defer sqliteFiles.RUnlock()
	db, err := open(path, false)
	if err != nil {
		return FolderView{}, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return FolderView{}, err
	}
	defer tx.Rollback()
	version, err := readSchemaVersion(ctx, tx)
	if err != nil {
		return FolderView{}, err
	}
	view := FolderView{Profile: profile}
	err = tx.QueryRowContext(ctx, "SELECT owner_user_id FROM profiles WHERE profile = ?", profile).Scan(&view.OwnerUserID)
	if errors.Is(err, sql.ErrNoRows) {
		return FolderView{}, fmt.Errorf("unknown profile %q", profile)
	}
	if err != nil {
		return FolderView{}, err
	}
	missing := fmt.Errorf("profile %q has no folder snapshot; use folders collect to add one", profile)
	if version == dialogSchemaVersion {
		return FolderView{}, missing
	}
	var payload []byte
	err = tx.QueryRowContext(ctx, "SELECT snapshot_json FROM folder_snapshots WHERE profile = ?", profile).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return FolderView{}, missing
	}
	if err != nil {
		return FolderView{}, err
	}
	if err := json.Unmarshal(payload, &view.Snapshot); err != nil {
		return FolderView{}, err
	}
	return view, nil
}
