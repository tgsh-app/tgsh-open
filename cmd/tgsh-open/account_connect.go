package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

const accountConnectUsage = `  tgsh-open account connect --account LABEL [--expect-owner ID] [--config FILE] [--proxy URL]
  tgsh-open account connect --account LABEL --online [--expect-owner ID] [--config FILE] [--proxy URL]`

const sessionProxyHelp = `SOCKS5 settings come from --proxy, then nonempty TG_PROXY, then the selected
account's YAML. With no proxy selected, the connection is direct. --proxy=
skips TG_PROXY and uses the YAML setting. A malformed selected URL returns
proxy_invalid. Accepted schemes are socks5:// and socks5h://, with a host and port.`

const accountConnectDetails = `Check one existing file-backed gotd/cli user session with a single Telegram identity read.
With --online, this uses the Telegram API and reuses the selected session without sign-in.
` + telegramIdentityHelp + `
Without --online, the command only checks local prerequisites and returns
online_required when they pass. With --online, it can connect for up to 1m.
Both modes are noninteractive. --expect-owner takes a positive decimal
Telegram user ID. Pass --config FILE to select a different YAML.
` + sessionProxyHelp + `

JSON includes status and next_step. Only verified includes owner_user_id and
exits 0. Other statuses exit 1. FloodWait includes retry_after_seconds.
For a reusable session name, pass the verified ID to profile add --expect-owner.`

type accountConnectReport struct {
	gotdconfig.ConnectResult
	NextStep string `json:"next_step"`
}

var accountConnectNextSteps = map[string]string{
	"invalid_arguments": "Run tgsh-open account connect --help for the supported options and owner ID format.",
	"config_empty":      "Pass a populated gotd/cli YAML with --config FILE.",
	"online_required":   "Local checks passed. Add --online to verify this session with Telegram.",
	"verified":          "Use the same account, configuration and proxy with collect. Pass owner_user_id as --expect-owner.",
	"owner_mismatch":    "Check the selected label and expected Telegram user ID before retrying.",
	"session_revoked":   "Choose an existing authorized gotd/cli user session.",
	"flood_wait":        "Wait at least retry_after_seconds before trying again.",
	"timeout":           "The identity check timed out. Check Telegram connectivity and, if selected, proxy reachability.",
	"interrupted":       "Run the check again when ready.",
	"connection_failed": "Run tgsh-open doctor with the same session and proxy options. If it reports ready, check network and proxy reachability before retrying.",
}

func runAccountConnect(ctx context.Context, args []string, out io.Writer) (int, error) {
	flags := flag.NewFlagSet("account connect", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var opts gotdconfig.ConnectOptions
	flags.StringVar(&opts.Account, "account", "", "explicit gotd/cli user-session label")
	flags.StringVar(&opts.Config, "config", "", "gotd/cli YAML configuration file")
	flags.StringVar(&opts.Proxy, "proxy", os.Getenv("TG_PROXY"), "SOCKS5 proxy URL")
	flags.BoolVar(&opts.Online, "online", false, "allow a read-only Telegram request")
	flags.Func("expect-owner", "optional positive decimal Telegram user ID", func(value string) error {
		if value == "" {
			return errors.New("empty expected owner")
		}
		opts.ExpectedOwner = value
		return nil
	})
	sessionProfile := bindProfileFlags(flags, &opts.Account, &opts.Config, &opts.ExpectedOwner)

	result := gotdconfig.ConnectResult{Status: "invalid_arguments"}
	nextStep := accountConnectNextSteps[result.Status]
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return writeHelp(out, flags.Name())
	}
	if err == nil && flags.NArg() == 0 {
		if err := sessionProfile.resolve(true); err != nil {
			nextStep = profileSelectionNextStep
		} else {
			result = gotdconfig.Connect(ctx, opts)
			nextStep = accountConnectNextSteps[result.Status]
		}
	}
	if nextStep == "" {
		nextStep = doctorNextSteps[gotdconfig.LocalStatus(result.Status)]
	}
	if err := inventory.WriteJSON(out, accountConnectReport{ConnectResult: result, NextStep: nextStep}); err != nil {
		return finish(err)
	}
	if result.Status == "verified" {
		return 0, nil
	}
	return 1, nil
}
