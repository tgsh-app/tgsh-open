package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/archivefetch"
)

func runArchive(ctx context.Context, args []string, out, diagnostics io.Writer) (int, error) {
	if len(args) == 0 {
		return finish(errors.New("choose a subcommand. Run tgsh-open archive --help"))
	}
	switch args[0] {
	case "fetch", "update", "backfill", "recover":
		return runArchiveLive(ctx, args[0], args[1:], out, diagnostics)
	case "execute":
		return runArchiveExecute(ctx, args[1:], out, diagnostics)
	case "plan":
		return runArchivePlan(ctx, args[1:], out)
	case "update-folder":
		return runArchiveUpdateFolder(ctx, args[1:], out, diagnostics)
	case "export":
		return runArchiveExport(ctx, args[1:], out)
	case "export-incremental":
		return runArchiveExportIncremental(ctx, args[1:], out)
	case "index-pdf", "search-pdf":
		return runArchivePDF(ctx, args[0], args[1:], out)
	case "help", "--help", "-h":
		return writeHelp(out, "archive")
	}
	flags := flag.NewFlagSet("archive "+args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("db", "", "local archive SQLite file")
	var source, channel, message string
	var dialog archivedb.DialogID
	var observation *string
	var search archivedb.SearchOptions
	var output *outputFlags
	var imported archivedb.ImportOptions
	var coverage archivedb.CoverageOptions
	var summary bool
	var summaryPeerType, summaryPeerID string
	var before, after int
	switch args[0] {
	case "import":
		flags.StringVar(&source, "source", "", "gotd or desktop")
		flags.StringVar(&imported.Account, "account", "", "account label for this export")
		flags.BoolVar(&imported.ConfirmComplete, "confirm-complete", false, "attest that the export covers the declared dates")
		archiveWindowFlags(flags, &imported.Window)
	case "coverage":
		flags.BoolVar(&summary, "summary", false, "content-free local summary (versioned JSON)")
		flags.StringVar(&summaryPeerType, "peer-type", "", "summary peer type (channel)")
		flags.StringVar(&summaryPeerID, "peer-id", "", "summary positive decimal channel ID")
		flags.StringVar(&channel, "channel", "", "signed decimal archive ID")
		flags.StringVar(&coverage.Account, "account", "", "filter by account label")
		flags.Func("owner", "filter by verified Telegram user ID", func(value string) error {
			id, err := archiveID(value, "--owner")
			coverage.OwnerID = id
			return err
		})
		archiveWindowFlags(flags, &coverage.Window)
	case "show", "context", "extract":
		flags.StringVar(&channel, "channel", "", "signed decimal archive ID")
		if args[0] != "show" {
			flags.StringVar(&message, "message", "", "positive decimal message ID")
			flags.Func("observation", "exact observation key from archive export", func(value string) error {
				observation = &value
				return nil
			})
		}
		if args[0] == "context" {
			flags.IntVar(&before, "before", archivedb.DefaultContextCount, "number of earlier archived messages")
			flags.IntVar(&after, "after", archivedb.DefaultContextCount, "number of later archived messages")
		}
	case "search":
		flags.StringVar(&search.Query, "query", "", "case-insensitive substring in text or attachment names")
		flags.Func("channel", "optional signed decimal archive ID", func(value string) error {
			id, err := archiveReadID(value)
			search.Channel = id
			return err
		})
		flags.StringVar(&search.From, "from", "", "first local date (YYYY-MM-DD)")
		flags.StringVar(&search.To, "to", "", "last local date (YYYY-MM-DD)")
		flags.StringVar(&search.Timezone, "timezone", "", "IANA time zone for date bounds (default UTC)")
		flags.StringVar(&search.Kind, "kind", "", "attachment kind (photo or document)")
		flags.IntVar(&search.Limit, "limit", archivedb.DefaultSearchLimit, "maximum number of posts")
		output = bindOutputFlags(flags, &search.Limit)
	default:
		return finish(fmt.Errorf("unknown archive command %q. Run tgsh-open archive help", args[0]))
	}
	if args[0] != "import" {
		flags.Func("dialog", "private archive ID (user:OWNER:PEER)", func(value string) error {
			id, err := archivedb.ParseDialogID(value)
			dialog = id
			return err
		})
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeHelp(out, flags.Name())
		}
		return finish(withHelp(flags.Name(), err))
	}
	if args[0] == "import" {
		if flags.NArg() != 1 {
			return finish(errors.New("archive import requires one export JSON file"))
		}
		result, err := archivedb.ImportWithOptions(ctx, *path, source, flags.Arg(0), imported)
		if err != nil {
			return finish(err)
		}
		return finish(inventory.WriteJSON(out, result))
	}
	if flags.NArg() != 0 {
		return finish(withHelp(flags.Name(), fmt.Errorf("archive %s accepts flags only", args[0])))
	}
	if args[0] == "coverage" {
		var typed, mixed bool
		flags.Visit(func(f *flag.Flag) {
			typed = typed || f.Name == "peer-type" || f.Name == "peer-id"
			mixed = mixed || f.Name == "channel" || f.Name == "dialog"
		})
		if !summary && typed {
			return finish(errors.New("archive coverage --peer-type and --peer-id require --summary"))
		}
		if summary {
			if mixed || summaryPeerType != "channel" {
				return finish(errors.New("archive coverage --summary requires --peer-type channel --peer-id ID; --channel and --dialog are not accepted"))
			}
			id, err := archiveID(summaryPeerID, "--peer-id")
			if err != nil {
				return finish(err)
			}
			coverage.ChannelID = id
			result, err := archivedb.CoverageSummary(ctx, *path, coverage)
			if err != nil {
				return finish(err)
			}
			return finish(inventory.WriteJSON(out, result))
		}
	}
	if dialog != "" {
		var channelSet bool
		flags.Visit(func(f *flag.Flag) { channelSet = channelSet || f.Name == "channel" })
		if channelSet || observation != nil {
			return finish(withHelp(flags.Name(), errors.New("--dialog cannot be combined with --channel or --observation")))
		}
	}
	if args[0] == "search" {
		search.DialogID = dialog
		if err := output.validate(search.Limit); err != nil {
			return finish(err)
		}
		if output.Mode != "" {
			result, err := archivedb.SearchReduced(ctx, *path, search, output.Options)
			if err != nil {
				return finish(err)
			}
			return finish(inventory.WriteJSON(out, result))
		}
		result, err := archivedb.Search(ctx, *path, search)
		if err != nil {
			return finish(withHelp(flags.Name(), err))
		}
		return finish(inventory.WriteJSON(out, result))
	}
	if observation != nil {
		mixed := false
		flags.Visit(func(f *flag.Flag) { mixed = mixed || f.Name == "channel" || f.Name == "message" })
		if mixed {
			return finish(errors.New("--observation cannot be combined with --channel or --message"))
		}
		if args[0] == "extract" {
			return finish(archivedb.ExtractObservation(ctx, *path, *observation, out))
		}
		result, err := archivedb.ContextObservation(ctx, *path, *observation, before, after)
		if err != nil {
			return finish(err)
		}
		return finish(inventory.WriteJSON(out, result))
	}
	var channelID int64
	if dialog == "" {
		var err error
		channelID, err = archiveReadID(channel)
		if err != nil {
			return finish(err)
		}
	}
	if args[0] == "coverage" {
		coverage.ChannelID = channelID
		coverage.DialogID = dialog
		result, err := archivedb.Coverage(ctx, *path, coverage)
		if err != nil {
			return finish(err)
		}
		return finish(inventory.WriteJSON(out, result))
	}
	if args[0] == "extract" || args[0] == "context" {
		messageID, err := archiveID(message, "--message")
		if err != nil {
			return finish(err)
		}
		if args[0] == "extract" {
			if dialog != "" {
				return finish(archivedb.ExtractDialog(ctx, *path, dialog, messageID, out))
			}
			return finish(archivedb.Extract(ctx, *path, channelID, messageID, out))
		}
		var result archivedb.ContextResult
		if dialog != "" {
			result, err = archivedb.ContextDialog(ctx, *path, dialog, messageID, before, after)
		} else {
			result, err = archivedb.Context(ctx, *path, channelID, messageID, before, after)
		}
		if err != nil {
			return finish(err)
		}
		return finish(inventory.WriteJSON(out, result))
	}
	var view archivedb.View
	var err error
	if dialog != "" {
		view, err = archivedb.ShowDialog(ctx, *path, dialog)
	} else {
		view, err = archivedb.Show(ctx, *path, channelID)
	}
	if err != nil {
		return finish(err)
	}
	return finish(inventory.WriteJSON(out, view))
}

