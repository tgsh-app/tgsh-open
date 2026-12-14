package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/inventorydb"
)

func runDBComparison(ctx context.Context, args []string, out io.Writer) (code int, err error) {
	command := args[0]
	if command == "compare" && inventorySummaryRequested(args[1:]) {
		defer func() {
			if err != nil {
				err = errors.New("inventory summary request failed; check flags and local source")
			}
		}()
	}
	flags := flag.NewFlagSet("db "+command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("db", "", "local SQLite file")
	var first, second inventorydb.SnapshotSelector
	var profile, from, to string
	var summary bool
	switch command {
	case "compare":
		flags.BoolVar(&summary, "summary", false, "content-free local inventory comparison")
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
			return writeHelp(out, flags.Name())
		}
		return finish(withHelp(flags.Name(), err))
	}
	if flags.NArg() != 0 {
		return finish(fmt.Errorf("db %s accepts flags only", command))
	}

	var result any
	switch command {
	case "compare":
		if summary {
			result, err = inventorydb.CompareSummary(ctx, *path, first, second)
		} else {
			result, err = inventorydb.CompareProfiles(ctx, *path, first, second)
		}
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

// Match flag.Parse's value consumption so a profile label is never an option.
// Detect malformed summary requests before parsing can disclose their arguments.
func inventorySummaryRequested(args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return false
		}
		name := strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-")
		name, _, hasValue := strings.Cut(name, "=")
		if strings.HasPrefix(arg, "-") && name == "summary" {
			return true
		}
		switch name {
		case "db", "first", "second", "first-at", "second-at":
			if strings.HasPrefix(arg, "-") && !hasValue {
				i++
			}
		}
	}
	return false
}
