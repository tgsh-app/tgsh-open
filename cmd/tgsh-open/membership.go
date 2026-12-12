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
	"github.com/tgsh-app/tgsh-open/internal/membership"
)

const membershipUsage = `  tgsh-open membership join --account LABEL --expect-owner ID --username USERNAME --plan DIR
                            [--confirm SHA256] [--config FILE] [--proxy URL] [--timeout DURATION]
  tgsh-open membership join-invite --account LABEL --expect-owner ID --plan DIR
                                   (--invite-file FILE | --confirm SHA256)
                                   [--config FILE] [--proxy URL] [--timeout DURATION]
` + membershipLeaveUsage

const membershipHelp = membershipUsage + `

Use join for one public channel or supergroup. Review the account, owner, peer
ID, peer type, title and current membership in the preview. An inconclusive
membership check shows unknown. Repeat with the preview's --confirm token to
recheck membership before any join attempt.

Use join-invite for one private invite. For preview put the HTTPS Telegram link
in an owner-only regular file and supply its path via --invite-file. The plan
keeps the link as a secret. For confirmation use --confirm with the same plan.
When Telegram omits the peer ID, identity is invite_bound and the preview shows
the title and kind returned for that exact saved invite. Paid invitations stop
at preview or preflight.

Each new plan directory must be on a local Unix filesystem. Keep it private and
intact. The first matching confirmation may make one join attempt. Repeating
that confirmation only checks participation and any saved Telegram reply.
Compare complete Telegram collections with db import and db diff to verify the
local inventory. Exit 0 for preview, joined, already_member or requested, 1 for
refusal or error, and 2 for uncertain. Default timeout is 1m. TG_PROXY and the
account configuration provide proxy defaults.

` + membershipLeaveDetails

func runMembership(ctx context.Context, args []string, out io.Writer) (int, error) {
	if len(args) == 1 && (args[0] == "help" || args[0] == "--help" || args[0] == "-h") {
		_, err := fmt.Fprintln(out, membershipHelp)
		return finish(err)
	}
	if len(args) > 0 && args[0] == "leave" {
		return runMembershipLeave(ctx, args[1:], out)
	}
	if len(args) == 0 || (args[0] != "join" && args[0] != "join-invite") {
		return finish(errors.New("use tgsh-open membership help"))
	}
	opts := membership.Options{Private: args[0] == "join-invite"}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&opts.Account, "account", "", "explicit gotd/cli user-session label")
	flags.StringVar(&opts.ExpectedOwner, "expect-owner", "", "expected Telegram user ID")
	flags.StringVar(&opts.PlanPath, "plan", "", "private plan directory")
	flags.StringVar(&opts.Config, "config", "", "gotd/cli YAML configuration file")
	flags.StringVar(&opts.Proxy, "proxy", os.Getenv("TG_PROXY"), "SOCKS5 proxy URL")
	targetFlag, description, selected := "username", "public Telegram username", &opts.Username
	if opts.Private {
		targetFlag, description, selected = "invite-file", "private file containing the invite link", &opts.InviteFile
	}
	flags.Func(targetFlag, description, func(value string) error {
		if value == "" || *selected != "" {
			return errors.New("choose one join target")
		}
		*selected = value
		return nil
	})
	flags.Func("confirm", "confirmation SHA256 from the preview", func(value string) error {
		if value == "" || opts.Confirmation != "" {
			return errors.New("provide one confirmation SHA256")
		}
		opts.Confirmation = value
		return nil
	})
	timeout := flags.Duration("timeout", time.Minute, "network time budget")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, err := fmt.Fprintln(out, membershipHelp)
			return finish(err)
		}
		// Flag errors may quote unexpected arguments, including an invite.
		return finish(errors.New("invalid membership flags; see tgsh-open membership help"))
	}
	if flags.NArg() != 0 || *timeout <= 0 {
		return finish(errors.New("membership accepts flags only and requires a positive --timeout"))
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	result, err := membership.Join(ctx, opts)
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
