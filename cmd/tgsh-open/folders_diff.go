package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/inventorydb"
)

const folderDiffUsage = `  tgsh-open folders diff --db FILE --profile LABEL --from FIRST --to SECOND`

const folderDiffDetails = `Compare two exact saved folder observations of one profile offline.
Choose FIRST and SECOND observed_at values with folders snapshots (RFC 3339,
at most nine fractional digits). Both flags are required; missing times fail
without rounding or fallback. Equivalent timezone offsets select the same instant.
Definitions and observed membership are separate blocks. Pins preserve order;
includes and exclusions are sets. A stable dynamic rule can yield different members
without a rule edit. Rule links report direct saved evidence, not manual actions.
Missing lists, unavailable members, partial results and confirmed empty sets remain
distinct. Missing keys in partial results do not prove arrival or disappearance.
Duplicate folder IDs fail as ambiguous. Unsupported records remain explicit.
Reads never contact Telegram, resolve sessions, migrate or change the database.
Exit 0 includes partial or incomparable evidence; invalid input or read errors exit 1.

  tgsh-open folders snapshots --db inventory.sqlite --profile example
  tgsh-open folders diff --db inventory.sqlite --profile example --from 2026-12-01T10:00:00.000000123Z --to 2026-12-02T10:00:00.000000123Z`

func runFolderDiff(ctx context.Context, args []string, out io.Writer) (int, error) {
	flags := flag.NewFlagSet("folders diff", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("db", "", "local inventory SQLite file")
	profile := flags.String("profile", "", "explicit local profile label")
	var from, to time.Time
	bindNamedFolderObservationTime(flags, "from", &from)
	bindNamedFolderObservationTime(flags, "to", &to)
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeHelp(out, flags.Name())
		}
		return finish(withHelp(flags.Name(), err))
	}
	if flags.NArg() != 0 || from.IsZero() || to.IsZero() {
		return finish(withHelp(flags.Name(), errors.New("requires flags only and both --from and --to observation times")))
	}
	view, err := inventorydb.DiffFolders(ctx, *path, *profile, from, to)
	if err != nil {
		return finish(fmt.Errorf("folders diff: %w", err))
	}
	return finish(inventory.WriteJSON(out, view))
}
