package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/collector"
)

const folderEditUsage = `  tgsh-open folders edit --action include|exclude|restore --account LABEL --expect-owner ID
                         --folder ID --peer-type channel|chat|user --peer-id ID --plan DIR
                         [--confirm SHA256 | --from-plan DIR [--after-plan DIR]]
                         [--config FILE] [--proxy URL] [--timeout DURATION]`

const folderEditDetails = `Preview an explicit rule change for one peer in an existing ordinary folder.
Review the account, owner, folder ID, typed peer, observed rule and membership,
and expected rule. Repeat with --confirm and the SHA256 from the preview.
Each plan uses a new private directory outside the checkout. Confirmation
may send one update. Repeating the same confirmation only reads current state.

Restore preview needs --from-plan, the verified plan that saved the original rule.
If another verified edit followed, pass its plan as --after-plan to check the
current state. For confirmation, use the new restore plan and omit both source flags.
The original rule can be neither inclusion nor exclusion.

Checks compare the selected folder and its peer order before and after the
update. Telegram has no atomic conditional folder update. Edits that would
change the rule of a pinned target are refused. Default timeout is 5m.
Exit 0 for preview, confirmed or already_current, 1 for conflict or refusal,
and 2 for uncertain.`

func runFolderEdit(ctx context.Context, args []string, out io.Writer) (int, error) {
	if len(args) == 1 && args[0] == "help" {
		return writeHelp(out, "folders edit")
	}
	var opts collector.FolderEditOptions
	flags := flag.NewFlagSet("folders edit", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&opts.Action, "action", "", "include, exclude or restore")
	flags.StringVar(&opts.Account, "account", "", "explicit gotd/cli user-session label")
	flags.StringVar(&opts.ExpectedOwner, "expect-owner", "", "expected Telegram user ID")
	flags.Func("folder", "ordinary folder ID", func(value string) error {
		id, err := strconv.ParseInt(value, 10, 32)
		if err != nil || id <= 0 || strconv.FormatInt(id, 10) != value || opts.FolderID != 0 {
			return errors.New("provide one positive decimal folder ID")
		}
		opts.FolderID = int(id)
		return nil
	})
	flags.StringVar(&opts.Peer.PeerType, "peer-type", "", "channel, chat or user")
	flags.StringVar(&opts.Peer.PeerID, "peer-id", "", "positive decimal peer ID")
	flags.StringVar(&opts.PlanPath, "plan", "", "private plan directory outside the checkout")
	flags.StringVar(&opts.FromPlan, "from-plan", "", "verified plan with the original rule")
	flags.StringVar(&opts.AfterPlan, "after-plan", "", "latest verified plan for the same target")
	flags.StringVar(&opts.Config, "config", "", "gotd/cli YAML configuration file")
	flags.StringVar(&opts.Proxy, "proxy", os.Getenv("TG_PROXY"), "SOCKS5 proxy URL")
	timeout := flags.Duration("timeout", 5*time.Minute, "network time budget")
	flags.Func("confirm", "confirmation SHA256 from the preview", func(value string) error {
		if value == "" || opts.Confirmation != "" {
			return errors.New("provide one confirmation SHA256")
		}
		opts.Confirmation = value
		return nil
	})
	sessionProfile := bindProfileFlags(flags, &opts.Account, &opts.Config, &opts.ExpectedOwner)
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeHelp(out, flags.Name())
		}
		return finish(errors.New("invalid folder edit flags; see tgsh-open folders edit --help"))
	}
	if flags.NArg() != 0 || *timeout <= 0 {
		return finish(errors.New("folders edit accepts flags only and requires a positive --timeout"))
	}
	if err := sessionProfile.resolve(true); err != nil {
		return finish(err)
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	result, err := collector.EditFolder(ctx, opts)
	if err != nil {
		return finish(err)
	}
	if err := inventory.WriteJSON(out, result); err != nil {
		return finish(err)
	}
	switch result.Status {
	case "preview", "confirmed", "already_current":
		return 0, nil
	case "uncertain":
		return 2, nil
	default:
		return 1, nil
	}
}
