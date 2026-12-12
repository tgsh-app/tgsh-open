package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/membership"
)

const membershipLeaveUsage = `  tgsh-open membership leave --account LABEL --expect-owner ID --peer-type channel|chat --peer-id ID --plan DIR
                             [--invite-file FILE] [--confirm SHA256 [--accept-no-return]]
                             [--config FILE] [--proxy URL] [--timeout DURATION]`

const membershipLeaveDetails = `Use leave for one broadcast channel, supergroup (channel), or basic group (chat).
Use the positive peer ID from collect and a private plan outside the checkout.
Review the preview's owner, typed peer ID, membership and return_evidence.
A verified public username or exact invite is evidence of a route back.
Telegram may require approval or invalidate the route later.

If you supply an owner-only --invite-file for preview, pass it again with
--confirm. If the preview requires_no_return_consent, add --accept-no-return
only after deciding to proceed with no verified way back.
The first matching confirmation with all required flags can attempt one leave.
Repeat the same confirmation after an interruption to check participation.
If Telegram no longer grants access, the participation result can be unknown.
Exit 0 for preview, left or already_left, 1 for refusal or error, and 2 for
uncertain. Default timeout is 1m. TG_PROXY and the account configuration
provide proxy defaults. Refresh inventory with collect, db import and db diff.`

func runMembershipLeave(ctx context.Context, args []string, out io.Writer) (int, error) {
	var opts membership.LeaveOptions
	flags := flag.NewFlagSet("membership leave", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	for _, field := range []struct {
		name        string
		destination *string
	}{
		{"account", &opts.Account},
		{"expect-owner", &opts.ExpectedOwner},
		{"peer-type", &opts.PeerType},
		{"peer-id", &opts.PeerID},
		{"plan", &opts.PlanPath},
		{"invite-file", &opts.InviteFile},
		{"confirm", &opts.Confirmation},
	} {
		flags.Func(field.name, "", func(value string) error {
			if value == "" || *field.destination != "" {
				return errors.New("provide one nonempty value")
			}
			*field.destination = value
			return nil
		})
	}
	flags.StringVar(&opts.Config, "config", "", "gotd/cli YAML configuration file")
	flags.StringVar(&opts.Proxy, "proxy", os.Getenv("TG_PROXY"), "SOCKS5 proxy URL")
	flags.BoolVar(&opts.AcceptNoReturn, "accept-no-return", false, "consent to leaving with no verified return route")
	sessionProfile := bindProfileFlags(flags, &opts.Account, &opts.Config, &opts.ExpectedOwner)
	timeout := flags.Duration("timeout", time.Minute, "network time budget")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeHelp(out, flags.Name())
		}
		return finish(errors.New("invalid leave flags, see tgsh-open membership leave --help"))
	}
	if flags.NArg() != 0 || *timeout <= 0 {
		return finish(errors.New("membership leave accepts flags only and requires a positive --timeout"))
	}
	if err := sessionProfile.resolve(true); err != nil {
		return finish(err)
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	result, err := membership.Leave(ctx, opts)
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
