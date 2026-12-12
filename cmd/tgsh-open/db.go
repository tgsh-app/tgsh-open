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

func runDB(ctx context.Context, args []string, out io.Writer) (int, error) {
	if len(args) == 0 {
		return finish(errors.New("db requires import, show, snapshots, compare or diff"))
	}
	if args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, err := io.WriteString(out, usage)
		return finish(err)
	}
	switch args[0] {
	case "snapshots", "compare", "diff":
		return runDBComparison(ctx, args, out)
	}
	flags := flag.NewFlagSet("db "+args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("db", "", "local SQLite file")
	profile := flags.String("profile", "", "local profile label")
	var bindOwner string
	switch args[0] {
	case "import":
		flags.Func("bind-owner", "confirm the Telegram user ID for a first import", func(value string) error {
			if !inventory.ValidID(value) {
				return errors.New("--bind-owner must be a positive decimal inventory ID")
			}
			bindOwner = value
			return nil
		})
	case "show":
	default:
		return finish(fmt.Errorf("unknown db command %q; run tgsh-open db help", args[0]))
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, err := io.WriteString(out, usage)
			return finish(err)
		}
		return finish(err)
	}

	var result any
	var err error
	if args[0] == "import" {
		if flags.NArg() != 1 {
			return finish(errors.New("db import requires one inventory file"))
		}
		result, err = inventorydb.Import(ctx, *path, *profile, bindOwner, flags.Arg(0))
	} else {
		if flags.NArg() != 0 {
			return finish(errors.New("db show accepts flags only"))
		}
		result, err = inventorydb.Show(ctx, *path, *profile)
	}
	if err != nil {
		return finish(err)
	}
	return finish(inventory.WriteJSON(out, result))
}
