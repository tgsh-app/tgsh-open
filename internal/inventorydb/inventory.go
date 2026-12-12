package inventorydb

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/tgsh-app/tgsh-open"
)

type ImportResult struct {
	Profile     string            `json:"profile"`
	Status      string            `json:"status"`
	Observation inventory.Summary `json:"observation"`
}

type View struct {
	Profile      string                    `json:"profile"`
	OwnerUserID  string                    `json:"owner_user_id"`
	LastAttempt  inventory.Summary         `json:"last_attempt"`
	LastComplete *inventory.Summary        `json:"last_complete"`
	Dialogs      []inventory.LocatedDialog `json:"dialogs"`
}

func Import(ctx context.Context, path, profile, bindOwner, snapshot string) (ImportResult, error) {
	if err := validateTarget(path, profile); err != nil {
		return ImportResult{}, err
	}
	if strings.TrimSpace(snapshot) == "" {
		return ImportResult{}, errors.New("db import requires one inventory file")
	}
	if bindOwner != "" && !inventory.ValidID(bindOwner) {
		return ImportResult{}, errors.New("--bind-owner must be a positive decimal inventory ID")
	}
	o, digest, err := inventory.ReadFileWithDigest(snapshot)
	if err != nil {
		return ImportResult{}, err
	}
	if bindOwner != "" && bindOwner != o.OwnerUserID {
		return ImportResult{}, fmt.Errorf("--bind-owner %s differs from inventory owner %s", bindOwner, o.OwnerUserID)
	}

	result := ImportResult{Profile: profile, Observation: o.Summary()}
	key := o.FinishedAtSortKey()
	err = writeInventory(ctx, path, bindOwner != "", func(tx *sql.Tx) error {
		if err := bindProfile(ctx, tx, profile, o.OwnerUserID, bindOwner != ""); err != nil {
			return err
		}
		var existing []byte
		err := tx.QueryRowContext(ctx, `
SELECT digest FROM observations WHERE profile = ? AND finished_key = ?`, profile, key).Scan(&existing)
		switch {
		case err == nil:
			if !bytes.Equal(existing, digest[:]) {
				return fmt.Errorf("conflicting inventory for profile %q at %s", profile, o.FinishedAt)
			}
			result.Status = "replay"
			return saveMembership(ctx, tx, profile, key, o)
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}

		summary, err := json.Marshal(result.Observation)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO observations (profile, finished_key, digest, complete, summary_json)
VALUES (?, ?, ?, ?, ?)`, profile, key, digest[:], result.Observation.Complete, string(summary)); err != nil {
			return err
		}
		if err := saveMembership(ctx, tx, profile, key, o); err != nil {
			return err
		}
		if !result.Observation.Complete {
			result.Status = "partial"
			return nil
		}
		var newer bool
		if err := tx.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM observations WHERE profile = ? AND complete = 1 AND finished_key > ?)`,
			profile, key).Scan(&newer); err != nil {
			return err
		}
		if newer {
			result.Status = "stale"
			return nil
		}
		result.Status = "published"
		return publish(ctx, tx, profile, key, o.Folders)
	})
	if err != nil {
		return ImportResult{}, fmt.Errorf("db import: %w", err)
	}
	return result, nil
}

