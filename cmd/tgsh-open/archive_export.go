package main

import (
	"context"
	"errors"
	"flag"
	"io"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

const archiveExportUsage = `
Archive export and exact observation lookup
  tgsh-open archive export --db FILE --channel ID --from YYYY-MM-DD --to YYYY-MM-DD --timezone IANA
  tgsh-open archive context --db FILE --observation KEY [--before N] [--after N]
  tgsh-open archive extract --db FILE --observation KEY
`

func runArchiveExport(ctx context.Context, args []string, out io.Writer) (int, error) {
	flags := flag.NewFlagSet("archive export", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("db", "", "local archive SQLite file")
	channel := flags.String("channel", "", "positive decimal channel ID")
	var window archivedb.Window
	archiveWindowFlags(flags, &window)
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, err := io.WriteString(out, archiveExportUsage)
			return finish(err)
		}
		return finish(err)
	}
	if flags.NArg() != 0 {
		return finish(errors.New("archive export accepts flags only"))
	}
	id, err := archiveID(*channel, "--channel")
	if err != nil {
		return finish(err)
	}
	result, err := archivedb.Export(ctx, *path, id, window)
	if err != nil {
		return finish(err)
	}
	return finish(inventory.WriteJSON(out, result))
}
