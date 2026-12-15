package inventorydb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
)

// Legacy single-snapshot schema, retained only for migration from version 2.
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

// SaveFolders appends an observation and binds a new profile in the
// same transaction. The caller supplies the owner verified by Telegram.
func SaveFolders(ctx context.Context, path, profile, owner string, snapshot folderinventory.Snapshot) (FolderView, error) {
	if err := validateTarget(path, profile); err != nil {
		return FolderView{}, err
	}
	if !inventory.ValidID(owner) || snapshot.ObservedAt.IsZero() {
		return FolderView{}, errors.New("folder snapshot requires a verified owner and observation time")
	}
	payload, err := marshalFolderSnapshot(owner, snapshot)
	if err != nil {
		return FolderView{}, err
	}
	key := snapshot.ObservedAt.UTC().Format(folderTimeLayout)
	err = writeInventory(ctx, path, true, func(tx *sql.Tx) error {
		if err := bindProfile(ctx, tx, profile, owner, true); err != nil {
			return err
		}
		var currentKey, currentPayload string
		err = tx.QueryRowContext(ctx, "SELECT observed_key, snapshot_json FROM folder_snapshot_history WHERE profile = ? ORDER BY observed_key DESC LIMIT 1", profile).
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
INSERT INTO folder_snapshot_history (profile, observed_key, snapshot_order, complete, rules_version, snapshot_json)
SELECT ?, ?, coalesce(max(snapshot_order), 0) + 1, ?, ?, ?
FROM folder_snapshot_history WHERE profile = ?`,
			profile, key, snapshot.Complete, folderRulesVersion, string(payload), profile)
		return err
	})
	if err != nil {
		return FolderView{}, fmt.Errorf("save folders: %w", err)
	}
	return FolderView{Profile: profile, OwnerUserID: owner, Snapshot: snapshot}, nil
}

// ShowFolders returns the latest accepted snapshot, including a partial one.
func ShowFolders(ctx context.Context, path, profile string) (FolderView, error) {
	return readFolderView(ctx, path, profile, "", time.Time{})
}

// ShowFoldersAt selects exactly one observation instant, without falling back.
func ShowFoldersAt(ctx context.Context, path, profile string, at time.Time) (FolderView, error) {
	if at.IsZero() {
		return FolderView{}, errors.New("folder observation time must be non-zero")
	}
	return readFolderView(ctx, path, profile, at.UTC().Format(folderTimeLayout), time.Time{})
}

// ShowCompleteFoldersBefore returns the last complete snapshot strictly before
// before. A zero cutoff selects the latest complete snapshot across all history.
func ShowCompleteFoldersBefore(ctx context.Context, path, profile string, before time.Time) (FolderView, error) {
	return readFolderView(ctx, path, profile, "complete", before)
}

func readFolderView(ctx context.Context, path, profile, selection string, before time.Time) (FolderView, error) {
	if err := validateTarget(path, profile); err != nil {
		return FolderView{}, err
	}
	var view FolderView
	err := readSnapshots(ctx, path, func(tx *sql.Tx, version int32) error {
		view.Profile = profile
		if err := readFolderOwner(ctx, tx, profile, &view.OwnerUserID); err != nil {
			return err
		}
		missing := fmt.Errorf("profile %q has no folder snapshot; use folders collect to add one", profile)
		if selection != "" {
			missing = fmt.Errorf("profile %q has no folder snapshot matching the requested observation", profile)
		}
		if version == dialogSchemaVersion {
			return missing
		}
		table := "folder_snapshots"
		if version >= folderHistorySchemaVersion {
			table = "folder_snapshot_history"
		}
		query := "SELECT observed_key, snapshot_json FROM " + table + " WHERE profile = ?"
		args := []any{profile}
		if selection != "" && selection != "complete" {
			query += " AND observed_key = ?"
			args = append(args, selection)
		}
		if selection == "complete" && version >= folderHistorySchemaVersion {
			query += " AND complete = 1"
		}
		if !before.IsZero() {
			query += " AND observed_key < ?"
			args = append(args, before.UTC().Format(folderTimeLayout))
		}
		query += " ORDER BY observed_key DESC LIMIT 1"
		var payload []byte
		var observedKey string
		if err := tx.QueryRowContext(ctx, query, args...).Scan(&observedKey, &payload); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return missing
			}
			return err
		}
		snapshot, err := unmarshalFolderSnapshot(payload, view.OwnerUserID, observedKey)
		if err != nil {
			return err
		}
		view.Snapshot = snapshot
		if selection == "complete" && !view.Complete {
			return missing
		}
		return nil
	})
	if err != nil {
		return FolderView{}, err
	}
	return view, nil
}

func readFolderOwner(ctx context.Context, tx *sql.Tx, profile string, owner *string) error {
	err := tx.QueryRowContext(ctx, "SELECT owner_user_id FROM profiles WHERE profile = ?", profile).Scan(owner)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("unknown profile %q", profile)
	}
	return err
}
