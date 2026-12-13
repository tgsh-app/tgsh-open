package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/collector"
)

type inventoryCollector func(context.Context, collector.Options, io.Writer) (*inventory.Observation, error)

func runCollect(ctx context.Context, args []string, out, diagnostics io.Writer, collect inventoryCollector) (code int, err error) {
	stage := collector.ArgumentsFailure
	defer func() { err = collector.SafeError(err, stage) }()
	flags := flag.NewFlagSet("collect", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var options collector.Options
	var sessionProfile profileFlags
	var timeout time.Duration
	flags.StringVar(&options.Account, "account", "", "explicit gotd/cli user-session label")
	flags.StringVar(&options.Config, "config", "", "gotd/cli YAML configuration file")
	flags.StringVar(&options.Proxy, "proxy", "", "SOCKS5 proxy URL (defaults to TG_PROXY, then account config)")
	flags.Func("expect-owner", "optional positive decimal user `ID` to match against self in this session", func(value string) error {
		if value == "" {
			return errors.New("--expect-owner must be a positive decimal inventory ID")
		}
		options.ExpectedOwner = value
		return nil
	})
	sessionProfile = bindProfileFlags(flags, &options.Account, &options.Config, &options.ExpectedOwner)
	flags.IntVar(&options.Limit, "limit", 0, "max dialogs per folder, 0 for unlimited")
	flags.DurationVar(&timeout, "timeout", 5*time.Minute, "network time budget")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			stage = collector.OutputFailure
			return writeHelp(out, flags.Name())
		}
		return 1, err
	}
	if flags.NArg() != 0 || timeout <= 0 {
		return 1, errors.New("collect accepts flags only and requires a positive --timeout")
	}
	stage = collector.ProfileFailure
	if err := sessionProfile.resolve(true); err != nil {
		return finish(err)
	}
	proxySet := false
	flags.Visit(func(f *flag.Flag) { proxySet = proxySet || f.Name == "proxy" })
	if !proxySet {
		options.Proxy = os.Getenv("TG_PROXY")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stage = collector.StartupFailure
	observation, err := collect(ctx, options, diagnostics)
	if err != nil {
		return 1, err
	}
	stage = collector.OutputFailure
	if err := inventory.WriteJSON(out, observation); err != nil {
		return 1, err
	}
	if !observation.Summary().Complete {
		return 2, nil
	}
	return 0, nil
}
