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
	case "collect":
		return runCollect(ctx, args[1:], out, diagnostics, collector.Collect)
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
	var title, id string
	switch args[0] {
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
