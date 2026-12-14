package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

func runArchivePDF(ctx context.Context, command string, args []string, out io.Writer) (int, error) {
	flags := flag.NewFlagSet("archive "+command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("db", "", "local archive SQLite file")
	var search archivedb.PDFSearchOptions
	var output *outputFlags
	if command == "search-pdf" {
		flags.StringVar(&search.Query, "query", "", "case-insensitive substring in PDF text")
		flags.Func("channel", "optional signed decimal archive ID", func(value string) error {
			id, err := archiveReadID(value)
			search.Channel = id
			return err
		})
		flags.Func("dialog", "private archive ID (user:OWNER:PEER)", func(value string) error {
			id, err := archivedb.ParseDialogID(value)
			search.DialogID = id
			return err
		})
		flags.IntVar(&search.Limit, "limit", archivedb.DefaultSearchLimit, "maximum number of matching observations")
		output = bindOutputFlags(flags, &search.Limit)
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeHelp(out, flags.Name())
		}
		return finish(withHelp(flags.Name(), err))
	}
	if flags.NArg() != 0 {
		return finish(fmt.Errorf("archive %s accepts flags only", command))
	}
	if command == "index-pdf" {
		result, err := archivedb.IndexPDFs(ctx, *path)
		if err != nil {
			return finish(err)
		}
		return finish(inventory.WriteJSON(out, result))
	}
	if err := output.validate(search.Limit); err != nil {
		return finish(err)
	}
	if output.Mode != "" {
		result, err := archivedb.SearchPDFsReduced(ctx, *path, search, output.Options)
		if err != nil {
			return finish(err)
		}
		return finish(inventory.WriteJSON(out, result))
	}
	result, err := archivedb.SearchPDFs(ctx, *path, search)
	if err != nil {
		return finish(err)
	}
	return finish(inventory.WriteJSON(out, result))
}
