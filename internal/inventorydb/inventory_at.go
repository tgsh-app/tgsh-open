package inventorydb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tgsh-app/tgsh-open"
)

// InventoryAtSelector selects one owner's observations. Empty AsOf uses the
// generation time. Empty At selects the last complete observation within AsOf,
// falling back to the last attempt only when no complete observation exists.
// At is an exact finish instant and never falls back to another observation.
type InventoryAtSelector struct {
	Profile string
	AsOf    string
	At      string
}

// InventoryAtView is the inventory-only projection of account-overview v1.
// Folders is always null; this reader does not evaluate custom folders.
type InventoryAtView struct {
	Format      string           `json:"format"`
	Version     int              `json:"version"`
	Source      string           `json:"source"`
	OwnerUserID string           `json:"owner_user_id"`
	AsOf        string           `json:"as_of"`
	GeneratedAt string           `json:"generated_at"`
	Truncated   bool             `json:"truncated"`
	Inventory   InventoryAtBlock `json:"inventory"`
	Folders     *struct{}        `json:"folders"`
}

type InventoryAtBlock struct {
	Selected     InventoryAtObservation  `json:"selected"`
	LastAttempt  InventoryAtObservation  `json:"last_attempt"`
	LastComplete *InventoryAtObservation `json:"last_complete"`
	Dialogs      []InventoryAtDialog     `json:"dialogs"`
}

type InventoryAtObservation struct {
	StartedAt  string               `json:"started_at"`
	FinishedAt string               `json:"finished_at"`
	Complete   bool                 `json:"complete"`
	Placement  InventoryAtPlacement `json:"placement"`
}

type InventoryAtPlacement struct {
	Main    InventoryAtScan `json:"main"`
	Archive InventoryAtScan `json:"archive"`
}

type InventoryAtScan struct {
	Status string  `json:"status"`
	Reason *string `json:"reason"`
}

type InventoryAtDialog struct {
	Key   inventory.Key `json:"key"`
	Lists []string      `json:"lists"`
	Kind  *string       `json:"kind"`
}

// ErrNoInventoryAt distinguishes unavailable observations from a confirmed
// complete empty inventory. No overview document is emitted in this case.
var ErrNoInventoryAt = errors.New("no inventory data at or before the cutoff")

// InventoryAt reads one side directly in a single read-only transaction. It
// neither migrates old schemas nor consults Telegram or the current Show view.
func InventoryAt(ctx context.Context, path string, selector InventoryAtSelector) (InventoryAtView, error) {
	if err := validateTarget(path, selector.Profile); err != nil {
		return InventoryAtView{}, err
	}
	generatedAt := time.Now().UTC()
	var result InventoryAtView
	err := readSnapshots(ctx, path, func(tx *sql.Tx, version int32) error {
		var err error
		result, err = readInventoryAt(ctx, tx, version, selector, generatedAt)
		return err
	})
	if err != nil {
		return InventoryAtView{}, fmt.Errorf("db show inventory slice: %w", err)
	}
	return result, nil
}

// ReadInventoryAtTx permits a later overview reader to share its SQLite read
// transaction and generation time with other blocks. The caller owns tx and
// must open its database read-only. This function performs SELECTs only.
func ReadInventoryAtTx(ctx context.Context, tx *sql.Tx, selector InventoryAtSelector, generatedAt time.Time) (InventoryAtView, error) {
	version, err := readSchemaVersion(ctx, tx)
	if err != nil {
		return InventoryAtView{}, err
	}
	return readInventoryAt(ctx, tx, version, selector, generatedAt)
}

