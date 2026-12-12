package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/collector"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code, err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(code)
}

func run(ctx context.Context, args []string, out, diagnostics io.Writer) (int, error) {
	if len(args) == 0 {
		writeHelp(diagnostics, "")
		return 1, errors.New("provide a command")
	}
	switch args[0] {
	case "help":
		return writeHelp(out, strings.Join(args[1:], " "))
	case "--help", "-h":
		return writeHelp(out, "")
	case "--version":
		return runVersion(args[1:], out)
	case "doctor":
		return runDoctor(ctx, args[1:], out)
	case "account":
		return runAccount(ctx, args[1:], out, diagnostics)
	case "profile":
		return runProfile(ctx, args[1:], out)
	case "db":
		return runDB(ctx, args[1:], out)
	case "folders":
		return runFolders(ctx, args[1:], out, diagnostics)
	case "messages":
		return runMessages(ctx, args[1:], out, diagnostics)
	case "membership":
		return runMembership(ctx, args[1:], out)
	case "archive":
		return runArchive(ctx, args[1:], out, diagnostics)
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var options collector.Options
	var sessionProfile profileFlags
	var title, id string
	var timeout time.Duration
	switch args[0] {
	case "collect":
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
	case "list", "compare":
	case "search":
		flags.StringVar(&title, "title", "", "case-insensitive substring")
		flags.StringVar(&id, "id", "", "exact decimal peer ID")
	default:
		return 1, fmt.Errorf("unknown command %q. Run tgsh-open help", args[0])
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeHelp(out, args[0])
		}
		return finish(withHelp(args[0], err))
	}

	switch args[0] {
	case "collect":
		if flags.NArg() != 0 || timeout <= 0 {
			return 1, errors.New("collect accepts flags only and requires a positive --timeout")
		}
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
		observation, err := collector.Collect(ctx, options, diagnostics)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				err = fmt.Errorf("%w. Use tgsh-open doctor with the same --account and --config options", err)
			}
			return 1, err
		}
		if err := inventory.WriteJSON(out, observation); err != nil {
			return 1, err
		}
		if !observation.Summary().Complete {
			return 2, nil
		}
		return 0, nil
	case "list", "search":
		if flags.NArg() != 1 {
			return 1, fmt.Errorf("%s requires one inventory file", args[0])
		}
		o, err := inventory.ReadFile(flags.Arg(0))
		if err != nil {
			return 1, err
		}
		if args[0] == "list" {
			return finish(inventory.WriteJSON(out, o))
		}
		result, err := o.Search(title, id)
		if err != nil {
			return 1, err
		}
		return finish(inventory.WriteJSON(out, result))
	case "compare":
		if flags.NArg() != 2 {
			return 1, errors.New("compare requires two inventory files")
		}
		first, err := inventory.ReadFile(flags.Arg(0))
		if err != nil {
			return 1, err
		}
		second, err := inventory.ReadFile(flags.Arg(1))
		if err != nil {
			return 1, err
		}
		result, err := inventory.Compare(first, second)
		if err != nil {
			return 1, err
		}
		return finish(inventory.WriteJSON(out, result))
	}
	panic("unhandled command")
}

func finish(err error) (int, error) {
	if err != nil {
		return 1, err
	}
	return 0, nil
}