func bindProfile(ctx context.Context, tx *sql.Tx, profile, owner string, confirmed bool) error {
	var boundOwner string
	err := tx.QueryRowContext(ctx, "SELECT owner_user_id FROM profiles WHERE profile = ?", profile).Scan(&boundOwner)
	switch {
	case err == nil:
		if boundOwner != owner {
			return fmt.Errorf("profile %q is bound to owner %s, inventory owner is %s", profile, boundOwner, owner)
		}
		return nil
	case !errors.Is(err, sql.ErrNoRows):
		return err
	case !confirmed:
		return fmt.Errorf("first import for profile %q requires --bind-owner ID", profile)
	}

	var boundProfile string
	err = tx.QueryRowContext(ctx, "SELECT profile FROM profiles WHERE owner_user_id = ?", owner).Scan(&boundProfile)
	if err == nil {
		return fmt.Errorf("owner %s is already bound to profile %q", owner, boundProfile)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO profiles (profile, owner_user_id) VALUES (?, ?)", profile, owner)
	return err
}

func publish(ctx context.Context, tx *sql.Tx, profile, key string, folders inventory.Folders) error {
	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO known_dialogs (profile, finished_key, peer_type, peer_id, folder, kind, title, username, unread, pinned, muted, forbidden)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (profile, peer_type, peer_id) DO UPDATE SET
    finished_key = excluded.finished_key, folder = excluded.folder, kind = excluded.kind,
    title = COALESCE(excluded.title, known_dialogs.title),
    username = COALESCE(excluded.username, known_dialogs.username),
    unread = COALESCE(excluded.unread, known_dialogs.unread),
    pinned = COALESCE(excluded.pinned, known_dialogs.pinned),
    muted = COALESCE(excluded.muted, known_dialogs.muted),
    forbidden = COALESCE(excluded.forbidden, known_dialogs.forbidden)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, folder := range []struct {
		name string
		rows []inventory.Dialog
	}{{"main", folders.Main.Dialogs}, {"archive", folders.Archive.Dialogs}} {
		for _, row := range folder.rows {
			if _, err := stmt.ExecContext(ctx, profile, key, row.PeerType, row.PeerID, folder.name, row.Kind,
				row.Title, row.Username, row.Unread, row.Pinned, row.Muted, row.Forbidden); err != nil {
				return err
			}
		}
	}
	return nil
}

func Show(ctx context.Context, path, profile string) (View, error) {
	if err := validateTarget(path, profile); err != nil {
		return View{}, err
	}
	view, err := show(ctx, path, profile)
	if err != nil {
		return View{}, fmt.Errorf("db show: %w", err)
	}
	return view, nil
}

func show(ctx context.Context, path, profile string) (View, error) {
	sqliteFiles.RLock()
	defer sqliteFiles.RUnlock()
	db, err := open(path, false)
	if err != nil {
		return View{}, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return View{}, err
	}
	defer tx.Rollback()
	if err := checkSchema(ctx, tx); err != nil {
		return View{}, err
	}

	view := View{Profile: profile}
	var lastAttempt, lastComplete []byte
	err = tx.QueryRowContext(ctx, `
SELECT owner_user_id,
       (SELECT summary_json FROM observations WHERE profile = p.profile ORDER BY finished_key DESC LIMIT 1),
       (SELECT summary_json FROM observations WHERE profile = p.profile AND complete = 1 ORDER BY finished_key DESC LIMIT 1)
FROM profiles AS p WHERE p.profile = ?`, profile).Scan(&view.OwnerUserID, &lastAttempt, &lastComplete)
	if errors.Is(err, sql.ErrNoRows) {
		return View{}, fmt.Errorf("unknown profile %q", profile)
	}
	if err != nil {
		return View{}, err
	}
	if lastAttempt == nil {
		return View{}, fmt.Errorf("profile %q has no dialog inventory snapshot; use db import to add one", profile)
	}
	if err := json.Unmarshal(lastAttempt, &view.LastAttempt); err != nil {
		return View{}, err
	}
	if lastComplete == nil {
		return view, nil
	}
	if err := json.Unmarshal(lastComplete, &view.LastComplete); err != nil {
		return View{}, err
	}

	rows, err := tx.QueryContext(ctx, `
SELECT folder, peer_type, peer_id, kind, title, username, unread, pinned, muted, forbidden
FROM dialogs WHERE profile = ? ORDER BY folder DESC, peer_type, length(peer_id), peer_id`, profile)
	if err != nil {
		return View{}, err
	}
	defer rows.Close()
	view.Dialogs = []inventory.LocatedDialog{}
	for rows.Next() {
		var row inventory.LocatedDialog
		if err := rows.Scan(&row.Folder, &row.PeerType, &row.PeerID, &row.Kind, &row.Title, &row.Username,
			&row.Unread, &row.Pinned, &row.Muted, &row.Forbidden); err != nil {
			return View{}, err
		}
		view.Dialogs = append(view.Dialogs, row)
	}
	return view, rows.Err()
}
