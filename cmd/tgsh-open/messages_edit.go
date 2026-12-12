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

const messagesEditUsage = `  tgsh-open messages edit --account LABEL --expect-owner ID --peer-type user --peer-id ID --message-id ID
                          --plan DIR [--config FILE] [--proxy URL] [--timeout DURATION] < EDIT_JSON
  tgsh-open messages edit --account LABEL --expect-owner ID --peer-type user --peer-id ID --message-id ID
                          --plan DIR --confirm SHA256 [--config FILE] [--proxy URL] [--timeout DURATION]`

const messagesEditDetails = `Preview reads expected_old_text and replacement_text from one JSON object on stdin.
It checks the selected owner, dialog, message ID, author and exact old text before
saving a private plan. Review plan.json and pass the preview SHA256 to confirm.
Use your own user ID for Saved Messages. Texts are excluded from command output.

Confirmation checks the target again before editing and reads back the same ID.
Keep the original plan intact. Once an edit attempt is recorded, repeat that
plan's confirmation to read the current result. The plan permits one edit attempt.
Default timeout is 1m. TG_PROXY and the account configuration provide proxy defaults.
Exit 0 for preview or confirmed, 1 for refusal or error, and 2 for uncertain.`

func runMessagesEdit(ctx context.Context, args []string, input io.Reader, out io.Writer) (int, error) {
	flags := flag.NewFlagSet("messages edit", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var opts messagerecent.EditOptions
	flags.StringVar(&opts.Account, "account", "", "explicit gotd/cli user-session label")
	flags.StringVar(&opts.ExpectedOwner, "expect-owner", "", "expected Telegram user ID")
	flags.StringVar(&opts.PeerType, "peer-type", "", "user")
	flags.StringVar(&opts.PeerID, "peer-id", "", "positive decimal user ID")
	flags.StringVar(&opts.MessageID, "message-id", "", "positive decimal message ID")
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
	sessionProfile := bindProfileFlags(flags, &opts.Account, &opts.Config, &opts.ExpectedOwner)
	timeout := flags.Duration("timeout", time.Minute, "network time budget")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeHelp(out, flags.Name())
		}
		return finish(withHelp(flags.Name(), err))
	}
	if flags.NArg() != 0 || *timeout <= 0 {
		return finish(errors.New("messages edit accepts flags only and requires a positive --timeout"))
	}
	if err := sessionProfile.resolve(true); err != nil {
		return finish(err)
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	result, err := messagerecent.Edit(ctx, opts, input)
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
