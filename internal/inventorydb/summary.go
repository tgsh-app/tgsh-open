package inventorydb

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/tgsh-app/tgsh-open"
)

// ComparisonSummary is a projection of local observations, never a membership check.
type ComparisonSummary struct {
	Format    string        `json:"format"`
	Version   int           `json:"version"`
	First     SummarySide   `json:"first"`
	Second    SummarySide   `json:"second"`
	SameOwner bool          `json:"same_owner"`
	Peers     []SummaryPeer `json:"peers"`
}

type SummaryFolder struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

type SummaryObservation struct {
	StartedAt           string        `json:"started_at"`
	FinishedAt          string        `json:"finished_at"`
	Complete            bool          `json:"complete"`
	MembershipAvailable bool          `json:"membership_available"`
	Main                SummaryFolder `json:"main"`
	Archive             SummaryFolder `json:"archive"`
}

type SummaryReadTimes struct {
	Main    *string `json:"main"`
	Archive *string `json:"archive"`
}

type SummarySide struct {
	OwnerUserID        string              `json:"owner_user_id"`
	Selected           SummaryObservation  `json:"selected"`
	LastAttempt        SummaryObservation  `json:"last_attempt"`
	LastComplete       *SummaryObservation `json:"last_complete"`
	LastSuccessfulRead SummaryReadTimes    `json:"last_successful_read"`
}

type SummaryEvidence struct {
	Presence        string  `json:"presence"` // observed, absent, unknown in selected observation
	Kind            *string `json:"kind"`
	StoredForbidden *bool   `json:"stored_forbidden"` // May carry forward in the published view.
}

type SummaryPeer struct {
	inventory.Key
	First  SummaryEvidence `json:"first"`
	Second SummaryEvidence `json:"second"`
}

// CompareSummary reuses snapshot selection and typed-key partitioning. The only
// fallback is for a profile without any complete snapshot. Reads use one SQLite
// transaction, mode=ro and the existing schema, including legacy v2/v3 databases.
func CompareSummary(ctx context.Context, path string, first, second SnapshotSelector) (ComparisonSummary, error) {
	if strings.TrimSpace(path) == "" || strings.TrimSpace(first.Profile) == "" || strings.TrimSpace(second.Profile) == "" {
		return ComparisonSummary{}, errors.New("--db, --first and --second require non-empty values")
	}
	var result ComparisonSummary
	err := readSnapshots(ctx, path, func(tx *sql.Tx, version int32) error {
		a, err := readSummarySide(ctx, tx, version, first)
		if err != nil {
			return err
		}
		b, err := readSummarySide(ctx, tx, version, second)
		if err != nil {
			return err
		}
		result = ComparisonSummary{
			Format: "tgsh-open.inventory-summary", Version: 1,
			First: a.side, Second: b.side, SameOwner: a.side.OwnerUserID == b.side.OwnerUserID,
			Peers: []SummaryPeer{},
		}
		union := make(map[inventory.Key]string, len(a.snapshot.members)+len(b.snapshot.members))
		for key := range a.snapshot.members {
			union[key] = ""
		}
		for key := range b.snapshot.members {
			union[key] = ""
		}
		_, keys, _ := inventory.PartitionKeys(union, map[inventory.Key]string{})
		for _, key := range keys {
			result.Peers = append(result.Peers, SummaryPeer{Key: key, First: a.evidence(key), Second: b.evidence(key)})
		}
		return nil
	})
	if err != nil {
		return ComparisonSummary{}, err
	}
	return result, nil
}

type summarySideRead struct {
	side     SummarySide
	snapshot storedSnapshot
	details  map[inventory.Key]SummaryEvidence
}

