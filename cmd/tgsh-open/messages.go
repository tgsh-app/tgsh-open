package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/messagerecent"
)

const messagesUsage = `  tgsh-open messages recent --account LABEL --peer-type channel|chat|user --peer-id ID --limit N
                            [--expect-owner ID] [--proxy URL] [--config FILE] [--timeout DURATION]
` + messagesSendUsage + "\n" + messagesEditUsage

func runMessages(ctx context.Context, args []string, out, diagnostics io.Writer) (int, error) {
	help := func() (int, error) {
		_, err := fmt.Fprintln(out, messagesUsage)
		return finish(err)
	}
	if len(args) == 0 {
		return finish(errors.New("messages requires the recent, send, or edit subcommand"))
	}
	switch args[0] {
	case "help", "--help", "-h":
		return help()
	case "recent":
	case "send":
		return runMessagesSend(ctx, args[1:], os.Stdin, out)
	case "edit":
		return runMessagesEdit(ctx, args[1:], os.Stdin, out)
	default:
		return finish(fmt.Errorf("unknown messages command %q", args[0]))
	}
	flags := flag.NewFlagSet("messages recent", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var opts messagerecent.Options
	flags.StringVar(&opts.Account, "account", "", "explicit gotd/cli user-session label")
	flags.StringVar(&opts.PeerType, "peer-type", "", "channel, chat or user")
	flags.StringVar(&opts.PeerID, "peer-id", "", "positive decimal peer ID")
	flags.IntVar(&opts.Limit, "limit", 0, "number of recent messages (1 to 100)")
	flags.StringVar(&opts.Config, "config", "", "gotd/cli YAML configuration file")
	flags.StringVar(&opts.Proxy, "proxy", os.Getenv("TG_PROXY"), "SOCKS5 proxy URL")
	flags.Func("expect-owner", "positive decimal Telegram user ID", func(value string) error {
		if !inventory.ValidID(value) {
			return errors.New("must be a positive decimal user ID")
		}
		opts.ExpectedOwner = value
		return nil
	})
	timeout := flags.Duration("timeout", time.Minute, "time budget for the command")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return help()
		}
		return finish(err)
	}
	if flags.NArg() != 0 || *timeout <= 0 {
		return finish(errors.New("messages recent accepts flags only and requires a positive --timeout"))
	}

	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	observation, err := messagerecent.Read(ctx, opts, diagnostics)
	if err != nil {
		return finish(err)
	}
	return finish(inventory.WriteJSON(out, observation))
}
