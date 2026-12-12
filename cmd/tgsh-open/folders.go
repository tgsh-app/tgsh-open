package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/collector"
	"github.com/tgsh-app/tgsh-open/internal/inventorydb"
)

func runFolders(ctx context.Context, args []string, out, diagnostics io.Writer) (int, error) {
	if len(args) == 0 {
		return finish(errors.New("choose a subcommand. Run tgsh-open folders --help"))
	}
	switch args[0] {
	case "help", "--help", "-h":
		return writeHelp(out, "folders")
	case "edit":
		return runFolderEdit(ctx, args[1:], out)
	case "collect", "show":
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
			return writeHelp(out, flags.Name())
		}
		return finish(withHelp(flags.Name(), err))
	}
	if flags.NArg() != 0 {
		return finish(fmt.Errorf("folders %s accepts flags only", args[0]))
	}
	if args[0] == "show" {
		view, err := inventorydb.ShowFolders(ctx, *path, *profile)
		if err != nil {
			return finish(fmt.Errorf("folders show: %w", err))
		}
		return finish(inventory.WriteJSON(out, view))
	}
	if timeout <= 0 {
		return finish(errors.New("folders collect requires a positive --timeout"))
	}
	if err := sessionProfile.resolve(true); err != nil {
		return finish(err)
	}
	bound, err := inventorydb.FolderOwner(ctx, *path, *profile)
	if err != nil {
		return finish(fmt.Errorf("folders collect: %w", err))
	}
	if bound != "" {
		if options.ExpectedOwner != "" && options.ExpectedOwner != bound {
			return finish(fmt.Errorf("profile %q is bound to owner %s, which differs from --expect-owner %s",
				*profile, bound, options.ExpectedOwner))
		}
		options.ExpectedOwner = bound
	}
	network, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	owner, snapshot, err := collector.CollectFolders(network, options, diagnostics)
	if err != nil {
		return finish(err)
	}
	view, err := inventorydb.SaveFolders(ctx, *path, *profile, owner, *snapshot)
	if err != nil {
		return finish(err)
	}
	if err := inventory.WriteJSON(out, view); err != nil {
		return finish(err)
	}
	if !view.Complete {
		return 2, nil
	}
	return 0, nil
}
