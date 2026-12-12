package inventorydb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/tgsh-app/tgsh-open"
)

type Snapshot struct {
	Profile             string `json:"profile"`
	Source              string `json:"source"`
	MembershipAvailable bool   `json:"membership_available"`
	inventory.Summary
}

type SnapshotSelector struct {
	Profile    string
	FinishedAt string // Empty selects the latest complete snapshot.
}

type ProfileComparison struct {
	First           Snapshot        `json:"first"`
	Second          Snapshot        `json:"second"`
	Common          []inventory.Key `json:"common"`
	OnlyFirst       []inventory.Key `json:"only_first"`
	OnlySecond      []inventory.Key `json:"only_second"`
	UnknownInFirst  []inventory.Key `json:"unknown_in_first"`
	UnknownInSecond []inventory.Key `json:"unknown_in_second"`
}

type Move struct {
	inventory.Key
	FromFolder string `json:"from_folder"`
	ToFolder   string `json:"to_folder"`
}

type SnapshotDiff struct {
	From    Snapshot        `json:"from"`
	To      Snapshot        `json:"to"`
	Added   []inventory.Key `json:"added"`
	Removed []inventory.Key `json:"removed"`
	Moved   []Move          `json:"moved"`
}

// ListSnapshots returns a profile's observations in descending finish order.
func ListSnapshots(ctx context.Context, path, profile string) ([]Snapshot, error) {
	if err := validateTarget(path, profile); err != nil {
		return nil, err
	}
	snapshots := []Snapshot{}
	err := readSnapshots(ctx, path, func(tx *sql.Tx, version int32) error {
		var exists bool
		err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM profiles WHERE profile = ?)", profile).Scan(&exists)
		if err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("unknown profile %q", profile)
		}
		rows, err := tx.QueryContext(ctx, snapshotQuery(version)+" ORDER BY o.finished_key DESC", profile)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			snapshot, err := scanSnapshot(rows, profile)
			if err != nil {
				return err
			}
			snapshots = append(snapshots, snapshot.Snapshot)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("db snapshots: %w", err)
	}
	return snapshots, nil
}

// CompareProfiles compares observed typed peers from two different profiles.
func CompareProfiles(ctx context.Context, path string, first, second SnapshotSelector) (ProfileComparison, error) {
	if strings.TrimSpace(path) == "" || strings.TrimSpace(first.Profile) == "" || strings.TrimSpace(second.Profile) == "" {
		return ProfileComparison{}, errors.New("--db, --first and --second require non-empty values")
	}
	if first.Profile == second.Profile {
		return ProfileComparison{}, errors.New("db compare requires different profiles; use db diff for one profile")
	}
	a, b, err := readPair(ctx, path, first, second, false)
	if err != nil {
		return ProfileComparison{}, fmt.Errorf("db compare: %w", err)
	}
	common, onlyFirst, onlySecond := inventory.PartitionKeys(a.members, b.members)
	result := ProfileComparison{
		First: a.Snapshot, Second: b.Snapshot, Common: common,
		OnlyFirst: onlyFirst, OnlySecond: onlySecond,
		UnknownInFirst: []inventory.Key{}, UnknownInSecond: []inventory.Key{},
	}
	if !a.Complete {
		result.UnknownInFirst, result.OnlySecond = onlySecond, []inventory.Key{}
	}
	if !b.Complete {
		result.UnknownInSecond, result.OnlyFirst = onlyFirst, []inventory.Key{}
	}
	return result, nil
}

// DiffSnapshots reports placement changes between two complete snapshots of one profile.
func DiffSnapshots(ctx context.Context, path, profile, from, to string) (SnapshotDiff, error) {
	if err := validateTarget(path, profile); err != nil {
		return SnapshotDiff{}, err
	}
	if strings.TrimSpace(from) == "" || strings.TrimSpace(to) == "" {
		return SnapshotDiff{}, errors.New("--from and --to require finished_at values from db snapshots")
	}
	first := SnapshotSelector{Profile: profile, FinishedAt: from}
	second := SnapshotSelector{Profile: profile, FinishedAt: to}
	a, b, err := readPair(ctx, path, first, second, true)
	if err != nil {
		return SnapshotDiff{}, fmt.Errorf("db diff: %w", err)
	}
	common, removed, added := inventory.PartitionKeys(a.members, b.members)
	result := SnapshotDiff{From: a.Snapshot, To: b.Snapshot, Added: added, Removed: removed, Moved: []Move{}}
	for _, key := range common {
		if a.members[key] != b.members[key] {
			result.Moved = append(result.Moved, Move{Key: key, FromFolder: a.members[key], ToFolder: b.members[key]})
		}
	}
	return result, nil
}

