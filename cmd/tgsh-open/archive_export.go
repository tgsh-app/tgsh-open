package main

import (
	"context"
	"errors"
	"flag"
	"io"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

func runArchiveExport(ctx context.Context, args []string, out io.Writer) (int, error) {
	flags := flag.NewFlagSet("archive export", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("db", "", "local archive SQLite file")
	channel := flags.String("channel", "", "signed decimal archive ID")
	var window archivedb.Window
	archiveWindowFlags(flags, &window)
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeHelp(out, flags.Name())
		}
		return finish(withHelp(flags.Name(), err))
	}
	if flags.NArg() != 0 {
		return finish(errors.New("archive export accepts flags only"))
	}
	id, err := archiveReadID(*channel)
	if err != nil {
		return finish(err)
	}
	result, err := archivedb.Export(ctx, *path, id, window)
	if err != nil {
		return finish(err)
	}
	return finish(inventory.WriteJSON(out, result))
}

func runArchiveExportIncremental(ctx context.Context, args []string, out io.Writer) (int, error) {
	flags := flag.NewFlagSet("archive export-incremental", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("db", "", "local archive SQLite file")
	unattributed := flags.Bool("unattributed", false, "read only observations without verified owner attribution")
	var opts archivedb.IncrementalOptions
	flags.Func("channel", "signed decimal archive ID", func(value string) error {
		var err error
		opts.ChannelID, err = archiveReadID(value)
		return err
	})
	flags.Func("dialog", "owner-scoped private dialog ID", func(value string) error {
		var err error
		opts.DialogID, err = archivedb.ParseDialogID(value)
		return err
	})
	flags.Func("owner", "verified Telegram owner ID", func(value string) error {
		var err error
		opts.OwnerID, err = archiveID(value, "--owner")
		return err
	})
	flags.Func("cursor", "next_cursor from a previous page", func(value string) error {
		if value == "" {
			return errors.New("--cursor must be nonempty")
		}
		opts.Cursor = value
		return nil
	})
	flags.IntVar(&opts.Limit, "limit", archivedb.DefaultIncrementalLimit, "maximum observations per page")
	flags.BoolVar(&opts.Bootstrap, "bootstrap", false, "permit an offline archive schema upgrade")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeHelp(out, flags.Name())
		}
		return finish(withHelp(flags.Name(), err))
	}
	if flags.NArg() != 0 {
		return finish(errors.New("archive export-incremental accepts flags only"))
	}
	if opts.ChannelID != 0 && (opts.OwnerID != 0) == *unattributed {
		return finish(errors.New("--channel requires exactly one of --owner or --unattributed"))
	}
	if opts.DialogID != "" && *unattributed {
		return finish(errors.New("--unattributed is only available for positive channel IDs"))
	}
	result, err := archivedb.ExportIncremental(ctx, *path, opts)
	if err != nil {
		return finish(err)
	}
	return finish(inventory.WriteJSON(out, result))
}
