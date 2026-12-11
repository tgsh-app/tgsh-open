package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

func runArchive(ctx context.Context, args []string, out io.Writer) (int, error) {
	if len(args) == 0 {
		return finish(errors.New("archive requires import, show or extract"))
	}
	switch args[0] {
	case "help", "--help", "-h":
		_, err := io.WriteString(out, usage)
		return finish(err)
	}
	flags := flag.NewFlagSet("archive "+args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("db", "", "local archive SQLite file")
	var source, channel, message string
	switch args[0] {
	case "import":
		flags.StringVar(&source, "source", "", "gotd or desktop")
	case "show", "extract":
		flags.StringVar(&channel, "channel", "", "positive decimal channel ID")
		if args[0] == "extract" {
			flags.StringVar(&message, "message", "", "positive decimal message ID")
		}
	default:
		return finish(fmt.Errorf("unknown archive command %q; run tgsh-open archive help", args[0]))
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, err := io.WriteString(out, usage)
			return finish(err)
		}
		return finish(err)
	}
	if args[0] == "import" {
		if flags.NArg() != 1 {
			return finish(errors.New("archive import requires one export JSON file"))
		}
		result, err := archivedb.Import(ctx, *path, source, flags.Arg(0))
		if err != nil {
			return finish(err)
		}
		return finish(inventory.WriteJSON(out, result))
	}
	if flags.NArg() != 0 {
		return finish(fmt.Errorf("archive %s accepts flags only", args[0]))
	}
	channelID, err := archiveID(channel, "--channel")
	if err != nil {
		return finish(err)
	}
	if args[0] == "extract" {
		messageID, err := archiveID(message, "--message")
		if err != nil {
			return finish(err)
		}
		return finish(archivedb.Extract(ctx, *path, channelID, messageID, out))
	}
	view, err := archivedb.Show(ctx, *path, channelID)
	if err != nil {
		return finish(err)
	}
	return finish(inventory.WriteJSON(out, view))
}

func archiveID(value, option string) (int64, error) {
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != value {
		return 0, fmt.Errorf("%s must be a positive decimal ID", option)
	}
	return id, nil
}
