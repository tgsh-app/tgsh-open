package archivedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
)

var ErrRestoreVersion = errors.New("version_mismatch")
var ErrRestoreSize = errors.New("size_mismatch")
var ErrRestoreHash = errors.New("hash_mismatch")
var ErrRestoreEvidence = errors.New("stored attachment has no unambiguous scoped revision evidence")

type RestoreTarget struct {
	State, SHA256, Revision string
	Size                    int64
}

// ReadRestoreTarget only accepts a stored observation bound to an intact
// channel manifest for this account, owner and public channel name.
func ReadRestoreTarget(ctx context.Context, path, account, username string, channel, message, owner int64) (RestoreTarget, error) {
	var target RestoreTarget
	err := transaction(ctx, path, "ro", false, func(tx *sql.Tx) error {
		var err error
		target, err = readRestoreTarget(ctx, tx, path, account, username, channel, message, owner)
		return err
	})
	return target, err
}

func readRestoreTarget(ctx context.Context, tx *sql.Tx, path, account, username string, channel, message, owner int64) (RestoreTarget, error) {
	return readRestoreRevision(ctx, tx, path, account, username, channel, message, owner, "")
}

func readRestoreRevision(ctx context.Context, tx *sql.Tx, path, account, username string, channel, message, owner int64, revision string) (RestoreTarget, error) {
	var result RestoreTarget
	if account == "" || username == "" || channel <= 0 || owner <= 0 || message <= 0 {
		return result, ErrRestoreEvidence
	}
	version, err := readSchemaVersion(ctx, tx)
	if err != nil {
		return result, err
	}
	if version < manifestVersion {
		return result, ErrRestoreEvidence
	}
	info, err := os.Stat(path)
	if err != nil {
		return result, err
	}
	binding, err := manifestBinding(ctx, tx, path, info)
	if err != nil {
		return result, err
	}
	if binding == "" {
		return result, ErrRestoreEvidence
	}
	passes, err := readCoverageForRange(ctx, tx, channel, archivecalendar.Interval{Start: math.MinInt64, End: math.MaxInt64})
	if err != nil {
		return result, err
	}
	columns, err := observationColumns(ctx, tx, "text")
	if err != nil {
		return result, err
	}
	lookup, err := tx.PrepareContext(ctx, `SELECT `+columns+` FROM observation_feed JOIN message_observations USING(channel_id,message_id,source,digest) WHERE channel_id=? AND owner_id=? AND message_id=? AND source='gotd' AND digest=? AND token=? AND user_direction=''`)
	if err != nil {
		return result, err
	}
	defer lookup.Close()
	var hasDeliveries bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type='table' AND name='channel_backfills')`).Scan(&hasDeliveries); err != nil {
		return result, err
	}
	plan := PlanOptions{CoverageOptions: CoverageOptions{ChannelID: channel, CoverageScope: CoverageScope{Account: account, OwnerID: owner}}}
	var otherRevision, invalidSelected bool
	consider := func(item channelItem) error {
		o, intact, err := boundObservation(ctx, lookup, plan, item)
		if err != nil {
			return err
		}
		a := o.Attachment
		if !intact || a == nil || a.Status != stored || a.Size == nil || !validMediaTarget(message, a) || (a.Kind != "photo" && a.Kind != "document") || (a.Kind == "photo" && a.Rendition == "") || a.SHA256 == "" {
			if revision != "" && item.Revision == revision {
				invalidSelected = true
			}
			return nil
		}
		candidate := RestoreTarget{SHA256: a.SHA256, Revision: item.Revision, Size: *a.Size}
		if revision != "" && candidate.Revision != revision {
			otherRevision = true
			return nil
		}
		if result.Revision != "" && (result.Revision != candidate.Revision || result.SHA256 != candidate.SHA256 || result.Size != candidate.Size) {
			return ErrRestoreEvidence
		}
		result = candidate
		return nil
	}
	for _, pass := range passes {
		if pass.Account != account || pass.OwnerID != owner || pass.Origin != "live" || pass.Source != gotd || (pass.Outcome != "saved" && pass.Outcome != "complete") || pass.FinishedAt <= 0 || pass.FinishedAt < pass.StartedAt {
			continue
		}
		var name string
		err = tx.QueryRowContext(ctx, `SELECT source_name FROM channel_manifests WHERE pass_id=? AND binding=?`, pass.ID, binding).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			// A published history item without its bound manifest cannot be
			// distinguished from a damaged manifest for this revision.
			// Never classify it as a new revision and download over it.
			var present bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM channel_items WHERE pass_id=? AND message_id=?)`, pass.ID, message).Scan(&present); err != nil {
				return result, err
			}
			if present {
				return result, ErrRestoreEvidence
			}
			continue
		}
		if err != nil {
			return result, err
		}
		if name != username {
			// A changed source name can hide the selected revision. In that
			// case another valid revision is not proof that this one is new.
			var present bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM channel_items WHERE pass_id=? AND message_id=?)`, pass.ID, message).Scan(&present); err != nil {
				return result, err
			}
			if present {
				return result, ErrRestoreEvidence
			}
			continue
		}
		items, valid, e := readManifest(ctx, tx, pass, binding)
		if e != nil {
			return result, e
		}
		if !valid {
			continue
		}
		for _, item := range items {
			if item.Message != message {
				continue
			}
			if err := consider(item); err != nil {
				return RestoreTarget{}, err
			}
			if hasDeliveries {
				key, err := item.fileKey(binding, CoverageScope{Account: account, OwnerID: owner}, channel)
				if err != nil {
					return result, err
				}
				deliveries, err := readDeliveries(ctx, tx, key, pass.FinishedAt, math.MaxInt64)
				if err != nil {
					return result, err
				}
				for _, delivery := range deliveries {
					bound := item
					bound.Digest, bound.Token = delivery.Digest, delivery.Token
					if err := consider(bound); err != nil {
						return RestoreTarget{}, err
					}
				}
			}
		}
	}
	if invalidSelected {
		return RestoreTarget{}, ErrRestoreEvidence
	}
	if result.Revision == "" {
		if otherRevision {
			return result, ErrRestoreVersion
		}
		return result, ErrRestoreEvidence
	}
	var data []byte
	var size int64
	err = tx.QueryRowContext(ctx, `SELECT length(data),CASE WHEN length(data)<=? THEN data END FROM blobs WHERE sha256=?`, MaxAttachmentBytes, result.SHA256).Scan(&size, &data)
	if errors.Is(err, sql.ErrNoRows) {
		result.State = "missing"
		return result, nil
	}
	if err != nil {
		return result, err
	}
	result.State = classifyStoredBlob(result.SHA256, &result.Size, size, data)
	return result, nil
}

// RestoreStored verifies the scoped revision and bytes again while holding the
// write transaction. It changes only the content-addressed blob, preserving
// all observations and references, including those shared by other messages.
func RestoreStored(ctx context.Context, path, account, username string, channel, message, owner int64, want RestoreTarget, fresh Observation, edit int64, data []byte) (RestoreTarget, error) {
	var result RestoreTarget
	err := transaction(ctx, path, "rw", false, func(tx *sql.Tx) error {
		current, err := readRestoreTarget(ctx, tx, path, account, username, channel, message, owner)
		if err != nil {
			return err
		}
		if current.Revision != want.Revision || current.SHA256 != want.SHA256 || current.Size != want.Size {
			return ErrRestoreVersion
		}
		item, err := historyItem(message, edit, fresh)
		if err != nil {
			return err
		}
		if item.Revision != current.Revision {
			return ErrRestoreVersion
		}
		if int64(len(data)) != current.Size {
			return ErrRestoreSize
		}
		if digest(data) != current.SHA256 {
			return ErrRestoreHash
		}
		if current.State == "verified" {
			result = current
			return nil
		}
		if current.State != "missing" && current.State != "damaged" {
			return fmt.Errorf("%w: blob is %s", ErrRestoreEvidence, current.State)
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO blobs(sha256,data) VALUES(?,?) ON CONFLICT(sha256) DO UPDATE SET data=excluded.data`, current.SHA256, data); err != nil {
			return err
		}
		if err = verifyBlob(ctx, tx, current.SHA256); err != nil {
			return err
		}
		current.State = "verified"
		result = current
		return nil
	})
	return result, err
}

