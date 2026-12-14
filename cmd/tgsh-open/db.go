package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/inventorydb"
)

func runDB(ctx context.Context, args []string, out io.Writer) (int, error) {
	if len(args) == 0 {
		return finish(errors.New("choose a subcommand. Run tgsh-open db --help"))
	}
	if args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		return writeHelp(out, "db")
	}
	switch args[0] {
	case "overview":
		return runDBOverview(ctx, args[1:], out)
	case "snapshots", "compare", "diff":
		return runDBComparison(ctx, args, out)
	}
	flags := flag.NewFlagSet("db "+args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("db", "", "local SQLite file")
	profile := flags.String("profile", "", "local profile label")
	var bindOwner string
	var output *outputFlags
	var slice *inventoryAtFlags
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
		output = bindOutputFlags(flags, nil)
		slice = bindInventoryAtFlags(flags)
	default:
		return finish(fmt.Errorf("unknown db command %q. Run tgsh-open db help", args[0]))
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeHelp(out, flags.Name())
		}
		return finish(withHelp(flags.Name(), err))
	}

	if output != nil {
		if err := output.validate(0); err != nil {
			return finish(err)
		}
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
		if slice.enabled() {
			if err := slice.validateOutput(flags); err != nil {
				return finish(err)
			}
			slice.selector.Profile = *profile
			return runDBInventoryAt(ctx, *path, slice.selector, out, os.Stderr)
		}
		result, err = inventorydb.Show(ctx, *path, *profile)
	}
	if err != nil {
		return finish(err)
	}
	if output != nil && output.Mode != "" {
		view := result.(inventorydb.View)
		summary := view.LastAttempt
		if view.LastComplete != nil {
			summary = *view.LastComplete
		}
		if err := validateInventoryOutput(summary, view.OwnerUserID, view.Dialogs); err != nil {
			return finish(err)
		}
		scope, status := inventoryScope(summary, "inventory_db")
		scope.LatestAttemptComplete = &view.LastAttempt.Complete
		if view.LastComplete == nil {
			status = "unavailable"
		}
		return finish(inventory.WriteJSON(out, inventoryOutput(view.Dialogs, output.Options, scope, status)))
	}
	return finish(inventory.WriteJSON(out, result))
}