func readInventoryAt(ctx context.Context, tx *sql.Tx, version int32, selector InventoryAtSelector, generatedAt time.Time) (InventoryAtView, error) {
	result := InventoryAtView{Format: "account-overview", Version: 1, Source: legacySource,
		GeneratedAt: generatedAt.UTC().Format(time.RFC3339Nano), AsOf: selector.AsOf}
	if strings.TrimSpace(selector.Profile) == "" {
		return InventoryAtView{}, errors.New("--profile requires a non-empty value")
	}
	if result.AsOf == "" {
		result.AsOf = result.GeneratedAt
	}
	cutoff, err := inventoryAtTimeKey(result.AsOf)
	if err != nil {
		return InventoryAtView{}, fmt.Errorf("--as-of: %w", err)
	}
	generatedKey, err := inventoryAtTimeKey(result.GeneratedAt)
	if err != nil || cutoff > generatedKey {
		return InventoryAtView{}, errors.New("--as-of must not be later than generated_at")
	}
	var exact string
	if selector.At != "" {
		exact, err = inventoryAtTimeKey(selector.At)
		if err != nil {
			return InventoryAtView{}, fmt.Errorf("--at: %w", err)
		}
		if exact > cutoff {
			return InventoryAtView{}, errors.New("--at must not be later than --as-of")
		}
	}
	if err := tx.QueryRowContext(ctx, "SELECT owner_user_id FROM profiles WHERE profile = ?", selector.Profile).
		Scan(&result.OwnerUserID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return InventoryAtView{}, errors.New("unknown inventory profile")
		}
		return InventoryAtView{}, err
	}
	if !inventory.ValidID(result.OwnerUserID) {
		return InventoryAtView{}, errors.New("invalid inventory owner")
	}
	rows, err := tx.QueryContext(ctx, snapshotQuery(version)+" AND o.finished_key <= ? ORDER BY o.finished_key DESC", selector.Profile, cutoff)
	if err != nil {
		return InventoryAtView{}, err
	}
	var selected storedSnapshot
	err = func() error {
		defer rows.Close()
		for rows.Next() {
			snapshot, err := scanSnapshot(rows, selector.Profile)
			if err != nil {
				return err
			}
			meta, err := inventoryAtObservation(snapshot, result.OwnerUserID)
			if err != nil {
				return err
			}
			if result.Inventory.LastAttempt.FinishedAt == "" {
				result.Inventory.LastAttempt = meta
				if exact == "" {
					selected = snapshot
				}
			}
			if meta.Complete && result.Inventory.LastComplete == nil {
				result.Inventory.LastComplete = &meta
				if exact == "" {
					selected = snapshot
				}
			}
			if exact != "" && snapshot.key == exact {
				selected = snapshot
			}
		}
		return rows.Err()
	}()
	if err != nil {
		return InventoryAtView{}, err
	}
	if result.Inventory.LastAttempt.FinishedAt == "" {
		return InventoryAtView{}, ErrNoInventoryAt
	}
	if selected.key == "" {
		return InventoryAtView{}, errors.New("no snapshot at --at; use a finished_at value from db snapshots")
	}
	result.Inventory.Selected, err = inventoryAtObservation(selected, result.OwnerUserID)
	if err != nil {
		return InventoryAtView{}, err
	}
	if selected.MembershipAvailable {
		result.Inventory.Dialogs, err = readInventoryAtDialogs(ctx, tx, version, selected)
	}
	if err != nil {
		return InventoryAtView{}, err
	}
	return result, nil
}

// Keep every decimal digit: time.Parse alone silently truncates fractions after
// nanoseconds. UTC lexical keys preserve the contract's full instant precision.
func inventoryAtTimeKey(value string) (string, error) {
	invalid := errors.New("expected an RFC 3339 UTC timestamp ending in Z")
	if len(value) < 20 || !strings.HasSuffix(value, "Z") {
		return "", invalid
	}
	instant, err := time.Parse(time.RFC3339Nano, value)
	if err != nil || instant.Format("2006-01-02T15:04:05") != value[:19] {
		return "", invalid
	}
	fraction := value[19 : len(value)-1]
	if fraction != "" {
		if len(fraction) < 2 || fraction[0] != '.' {
			return "", invalid
		}
		for _, c := range fraction[1:] {
			if c < '0' || c > '9' {
				return "", invalid
			}
		}
	}
	return value[:19] + strings.TrimRight(fraction, "0."), nil
}

func inventoryAtObservation(s storedSnapshot, owner string) (InventoryAtObservation, error) {
	start, errStart := inventoryAtTimeKey(s.StartedAt)
	finish, errFinish := inventoryAtTimeKey(s.FinishedAt)
	if errStart != nil || errFinish != nil || start > finish || finish != s.key ||
		s.OwnerUserID != owner || s.Source != legacySource || !summaryFolder(s.Main) || !summaryFolder(s.Archive) ||
		s.Main.Count < 0 || s.Archive.Count < 0 ||
		(s.Main.Reason == inventory.NotStarted && s.Main.Count != 0) ||
		(s.Archive.Reason == inventory.NotStarted && s.Archive.Count != 0) ||
		s.Complete != (s.Main.Status == inventory.Complete && s.Archive.Status == inventory.Complete && len(s.PlacementConflicts) == 0) {
		return InventoryAtObservation{}, errors.New("invalid inventory observation")
	}
	conflicts := make(map[inventory.Key]bool)
	for _, key := range s.PlacementConflicts {
		if !inventory.ValidID(key.PeerID) || !summaryPeerType(key.PeerType) || conflicts[key] {
			return InventoryAtObservation{}, errors.New("invalid inventory placement conflict")
		}
		conflicts[key] = true
	}
	main, archive := s.Main, s.Archive
	if len(conflicts) != 0 {
		// The input summary stores conflicts separately. The overview contract
		// represents them with inconsistent on at least one partial list.
		if archive.Status == inventory.Partial {
			archive.Reason = inventory.Inconsistent
		} else if main.Status == inventory.Partial {
			main.Reason = inventory.Inconsistent
		} else {
			return InventoryAtObservation{}, errors.New("complete lists have conflicting placements")
		}
	}
	project := func(f inventory.FolderSummary) InventoryAtScan {
		r := InventoryAtScan{Status: f.Status}
		if f.Reason != "" {
			r.Reason = &f.Reason
		}
		return r
	}
	return InventoryAtObservation{StartedAt: s.StartedAt, FinishedAt: s.FinishedAt, Complete: s.Complete,
		Placement: InventoryAtPlacement{Main: project(main), Archive: project(archive)}}, nil
}