func archiveWindowFlags(flags *flag.FlagSet, window *archivedb.Window) {
	flags.StringVar(&window.From, "from", "", "first local date (YYYY-MM-DD)")
	flags.StringVar(&window.To, "to", "", "last local date (YYYY-MM-DD)")
	flags.StringVar(&window.Timezone, "timezone", "", "IANA time zone for date bounds")
}

func runArchiveLive(ctx context.Context, command string, args []string, out, diagnostics io.Writer) (int, error) {
	var opts archivefetch.Options
	var backfill archivefetch.BackfillOptions
	flags := flag.NewFlagSet("archive "+command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&opts.DB, "db", "", "local archive SQLite file")
	flags.StringVar(&opts.Account, "account", "", "explicit gotd/cli user-session label")
	flags.StringVar(&opts.Config, "config", "", "gotd/cli YAML configuration file")
	flags.StringVar(&opts.Proxy, "proxy", os.Getenv("TG_PROXY"), "SOCKS5 proxy URL")
	flags.StringVar(&opts.Channel, "channel", "", "public broadcast channel username")
	if command == "fetch" || command == "update" {
		peerTypes := "channel or chat"
		if command == "fetch" {
			peerTypes = "channel, chat or user"
		}
		flags.Func("peer-type", "inventory peer type ("+peerTypes+")", func(value string) error {
			if value != "channel" && value != "chat" && !(command == "fetch" && value == "user") {
				return fmt.Errorf("--peer-type must be %s", peerTypes)
			}
			opts.PeerType = value
			return nil
		})
		flags.Func("peer-id", "positive decimal inventory peer ID", func(value string) error {
			if !inventory.ValidID(value) {
				return errors.New("--peer-id must be a positive decimal inventory ID")
			}
			opts.PeerID = value
			return nil
		})
	}
	if command == "backfill" || command == "recover" {
		flags.Func("channel-id", "expected positive decimal channel ID", func(value string) error {
			id, err := archiveID(value, "--channel-id")
			backfill.ChannelID = id
			return err
		})
		flags.Func("message", "positive decimal message ID (repeatable)", func(value string) error {
			id, err := archiveID(value, "--message")
			if err == nil {
				backfill.MessageIDs = append(backfill.MessageIDs, id)
			}
			return err
		})
	} else {
		flags.StringVar(&opts.From, "from", "", "first local date (YYYY-MM-DD)")
		flags.StringVar(&opts.To, "to", "", "last local date (YYYY-MM-DD)")
		flags.StringVar(&opts.Timezone, "timezone", "", "IANA time zone for date bounds")
	}
	flags.Func("expect-owner", "positive decimal user ID (required for typed fetch, typed update and backfill)", func(value string) error {
		if !inventory.ValidID(value) {
			return errors.New("--expect-owner must be a positive decimal inventory ID")
		}
		opts.ExpectedOwner = value
		return nil
	})
	sessionProfile := bindProfileFlags(flags, &opts.Account, &opts.Config, &opts.ExpectedOwner)
	timeout := flags.Duration("timeout", 5*time.Minute, "command time budget")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeHelp(out, flags.Name())
		}
		return finish(withHelp(flags.Name(), err))
	}
	if flags.NArg() != 0 || *timeout <= 0 {
		return finish(fmt.Errorf("archive %s accepts flags only and requires a positive --timeout", command))
	}
	if opts.PeerType != "" || opts.PeerID != "" {
		var channelSet bool
		flags.Visit(func(f *flag.Flag) { channelSet = channelSet || f.Name == "channel" })
		if channelSet {
			return finish(errors.New("--channel cannot be combined with --peer-type or --peer-id"))
		}
	}
	if err := sessionProfile.resolve(true); err != nil {
		return finish(err)
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	if command == "backfill" || command == "recover" {
		backfill.Options = opts
		if command == "recover" {
			result, err := archiveRecover(ctx, backfill, diagnostics)
			if result != nil {
				err = errors.Join(err, inventory.WriteJSON(out, result))
			}
			return finish(err)
		}
		result, err := archivefetch.Backfill(ctx, backfill, diagnostics)
		if result != nil {
			err = errors.Join(err, inventory.WriteJSON(out, result))
		}
		return finish(err)
	}
	if command == "update" {
		result, err := archivefetch.Update(ctx, opts, diagnostics)
		var writeErr error
		if result != nil {
			writeErr = inventory.WriteJSON(out, result)
			if err == nil && writeErr == nil && len(result.Remaining) > 0 {
				return 2, nil
			}
		}
		if writeErr == nil && opts.PeerType != "" && errors.Is(err, archivefetch.ErrAccessDenied) {
			return 3, err
		}
		return finish(errors.Join(err, writeErr))
	}
	result, err := archivefetch.Fetch(ctx, opts, diagnostics)
	if errors.Is(err, archivefetch.ErrAccessDenied) && opts.PeerType != "" {
		return 3, err
	}
	if err != nil {
		return finish(err)
	}
	return finish(inventory.WriteJSON(out, result))
}

func archiveReadID(value string) (int64, error) {
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || !archivedb.ValidArchiveID(id) || strconv.FormatInt(id, 10) != value {
		return 0, errors.New("--channel must be a signed decimal archive ID")
	}
	return id, nil
}

func archiveID(value, option string) (int64, error) {
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != value {
		return 0, fmt.Errorf("%s must be a positive decimal ID", option)
	}
	return id, nil
}

var archiveRecover = archivefetch.Recover
