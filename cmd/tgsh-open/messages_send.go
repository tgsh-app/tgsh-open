package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/messagerecent"
)

const messagesSendUsage = `  tgsh-open messages send --account LABEL --expect-owner ID --peer-type user --peer-id ID --plan DIR
                          [--config FILE] [--proxy URL] [--timeout DURATION] < TEXT_FILE
  tgsh-open messages send --account LABEL --expect-owner ID --peer-type user --peer-id ID --plan DIR
                          --confirm SHA256 [--config FILE] [--proxy URL] [--timeout DURATION]
  tgsh-open messages send --account LABEL --expect-owner ID --peer-type user --peer-id ID --plan DIR --cancel`

const messagesSendDetails = `Preview reads up to 4096 UTF-8 characters from stdin, verifies the owner and dialog, and saves a
private plan in a new directory on a local Unix filesystem. Review owner_user_id, peer, and text
in the JSON, then pass its confirmation as --confirm. Use your own user ID for Saved Messages.
--cancel closes a pending plan offline.

Use the same plan directory and keep its files intact. After a send attempt, repeating --confirm
can only check the result. Verification reads up to 50 recent entries. An exact history match
without a correlated Telegram message ID remains uncertain. Check the recipient's official app.
One private dialog and one text only. No attachments, groups, or paid sends. Default timeout is 1m.
TG_PROXY and the account configuration provide proxy defaults. Exit 0 for preview, cancellation,
or confirmation, 2 for uncertain, and 1 for refusal or error.`

func runMessagesSend(ctx context.Context, args []string, input io.Reader, out io.Writer) (int, error) {
	flags := flag.NewFlagSet("messages send", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var opts messagerecent.SendOptions
	flags.StringVar(&opts.Account, "account", "", "explicit gotd/cli user-session label")
	flags.StringVar(&opts.ExpectedOwner, "expect-owner", "", "expected Telegram user ID")
	flags.StringVar(&opts.PeerType, "peer-type", "", "user")
	flags.StringVar(&opts.PeerID, "peer-id", "", "positive decimal user ID")
	flags.StringVar(&opts.PlanPath, "plan", "", "private plan directory")
	flags.StringVar(&opts.Config, "config", "", "gotd/cli YAML configuration file")
	flags.StringVar(&opts.Proxy, "proxy", os.Getenv("TG_PROXY"), "SOCKS5 proxy URL")
	flags.Func("confirm", "confirmation SHA256 from the preview", func(value string) error {
		if value == "" {
			return errors.New("confirmation SHA256 is required")
		}
		opts.Confirmation = value
		return nil
	})
	flags.BoolVar(&opts.Cancel, "cancel", false, "cancel an unattempted plan offline")
	sessionProfile := bindProfileFlags(flags, &opts.Account, &opts.Config, &opts.ExpectedOwner)
	timeout := flags.Duration("timeout", time.Minute, "network time budget")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeHelp(out, flags.Name())
		}
		return finish(withHelp(flags.Name(), err))
	}
	if flags.NArg() != 0 || *timeout <= 0 {
		return finish(errors.New("messages send accepts flags only and requires a positive --timeout"))
	}
	if err := sessionProfile.resolve(!opts.Cancel); err != nil {
		return finish(err)
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	result, err := messagerecent.Send(ctx, opts, input)
	if err != nil {
		return finish(err)
	}
	if err := inventory.WriteJSON(out, result); err != nil {
		return finish(err)
	}
	switch result.Status {
	case "refused":
		return 1, nil
	case "uncertain":
		return 2, nil
	default:
		return 0, nil
	}
}