func readInventoryAtDialogs(ctx context.Context, tx *sql.Tx, version int32, s storedSnapshot) ([]InventoryAtDialog, error) {
	table := "observation_dialogs"
	if version < schemaVersion {
		table = "dialogs"
	}
	rows, err := tx.QueryContext(ctx, "SELECT peer_type, peer_id, folder FROM "+table+" WHERE profile = ? AND finished_key = ?", s.Profile, s.key)
	if err != nil {
		return nil, err
	}
	placements := make(map[inventory.Key]map[string]bool)
	counts := map[string]int{}
	err = func() error {
		defer rows.Close()
		for rows.Next() {
			var key inventory.Key
			var list string
			if err := rows.Scan(&key.PeerType, &key.PeerID, &list); err != nil {
				return err
			}
			if !inventory.ValidID(key.PeerID) || !summaryPeerType(key.PeerType) || (list != "main" && list != "archive") {
				return errors.New("invalid inventory key or placement")
			}
			if placements[key] == nil {
				placements[key] = make(map[string]bool)
			}
			if placements[key][list] {
				return errors.New("duplicate inventory placement")
			}
			placements[key][list] = true
			counts[list]++
		}
		return rows.Err()
	}()
	if err != nil {
		return nil, err
	}
	if counts["main"] != s.Main.Count || counts["archive"] != s.Archive.Count {
		return nil, errors.New("inventory membership differs from observation counts")
	}
	conflicts := make(map[inventory.Key]bool)
	for _, key := range s.PlacementConflicts {
		conflicts[key] = true
	}
	keys := make(map[inventory.Key]string, len(placements))
	for key, lists := range placements {
		if (len(lists) == 2) != conflicts[key] {
			return nil, errors.New("inventory membership differs from placement conflicts")
		}
		delete(conflicts, key)
		keys[key] = ""
	}
	if len(conflicts) != 0 {
		return nil, errors.New("inventory placement conflict has no retained key")
	}
	// kind is mandatory in a complete input and publish replaces it. Optional
	// attributes such as forbidden have no retained provenance.
	// A matching known_dialogs row may retain a historical kind; later rows
	// must never supply it. Partial observations never publish their details.
	kinds := make(map[inventory.Key]string)
	if s.Complete {
		rows, err := tx.QueryContext(ctx, "SELECT peer_type, peer_id, kind FROM known_dialogs WHERE profile = ? AND finished_key = ?", s.Profile, s.key)
		if err != nil {
			return nil, err
		}
		err = func() error {
			defer rows.Close()
			for rows.Next() {
				var key inventory.Key
				var kind string
				if err := rows.Scan(&key.PeerType, &key.PeerID, &kind); err != nil {
					return err
				}
				if _, present := placements[key]; !present || !summaryKind(key.PeerType, kind) {
					return errors.New("invalid inventory kind evidence")
				}
				kinds[key] = kind
			}
			return rows.Err()
		}()
		if err != nil {
			return nil, err
		}
	}
	_, ordered, _ := inventory.PartitionKeys(keys, map[inventory.Key]string{})
	result := make([]InventoryAtDialog, 0, len(ordered))
	for _, key := range ordered {
		entry := InventoryAtDialog{Key: key, Lists: []string{}}
		for _, list := range []string{"main", "archive"} {
			if placements[key][list] {
				entry.Lists = append(entry.Lists, list)
			}
		}
		if kind, ok := kinds[key]; ok {
			entry.Kind = &kind
		}
		result = append(result, entry)
	}
	return result, nil
}
