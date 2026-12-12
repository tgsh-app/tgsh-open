package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/archivefetch"
)

func runArchiveUpdateFolder(ctx context.Context, args []string, out, diagnostics io.Writer) (int, error) {
	var opts archivefetch.FolderOptions
	var window archivedb.Window
	flags := flag.NewFlagSet("archive update-folder", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&opts.DB, "db", "", "local archive SQLite file")
	flags.StringVar(&opts.InventoryDB, "inventory-db", "", "read-only inventory SQLite file")
	flags.StringVar(&opts.Profile, "profile", "", "saved inventory profile label")
	flags.Func("folder", "positive decimal saved folder ID", func(value string) error {
		id, err := strconv.Atoi(value)
		if err != nil || id <= 0 || strconv.Itoa(id) != value {
			return errors.New("--folder must be a positive decimal ID")
		}
		opts.FolderID = id
		return nil
	})
	flags.StringVar(&opts.Account, "account", "", "explicit gotd/cli user-session label")
	flags.BoolVar(&opts.Plan, "plan", false, "show saved folder and coverage offline without writing")
	flags.StringVar(&opts.Config, "config", "", "gotd/cli YAML configuration file")
	flags.StringVar(&opts.Proxy, "proxy", os.Getenv("TG_PROXY"), "SOCKS5 proxy URL")
	flags.Func("expect-owner", "optional positive decimal user ID", func(value string) error {
		if !inventory.ValidID(value) {
			return errors.New("--expect-owner must be a positive decimal inventory ID")
		}
		opts.ExpectedOwner = value
		return nil
	})
	sessionProfile := bindProfileFlags(flags, &opts.Account, &opts.Config, &opts.ExpectedOwner)
	archiveWindowFlags(flags, &window)
	timeout := flags.Duration("timeout", 5*time.Minute, "time budget for the entire folder")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeHelp(out, flags.Name())
		}
		return finish(withHelp(flags.Name(), err))
	}
	if flags.NArg() != 0 || *timeout <= 0 {
		return finish(errors.New("archive update-folder accepts flags only and requires a positive --timeout"))
	}
	if err := sessionProfile.resolve(!opts.Plan); err != nil {
		return finish(err)
	}
	opts.From, opts.To, opts.Timezone = window.From, window.To, window.Timezone
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	result, err := archivefetch.UpdateFolder(ctx, opts, diagnostics)
	if result != nil {
		err = errors.Join(err, inventory.WriteJSON(out, result))
		if err == nil && !opts.Plan && !result.Complete() {
			return 2, nil
		}
	}
	return finish(err)
}
