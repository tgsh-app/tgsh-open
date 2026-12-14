package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/collector"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
	"github.com/tgsh-app/tgsh-open/internal/inventorydb"
)

type foldersCollector func(context.Context, collector.Options, io.Writer) (string, *folderinventory.Snapshot, error)

func runFolders(ctx context.Context, args []string, out, diagnostics io.Writer) (int, error) {
	return runFoldersWithCollector(ctx, args, out, diagnostics, collector.CollectFolders)
}

func runFoldersWithCollector(ctx context.Context, args []string, out, diagnostics io.Writer, collect foldersCollector) (code int, err error) {
	stage := collector.ArgumentsFailure
	defer func() {
		if len(args) > 0 && args[0] == "collect" {
			err = collector.SafeError(err, stage)
		}
	}()
	if len(args) == 0 {
		return finish(errors.New("choose a subcommand. Run tgsh-open folders --help"))
	}
	switch args[0] {
	case "help", "--help", "-h":
		return writeHelp(out, "folders")
	case "edit":
		return runFolderEdit(ctx, args[1:], out)
	case "collect", "show", "snapshots":
	default:
		return finish(fmt.Errorf("unknown folders command %q. Run tgsh-open folders help", args[0]))
	}
	flags := flag.NewFlagSet("folders "+args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("db", "", "local inventory SQLite file")
	profile := flags.String("profile", "", "explicit local profile label")
	var options collector.Options
	var sessionProfile profileFlags
	var timeout time.Duration
	var at time.Time
	if args[0] == "show" {
		flags.Func("at", "exact saved observation time (RFC 3339)", func(value string) error {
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
				return errors.New("--at must be a non-zero RFC 3339 observation time with at most 9 fractional digits; see folders snapshots")
			}
			at = parsed
			return nil
		})
	}
	if args[0] == "collect" {
		flags.StringVar(&options.Account, "account", "", "explicit gotd/cli user-session label")
		flags.StringVar(&options.Config, "config", "", "gotd/cli YAML configuration file")
		flags.StringVar(&options.Proxy, "proxy", os.Getenv("TG_PROXY"), "SOCKS5 proxy URL")
		flags.DurationVar(&timeout, "timeout", 5*time.Minute, "network time budget")
		flags.Func("expect-owner", "optional positive decimal user ID", func(value string) error {
			if !inventory.ValidID(value) {
				return errors.New("--expect-owner must be a positive decimal inventory ID")
			}
			options.ExpectedOwner = value
			return nil
		})
		sessionProfile = bindProfileFlags(flags, &options.Account, &options.Config, &options.ExpectedOwner)
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			stage = collector.OutputFailure
			return writeHelp(out, flags.Name())
		}
		return finish(withHelp(flags.Name(), err))
	}
	if flags.NArg() != 0 {
		return finish(fmt.Errorf("folders %s accepts flags only", args[0]))
	}
	if args[0] == "snapshots" {
		view, err := inventorydb.ListFolderSnapshots(ctx, *path, *profile)
		if err != nil {
			return finish(fmt.Errorf("folders snapshots: %w", err))
		}
		return finish(inventory.WriteJSON(out, view))
	}
	if args[0] == "show" {
		var view inventorydb.FolderView
		var err error
		if at.IsZero() {
			view, err = inventorydb.ShowFolders(ctx, *path, *profile)
		} else {
			view, err = inventorydb.ShowFoldersAt(ctx, *path, *profile, at)
		}
		if err != nil {
			return finish(fmt.Errorf("folders show: %w", err))
		}
		return finish(inventory.WriteJSON(out, view))
	}
	if timeout <= 0 {
		return finish(errors.New("folders collect requires a positive --timeout"))
	}
	stage = collector.ProfileFailure
	if err := sessionProfile.resolve(true); err != nil {
		return finish(err)
	}
	stage = collector.StorageFailure
	bound, err := inventorydb.FolderOwner(ctx, *path, *profile)
	if err != nil {
		return finish(err)
	}
	if bound != "" {
		if options.ExpectedOwner != "" && options.ExpectedOwner != bound {
			return finish(gotdconfig.ErrOwnerMismatch)
		}
		options.ExpectedOwner = bound
	}
	network, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stage = collector.StartupFailure
	owner, snapshot, err := collect(network, options, diagnostics)
	if err != nil {
		return finish(err)
	}
	stage = collector.StorageFailure
	if snapshot == nil {
		return finish(errors.New("folder collection returned no observation"))
	}
	view, err := inventorydb.SaveFolders(ctx, *path, *profile, owner, *snapshot)
	if err != nil {
		return finish(err)
	}
	stage = collector.OutputFailure
	if err := inventory.WriteJSON(out, view); err != nil {
		return finish(err)
	}
	if !view.Complete {
		return 2, nil
	}
	return 0, nil
}
