package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
	"github.com/tgsh-app/tgsh-open/internal/inventorydb"
)

const folderExplainUsage = `  tgsh-open folders explain --db FILE --profile LABEL --folder ID [--at OBSERVED_AT]
                            [--peer-type user|chat|channel --peer-id ID] [--format-version 1|2]`

const folderExplainDetails = `Explain saved folder rules, explicit references and their outcomes offline.
Members and their evidence are retained even in a partial snapshot. Known exclusions,
known rule mismatches and insufficient evidence have separate outcomes. Missing
contact, read, mention, mute or archive facts are reported without live lookup.
The optional peer selector requires both flags and an exact positive decimal ID.
Without --at, read the latest snapshot, including partial results. Use folders
snapshots to choose an exact RFC 3339 observation; missing times never fall back.
Reads do not migrate or change the database, combine observations or contact Telegram.
Default and --format-version 1 keep the original retained-result JSON.
--format-version 2 evaluates C1 using only this observation's O1 scan facts.
It emits schema-shaped evidence and per-key details: outcome, reasons, exact missing
fields, listing status and reported_member. Without a peer, details cover all scan
keys and explicit references. Listed false/zero facts remain distinct from unknown.
A missing key, missing state, and legacy not_retained inputs remain separate.
Legacy results stay reported without invented facts; unsupported rules stay unknown.
Conflicting retained results and confirmed C1 decisions fail instead of being repaired.
Exit 0 means the explanation was read, including unknown outcomes; errors exit 1.

  tgsh-open folders explain --db inventory.sqlite --profile example --folder 2
  tgsh-open folders explain --db inventory.sqlite --profile example --folder 2 --peer-type user --peer-id 8
  tgsh-open folders explain --db inventory.sqlite --profile example --folder 2 --at 2026-01-01T10:00:00Z --format-version 2 --peer-type chat --peer-id 7`

func bindFolderObservationTime(flags *flag.FlagSet, at *time.Time) {
	bindNamedFolderObservationTime(flags, "at", at)
}

func bindNamedFolderObservationTime(flags *flag.FlagSet, name string, at *time.Time) {
	flags.Func(name, "exact saved observation time (RFC 3339)", func(value string) error {
		parsed, err := time.Parse(time.RFC3339Nano, value)
		// time.Parse silently truncates extra fractional digits. An exact
		// selector must refuse precision that the stored time cannot retain.
		fractionDigits := 0
		if separator := strings.IndexAny(value, ".,"); separator >= 0 {
			for i := separator + 1; i < len(value) && value[i] >= '0' && value[i] <= '9'; i++ {
				fractionDigits++
			}
		}
		if err != nil || parsed.IsZero() || fractionDigits > 9 {
			return fmt.Errorf("--%s must be a non-zero RFC 3339 observation time with at most 9 fractional digits; see folders snapshots", name)
		}
		*at = parsed
		return nil
	})
}

func runFolderExplain(ctx context.Context, args []string, out io.Writer) (int, error) {
	flags := flag.NewFlagSet("folders explain", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("db", "", "local inventory SQLite file")
	profile := flags.String("profile", "", "explicit local profile label")
	formatVersion := bindEvidenceFormatVersion(flags)
	folder := flags.Int("folder", 0, "positive folder ID within the saved owner")
	peerType := flags.String("peer-type", "", "exact peer type: user, chat or channel")
	peerID := flags.String("peer-id", "", "positive decimal peer ID")
	var at time.Time
	bindFolderObservationTime(flags, &at)
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeHelp(out, flags.Name())
		}
		return finish(withHelp(flags.Name(), err))
	}
	if flags.NArg() != 0 || *folder <= 0 {
		return finish(withHelp(flags.Name(), errors.New("requires flags only and a positive --folder ID")))
	}
	var peer *inventory.Key
	var hasPeer bool
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "peer-type" || f.Name == "peer-id" {
			hasPeer = true
		}
	})
	if hasPeer {
		key := inventory.Key{PeerType: *peerType, PeerID: *peerID}
		if !folderinventory.ValidPeerKey(key) {
			return finish(withHelp(flags.Name(), errors.New("requires --peer-type user|chat|channel and --peer-id with a positive decimal inventory ID")))
		}
		peer = &key
	}
	var view inventorydb.FolderView
	var err error
	if at.IsZero() {
		view, err = inventorydb.ShowFolders(ctx, *path, *profile)
	} else {
		view, err = inventorydb.ShowFoldersAt(ctx, *path, *profile, at)
	}
	if err != nil {
		return finish(fmt.Errorf("folders explain: %w", err))
	}
	if *formatVersion == 2 {
		explanation, err := folderinventory.ExplainEvidence(view.OwnerUserID, view.Snapshot, *folder, peer)
		if err != nil {
			return finish(fmt.Errorf("folders explain: %w", err))
		}
		return finish(inventory.WriteJSON(out, explanation))
	}
	explanation, err := folderinventory.Explain(view.Snapshot, *folder, peer)
	if err != nil {
		return finish(fmt.Errorf("folders explain: %w", err))
	}
	return finish(inventory.WriteJSON(out, struct {
		Profile     string `json:"profile"`
		OwnerUserID string `json:"owner_user_id"`
		folderinventory.Explanation
	}{Profile: view.Profile, OwnerUserID: view.OwnerUserID, Explanation: explanation}))
}

// Both commands require a canonical, explicit version selection. No fallback
// from invalid v2 requests to v1 is permitted.
func bindEvidenceFormatVersion(flags *flag.FlagSet) *int {
	version, seen := new(1), false
	flags.Func("format-version", "JSON format version: 1 (default) or 2 (offline evidence)", func(value string) error {
		if seen || (value != "1" && value != "2") {
			return errors.New("--format-version requires exactly one value: 1 or 2")
		}
		seen = true
		if value == "2" {
			*version = 2
		}
		return nil
	})
	return version
}
