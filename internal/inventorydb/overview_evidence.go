package inventorydb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
)

// OverviewV2 wraps the unchanged complete v1 projection. Evidence is selected
// by its folder observation key in the same read transaction, never by inventory
// time, array position, nearest timestamp, or another profile's facts.
type OverviewV2 struct {
	Format   string                           `json:"format"`
	Version  int                              `json:"version"`
	Base     Overview                         `json:"base"`
	Evidence folderinventory.EvidenceDocument `json:"evidence"`
}

func ReadOverviewV2(ctx context.Context, path, profile, asOf string) (OverviewV2, error) {
	if err := validateTarget(path, profile); err != nil {
		return OverviewV2{}, err
	}
	var result OverviewV2
	generated := time.Now().UTC()
	err := readSnapshots(ctx, path, func(tx *sql.Tx, version int32) error {
		var err error
		result, err = readOverviewV2Tx(ctx, tx, version, profile, asOf, generated)
		return err
	})
	if err != nil {
		return OverviewV2{}, fmt.Errorf("db overview v2: %w", err)
	}
	return result, nil
}

func readOverviewV2Tx(ctx context.Context, tx *sql.Tx, version int32, profile, asOf string, generated time.Time) (OverviewV2, error) {
	base, err := readOverviewTx(ctx, tx, version, profile, asOf, generated)
	if err != nil {
		return OverviewV2{}, err
	}
	var snapshot *folderinventory.Snapshot
	if base.Folders != nil {
		if base.Folders.UnmappedCount != 0 {
			return OverviewV2{}, errors.New("v2 cannot map ambiguous or unsupported folder IDs; use v1 to inspect them")
		}
		table := "folder_snapshots"
		if version >= folderHistorySchemaVersion {
			table = "folder_snapshot_history"
		}
		at, err := time.Parse(time.RFC3339Nano, base.Folders.ObservedAt)
		if err != nil {
			return OverviewV2{}, err
		}
		key := at.UTC().Format(folderTimeLayout)
		var payload []byte
		if err := tx.QueryRowContext(ctx, "SELECT snapshot_json FROM "+table+" WHERE profile = ? AND observed_key = ?", profile, key).Scan(&payload); err != nil {
			return OverviewV2{}, err
		}
		selected, err := unmarshalFolderSnapshot(payload, base.OwnerUserID, key)
		if err != nil {
			return OverviewV2{}, err
		}
		snapshot = &selected
	}
	evidence, err := folderinventory.ExportEvidence(base.OwnerUserID, snapshot)
	if err != nil {
		return OverviewV2{}, err
	}
	return OverviewV2{Format: "account-overview", Version: 2, Base: base, Evidence: evidence}, nil
}
