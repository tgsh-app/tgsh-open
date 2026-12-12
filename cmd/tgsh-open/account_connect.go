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

const accountConnectUsage = `  tgsh-open account connect --account LABEL --online [--expect-owner ID] [--config FILE] [--proxy URL]`

const accountConnectDetails = `Check one existing file-backed gotd/cli user session with a single Telegram identity read.
Without --online, the command only checks local prerequisites. With --online,
the network budget is 1m. --expect-owner takes a positive decimal Telegram user ID.
Pass --config FILE to select a different YAML. SOCKS5 settings come from --proxy,
then TG_PROXY, then the selected account. --proxy= uses the account setting.
JSON includes status and next_step. Only verified includes owner_user_id and
exits 0. Other statuses exit 1. FloodWait includes retry_after_seconds.`

type accountConnectReport struct {
	gotdconfig.ConnectResult
	NextStep string `json:"next_step"`
}

var accountConnectNextSteps = map[string]string{
	"invalid_arguments": "Run tgsh-open account connect --help for the supported options and owner ID format.",
	"config_empty":      "Pass a populated gotd/cli YAML with --config FILE.",
	"proxy_invalid":     "Check the selected SOCKS5 settings or pass a valid --proxy URL.",
	"online_required":   "Local checks passed. Add --online to verify this session with Telegram.",
	"verified":          "Use the same account, configuration and proxy with collect. Pass owner_user_id as --expect-owner.",
	"owner_mismatch":    "Check the selected label and expected Telegram user ID before retrying.",
	"session_revoked":   "Choose an existing authorized gotd/cli user session.",
	"flood_wait":        "Wait at least retry_after_seconds before trying again.",
	"timeout":           "Check connectivity and proxy settings before trying again.",
	"interrupted":       "Run the check again when ready.",
	"connection_failed": "Check connectivity and run tgsh-open doctor with the same account and configuration.",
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
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return writeHelp(out, flags.Name())
	}
	if err == nil && flags.NArg() == 0 {
		if err := sessionProfile.resolve(true); err != nil {
			return finish(err)
		}
		result = gotdconfig.Connect(ctx, opts)
	}
	nextStep := accountConnectNextSteps[result.Status]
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
