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
