package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/collector"
)

const usage = `Usage:
  tgsh-open collect --account LABEL [--config FILE] [--expect-owner ID]
                    [--proxy URL] [--limit N] [--timeout DURATION]
  tgsh-open list FILE
  tgsh-open search (--title SUBSTRING | --id ID) FILE
  tgsh-open compare FIRST_FILE SECOND_FILE
  tgsh-open db import --db FILE --profile LABEL [--bind-owner ID] SNAPSHOT.json
  tgsh-open db show --db FILE --profile LABEL
` + dbComparisonUsage + `
  tgsh-open folders collect --db FILE --profile LABEL --account LABEL
                            [--config FILE] [--proxy URL] [--expect-owner ID] [--timeout DURATION]
  tgsh-open folders show --db FILE --profile LABEL
` + folderEditUsage + "\n" + messagesUsage + "\n" + membershipUsage + `
  tgsh-open archive fetch --db FILE --account LABEL --channel USERNAME
                          --from YYYY-MM-DD --to YYYY-MM-DD --timezone IANA
                          [--config FILE] [--proxy URL] [--expect-owner ID] [--timeout DURATION]
  tgsh-open archive fetch --db FILE --account LABEL --expect-owner ID
                          --peer-type channel|chat|user --peer-id ID --from YYYY-MM-DD --to YYYY-MM-DD --timezone IANA
                          [--config FILE] [--proxy URL] [--timeout DURATION]
  tgsh-open archive backfill --db FILE --account LABEL --expect-owner ID
                             --channel USERNAME --channel-id ID --message ID [--message ID ...]
                             [--config FILE] [--proxy URL] [--timeout DURATION]
  tgsh-open archive update --db FILE --account LABEL --channel USERNAME
                           --from YYYY-MM-DD --to YYYY-MM-DD --timezone IANA
                           [--config FILE] [--proxy URL] [--expect-owner ID] [--timeout DURATION]
  tgsh-open archive update-folder --db FILE --inventory-db FILE --profile LABEL --folder ID
                                  --account LABEL --from YYYY-MM-DD --to YYYY-MM-DD --timezone IANA
                                  [--config FILE] [--proxy URL] [--expect-owner ID] [--timeout DURATION]
  tgsh-open archive import --db FILE --source gotd|desktop [--account LABEL]
                           [--from YYYY-MM-DD --to YYYY-MM-DD --timezone IANA] [--confirm-complete] EXPORT.json
  tgsh-open archive coverage --db FILE (--channel ID | --dialog user:OWNER:PEER) --from YYYY-MM-DD --to YYYY-MM-DD --timezone IANA
                             [--account LABEL] [--owner ID]
  tgsh-open archive show --db FILE (--channel ID | --dialog user:OWNER:PEER)
  tgsh-open archive search --db FILE --query TEXT [--channel ID | --dialog user:OWNER:PEER]
                           [--from YYYY-MM-DD] [--to YYYY-MM-DD] [--timezone IANA]
                           [--kind photo|document] [--limit N]
  tgsh-open archive index-pdf --db FILE
  tgsh-open archive search-pdf --db FILE --query TEXT [--channel ID | --dialog user:OWNER:PEER] [--limit N]
  tgsh-open archive context --db FILE (--channel ID | --dialog user:OWNER:PEER) --message ID [--before N] [--after N]
  tgsh-open archive extract --db FILE (--channel ID | --dialog user:OWNER:PEER) --message ID

Output is JSON except for archive extract, which writes raw bytes.
A successful collect or folders collect returns 0 for complete or 2 for partial.
Archive fetch reports missing_files and includes unsupported_files when nonzero.
Typed archive fetch returns 3 when the requested dialog is unavailable to the session.
Offline archive commands use positive channel IDs and negative basic chat IDs.
Offline private history uses the owner-scoped dialog ID returned by fetch.
Archive update and update-folder keep days with missing or unsupported files
in remaining and return 2 for an otherwise successful incomplete run.
`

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
		fmt.Fprint(diagnostics, usage)
		return 1, errors.New("provide a command")
	}
	if args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, err := io.WriteString(out, usage)
		return finish(err)
	}
	if args[0] == "db" {
		return runDB(ctx, args[1:], out)
	}
	if args[0] == "folders" {
		return runFolders(ctx, args[1:], out, diagnostics)
	}
	if args[0] == "messages" {
		return runMessages(ctx, args[1:], out, diagnostics)
	}
	if args[0] == "membership" {
		return runMembership(ctx, args[1:], out)
	}
	if args[0] == "archive" {
		return runArchive(ctx, args[1:], out, diagnostics)
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	var options collector.Options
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
		flags.IntVar(&options.Limit, "limit", 0, "max dialogs per folder, 0 for unlimited")
		flags.DurationVar(&timeout, "timeout", 5*time.Minute, "network time budget")
	case "list", "compare":
	case "search":
		flags.StringVar(&title, "title", "", "case-insensitive substring")
		flags.StringVar(&id, "id", "", "exact decimal peer ID")
	default:
		return 1, fmt.Errorf("unknown command %q; run tgsh-open help", args[0])
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, err := io.WriteString(out, usage)
			return finish(err)
		}
		return 1, err
	}

	switch args[0] {
	case "collect":
		if flags.NArg() != 0 || timeout <= 0 {
			return 1, errors.New("collect accepts flags only and requires a positive --timeout")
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
