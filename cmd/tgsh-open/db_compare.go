package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/inventorydb"
)

const dbComparisonUsage = `  tgsh-open db snapshots --db FILE --profile LABEL
  tgsh-open db compare --db FILE --first LABEL --second LABEL
                       [--first-at FINISHED_AT] [--second-at FINISHED_AT]
  tgsh-open db diff --db FILE --profile LABEL --from FINISHED_AT --to FINISHED_AT
`

func runDBComparison(ctx context.Context, args []string, out io.Writer) (int, error) {
	command := args[0]
	flags := flag.NewFlagSet("db "+command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("db", "", "local SQLite file")
	var first, second inventorydb.SnapshotSelector
	var profile, from, to string
	switch command {
	case "compare":
		flags.StringVar(&first.Profile, "first", "", "first local profile label")
		flags.StringVar(&second.Profile, "second", "", "second local profile label")
		flags.StringVar(&first.FinishedAt, "first-at", "", "exact finished_at of the first observation")
		flags.StringVar(&second.FinishedAt, "second-at", "", "exact finished_at of the second observation")
	case "diff":
		flags.StringVar(&profile, "profile", "", "local profile label")
		flags.StringVar(&from, "from", "", "exact finished_at of the earlier complete snapshot")
		flags.StringVar(&to, "to", "", "exact finished_at of the later complete snapshot")
	case "snapshots":
		flags.StringVar(&profile, "profile", "", "local profile label")
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, err := io.WriteString(out, usage)
			return finish(err)
		}
		return finish(err)
	}
	if flags.NArg() != 0 {
		return finish(fmt.Errorf("db %s accepts flags only", command))
	}

	var result any
	var err error
	switch command {
	case "compare":
		result, err = inventorydb.CompareProfiles(ctx, *path, first, second)
	case "diff":
		result, err = inventorydb.DiffSnapshots(ctx, *path, profile, from, to)
	case "snapshots":
		result, err = inventorydb.ListSnapshots(ctx, *path, profile)
	}
	if err != nil {
		return finish(err)
	}
	return finish(inventory.WriteJSON(out, result))
}