func (t RestoreTarget) Match(message int64, fresh Observation, edit int64) error {
	item, err := historyItem(message, edit, fresh)
	if err != nil {
		return err
	}
	if item.Revision != t.Revision {
		return ErrRestoreVersion
	}
	return nil
}

// ReadVerifiedRevision returns bytes only when a scoped, intact archive
// manifest binds this exact source revision to a verified stored blob. It is
// read-only and refuses ambiguous, missing, or damaged evidence.
func ReadVerifiedRevision(ctx context.Context, path, account, username string, channel, message, owner, edit int64, fresh Observation) ([]byte, error) {
	var data []byte
	item, err := historyItem(message, edit, fresh)
	if err != nil {
		return nil, err
	}
	err = transaction(ctx, path, "ro", false, func(tx *sql.Tx) error {
		target, err := readRestoreRevision(ctx, tx, path, account, username, channel, message, owner, item.Revision)
		if err != nil {
			return err
		}
		if err := target.Match(message, fresh, edit); err != nil {
			return err
		}
		if target.State != "verified" {
			return ErrRestoreEvidence
		}
		if err := tx.QueryRowContext(ctx, `SELECT data FROM blobs WHERE sha256=?`, target.SHA256).Scan(&data); err != nil {
			return err
		}
		if int64(len(data)) != target.Size || digest(data) != target.SHA256 {
			return ErrRestoreEvidence
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return data, nil
}