type storedSnapshot struct {
	Snapshot
	key     string
	members map[inventory.Key]string
}

func readSnapshots(ctx context.Context, path string, read func(*sql.Tx, int32) error) error {
	sqliteFiles.RLock()
	defer sqliteFiles.RUnlock()
	db, err := open(path, false)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	version, err := readSchemaVersion(ctx, tx)
	if err != nil {
		return err
	}
	return read(tx, version)
}

func snapshotQuery(version int32) string {
	source := "o.membership_source"
	if version < schemaVersion {
		source = "CASE WHEN " + legacyCurrent + " THEN '" + legacySource + "' END"
	}
	return "SELECT o.finished_key, o.summary_json, " + source + " FROM observations AS o WHERE o.profile = ?"
}

func scanSnapshot(row interface{ Scan(...any) error }, profile string) (storedSnapshot, error) {
	snapshot := storedSnapshot{Snapshot: Snapshot{Profile: profile, Source: legacySource}}
	var summary []byte
	var source sql.NullString
	if err := row.Scan(&snapshot.key, &summary, &source); err != nil {
		return storedSnapshot{}, err
	}
	if err := json.Unmarshal(summary, &snapshot.Summary); err != nil {
		return storedSnapshot{}, err
	}
	if source.Valid {
		snapshot.Source = source.String
		snapshot.MembershipAvailable = true
	}
	return snapshot, nil
}

func readPair(ctx context.Context, path string, first, second SnapshotSelector, requireConfirmedDiff bool) (a, b storedSnapshot, err error) {
	err = readSnapshots(ctx, path, func(tx *sql.Tx, version int32) error {
		var err error
		a, err = selectSnapshot(ctx, tx, version, first)
		if err != nil {
			return err
		}
		b, err = selectSnapshot(ctx, tx, version, second)
		if err != nil {
			return err
		}
		if requireConfirmedDiff {
			if !a.Complete || !b.Complete {
				return errors.New("both snapshots must be complete")
			}
			if a.key >= b.key {
				return errors.New("--from must finish before --to")
			}
		}
		if err := a.loadMembership(ctx, tx, version); err != nil {
			return err
		}
		return b.loadMembership(ctx, tx, version)
	})
	return a, b, err
}

func selectSnapshot(ctx context.Context, tx *sql.Tx, version int32, selector SnapshotSelector) (storedSnapshot, error) {
	query := snapshotQuery(version)
	args := []any{selector.Profile}
	if selector.FinishedAt == "" {
		query += " AND o.complete = 1 ORDER BY o.finished_key DESC LIMIT 1"
	} else {
		query += " AND json_extract(o.summary_json, '$.finished_at') = ?"
		args = append(args, selector.FinishedAt)
	}
	snapshot, err := scanSnapshot(tx.QueryRowContext(ctx, query, args...), selector.Profile)
	if errors.Is(err, sql.ErrNoRows) {
		if selector.FinishedAt == "" {
			return storedSnapshot{}, fmt.Errorf("profile %q has no complete snapshot; see db snapshots", selector.Profile)
		}
		return storedSnapshot{}, fmt.Errorf("profile %q has no snapshot with finished_at %q; see db snapshots",
			selector.Profile, selector.FinishedAt)
	}
	return snapshot, err
}

func (snapshot *storedSnapshot) loadMembership(ctx context.Context, tx *sql.Tx, version int32) error {
	if !snapshot.MembershipAvailable {
		return fmt.Errorf("profile %q snapshot at %s has only a summary; reimport the original file",
			snapshot.Profile, snapshot.FinishedAt)
	}
	table := "observation_dialogs"
	if version < schemaVersion {
		table = "dialogs"
	}
	rows, err := tx.QueryContext(ctx, "SELECT peer_type, peer_id, folder FROM "+table+" WHERE profile = ? AND finished_key = ?",
		snapshot.Profile, snapshot.key)
	if err != nil {
		return err
	}
	defer rows.Close()
	snapshot.members = make(map[inventory.Key]string)
	for rows.Next() {
		var key inventory.Key
		var folder string
		if err := rows.Scan(&key.PeerType, &key.PeerID, &folder); err != nil {
			return err
		}
		// Partial observations can report a peer in both folders. They are used
		// for peer presence only, and the summary retains placement conflicts.
		snapshot.members[key] = folder
	}
	return rows.Err()
}