func readSummarySide(ctx context.Context, tx *sql.Tx, version int32, selector SnapshotSelector) (summarySideRead, error) {
	var result summarySideRead
	if err := tx.QueryRowContext(ctx, "SELECT owner_user_id FROM profiles WHERE profile = ?", selector.Profile).
		Scan(&result.side.OwnerUserID); err != nil {
		return result, err
	}
	if !inventory.ValidID(result.side.OwnerUserID) {
		return result, errors.New("invalid inventory owner")
	}
	rows, err := tx.QueryContext(ctx, snapshotQuery(version)+" ORDER BY o.finished_key DESC", selector.Profile)
	if err != nil {
		return result, err
	}
	var latest storedSnapshot
	err = func() error {
		defer rows.Close()
		for rows.Next() {
			snapshot, err := scanSnapshot(rows, selector.Profile)
			if err != nil {
				return err
			}
			meta, err := projectSummaryObservation(snapshot, result.side.OwnerUserID)
			if err != nil {
				return err
			}
			if latest.key == "" {
				latest, result.side.LastAttempt = snapshot, meta
			}
			if meta.Complete && result.side.LastComplete == nil {
				result.side.LastComplete = &meta
			}
			if meta.Main.Status == inventory.Complete && result.side.LastSuccessfulRead.Main == nil {
				result.side.LastSuccessfulRead.Main = &meta.FinishedAt
			}
			if meta.Archive.Status == inventory.Complete && result.side.LastSuccessfulRead.Archive == nil {
				result.side.LastSuccessfulRead.Archive = &meta.FinishedAt
			}
		}
		return rows.Err()
	}()
	if err != nil {
		return result, err
	}
	if latest.key == "" {
		return result, errors.New("no inventory observations")
	}
	if selector.FinishedAt == "" && result.side.LastComplete == nil {
		selector.FinishedAt = latest.FinishedAt
	}
	result.snapshot, err = selectSnapshot(ctx, tx, version, selector)
	if err != nil {
		return result, err
	}
	result.side.Selected, err = projectSummaryObservation(result.snapshot, result.side.OwnerUserID)
	if err != nil {
		return result, err
	}
	if result.snapshot.MembershipAvailable {
		if err := result.snapshot.loadMembership(ctx, tx, version); err != nil {
			return result, err
		}
	}
	for key := range result.snapshot.members {
		if !inventory.ValidID(key.PeerID) || !summaryPeerType(key.PeerType) {
			return result, errors.New("invalid inventory peer")
		}
	}
	// Historical/partial membership retains no kind or permission flag. Never
	// attach today's published details to an older or partial observation.
	if result.side.LastComplete == nil || result.snapshot.FinishedAt != result.side.LastComplete.FinishedAt {
		return result, nil
	}
	details, err := tx.QueryContext(ctx, `SELECT peer_type, peer_id, kind, forbidden FROM dialogs
WHERE profile = ? AND finished_key = ?`, selector.Profile, result.snapshot.key)
	if err != nil {
		return result, err
	}
	defer details.Close()
	result.details = make(map[inventory.Key]SummaryEvidence)
	for details.Next() {
		var key inventory.Key
		var kind string
		var forbidden sql.NullBool
		if err := details.Scan(&key.PeerType, &key.PeerID, &kind, &forbidden); err != nil {
			return result, err
		}
		if !summaryKind(key.PeerType, kind) {
			return result, errors.New("invalid inventory kind")
		}
		evidence := SummaryEvidence{Kind: &kind}
		if forbidden.Valid {
			evidence.StoredForbidden = &forbidden.Bool
		}
		result.details[key] = evidence
	}
	return result, details.Err()
}

func (s summarySideRead) evidence(key inventory.Key) SummaryEvidence {
	if _, ok := s.snapshot.members[key]; ok {
		result := s.details[key]
		result.Presence = "observed"
		return result
	}
	if s.snapshot.Complete && s.snapshot.MembershipAvailable {
		return SummaryEvidence{Presence: "absent"}
	}
	return SummaryEvidence{Presence: "unknown"}
}

func projectSummaryObservation(s storedSnapshot, owner string) (SummaryObservation, error) {
	if s.OwnerUserID != owner || !summaryTime(s.StartedAt) || !summaryTime(s.FinishedAt) ||
		!summaryFolder(s.Main) || !summaryFolder(s.Archive) ||
		(s.Complete && (s.Main.Status != inventory.Complete || s.Archive.Status != inventory.Complete || len(s.PlacementConflicts) != 0)) {
		return SummaryObservation{}, errors.New("invalid inventory observation")
	}
	return SummaryObservation{
		StartedAt: s.StartedAt, FinishedAt: s.FinishedAt, Complete: s.Complete, MembershipAvailable: s.MembershipAvailable,
		Main:    SummaryFolder{Status: s.Main.Status, Reason: s.Main.Reason},
		Archive: SummaryFolder{Status: s.Archive.Status, Reason: s.Archive.Reason},
	}, nil
}

func summaryTime(value string) bool {
	_, err := time.Parse(time.RFC3339Nano, value)
	return err == nil
}

func summaryFolder(folder inventory.FolderSummary) bool {
	if folder.Status == inventory.Complete {
		return folder.Reason == ""
	}
	if folder.Status != inventory.Partial {
		return false
	}
	switch folder.Reason {
	case inventory.Limit, inventory.ReadError, inventory.NotStarted, inventory.Inconsistent:
		return true
	}
	return false
}

func summaryPeerType(peerType string) bool {
	return peerType == "channel" || peerType == "chat" || peerType == "user"
}

func summaryKind(peerType, kind string) bool {
	if kind == "unknown" {
		return summaryPeerType(peerType)
	}
	return (peerType == "channel" && (kind == "broadcast" || kind == "supergroup")) ||
		(peerType == "chat" && kind == "group") || (peerType == "user" && (kind == "dm" || kind == "bot"))
}
