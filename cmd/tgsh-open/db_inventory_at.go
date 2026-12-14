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

type inventoryAtFlags struct {
	selector inventorydb.InventoryAtSelector
	asOfSet  bool
	atSet    bool
}

func bindInventoryAtFlags(flags *flag.FlagSet) *inventoryAtFlags {
	f := &inventoryAtFlags{}
	bind := func(name, usage string, target *string, set *bool) {
		flags.Func(name, usage, func(value string) error {
			if *set || value == "" {
				return fmt.Errorf("--%s requires exactly one non-empty timestamp", name)
			}
			*target, *set = value, true
			return nil
		})
	}
	bind("as-of", "inclusive RFC 3339 UTC cutoff ending in Z", &f.selector.AsOf, &f.asOfSet)
	bind("at", "exact finished_at instant from db snapshots", &f.selector.At, &f.atSet)
	return f
}

func (f *inventoryAtFlags) enabled() bool { return f.asOfSet || f.atSet }

func (f *inventoryAtFlags) validateOutput(flags *flag.FlagSet) error {
	var presentation bool
	flags.Visit(func(f *flag.Flag) {
		presentation = presentation || f.Name == "output" || f.Name == "limit" || f.Name == "snippet-chars"
	})
	if presentation {
		return errors.New("--as-of and --at cannot be combined with --output, --limit or --snippet-chars")
	}
	return nil
}

func runDBInventoryAt(ctx context.Context, path string, selector inventorydb.InventoryAtSelector, out, diagnostics io.Writer) (int, error) {
	result, err := inventorydb.InventoryAt(ctx, path, selector)
	if err != nil {
		return finish(err)
	}
	if result.Inventory.LastComplete == nil {
		if _, err := fmt.Fprintln(diagnostics, "Warning: no complete observation exists at the cutoff; showing the selected attempt's available subset. Missing keys remain unknown."); err != nil {
			return finish(err)
		}
	}
	if result.Inventory.Dialogs == nil {
		if _, err := fmt.Fprintln(diagnostics, "Warning: historical keys were not retained; inventory size and presence are unknown."); err != nil {
			return finish(err)
		}
	}
	return finish(inventory.WriteJSON(out, result))
}
