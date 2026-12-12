package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"runtime/debug"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

// releaseVersion is set by the linker for a release build.
var releaseVersion string

func runVersion(args []string, out io.Writer) (int, error) {
	if len(args) != 0 {
		return finish(errors.New("run tgsh-open --version without additional arguments"))
	}
	info, _ := debug.ReadBuildInfo()
	return finish(inventory.WriteJSON(out, struct {
		Version string `json:"version"`
	}{buildVersion(info)}))
}

func buildVersion(info *debug.BuildInfo) string {
	if releaseVersion != "" {
		return releaseVersion
	}
	if info != nil && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "dev"
}

type doctorReport struct {
	Status        gotdconfig.LocalStatus   `json:"status"`
	NextStep      string                   `json:"next_step"`
	Privacy       *gotdconfig.LocalPrivacy `json:"privacy,omitempty"`
	TelegramOwner string                   `json:"telegram_owner,omitempty"`
}

var doctorNextSteps = map[gotdconfig.LocalStatus]string{
	gotdconfig.LocalReady:              "Local usability checks passed. To verify the Telegram user, run tgsh-open account connect --online with the same session and proxy options.",
	gotdconfig.LocalInvalidAccount:     "Use tgsh-open account list to find a label, then pass --account LABEL or select a local session profile.",
	gotdconfig.LocalConfigMissing:      "Pass an existing gotd/cli YAML with --config FILE. For a new session, see tgsh-open account login --help or account setup-tg --help.",
	gotdconfig.LocalConfigUnreadable:   "Check permissions or pass a readable gotd/cli YAML file with --config FILE.",
	gotdconfig.LocalConfigInvalid:      "Correct the gotd/cli YAML or pass a valid configuration with --config FILE.",
	gotdconfig.LocalAccountUnknown:     "Run tgsh-open account list with the same --config to discover user-session labels.",
	gotdconfig.LocalSessionUnsupported: "Choose a file-backed user session. For a new session, use account login or account setup-tg. External tg needs keychain: false for file storage on macOS.",
	gotdconfig.LocalSessionMissing:     "Keep the user session file beside its YAML. For an unused label, run account setup-tg without --login first, or see account login --help for a separate session.",
	gotdconfig.LocalSessionUnreadable:  "Check that the selected gotd/cli session is a readable regular file beside the YAML.",
	gotdconfig.LocalSessionInvalid:     "Check that the file belongs to this label and uses the gotd/cli user session format, or create a separate session with account login.",
	gotdconfig.LocalAppIDInvalid:       "Check the configured application ID and APP_ID. Use the correct positive 32-bit ID for this session. Changing app_id in YAML changes the expected session filename.",
	gotdconfig.LocalProxyInvalid:       "Check the selected --proxy, TG_PROXY or YAML proxy. Use a socks5:// or socks5h:// URL with a host and numeric port.",
}

const profileSelectionNextStep = "Run tgsh-open profile list to check local bindings and use the expected owner from the selected profile. To select a session directly, pass --account LABEL with its --config FILE."

func runDoctor(ctx context.Context, args []string, out io.Writer) (int, error) {
	flags := flag.NewFlagSet("doctor", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	label := flags.String("account", "", "explicit gotd/cli user-session label")
	config := flags.String("config", "", "gotd/cli YAML configuration file")
	proxy := flags.String("proxy", os.Getenv("TG_PROXY"), "SOCKS5 proxy URL")
	sessionProfile := bindProfileFlags(flags, label, config, nil)

	report := doctorReport{Status: "invalid_arguments", NextStep: "Run tgsh-open doctor --help for the supported options."}
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return writeHelp(out, "doctor")
	}
	if err == nil && flags.NArg() == 0 {
		if err := sessionProfile.resolve(true); err != nil {
			report.NextStep = profileSelectionNextStep
		} else {
			report.Status = gotdconfig.CheckLocalWithProxy(ctx, *config, *label, *proxy)
			report.NextStep = doctorNextSteps[report.Status]
			privacy := gotdconfig.CheckLocalPrivacy(*config, *label)
			report.Privacy = &privacy
			report.TelegramOwner = "not_checked"
		}
	}
	if err := inventory.WriteJSON(out, report); err != nil {
		return finish(err)
	}
	if report.Status == gotdconfig.LocalReady {
		return 0, nil
	}
	return 1, nil
}

func runAccount(ctx context.Context, args []string, out, diagnostics io.Writer) (int, error) {
	if len(args) == 0 {
		return finish(errors.New("choose a subcommand. Run tgsh-open account --help"))
	}
	switch args[0] {
	case "help", "--help", "-h":
		return writeHelp(out, "account")
	case "connect":
		return runAccountConnect(ctx, args[1:], out)
	case "setup-tg":
		return runAccountSetupTG(ctx, args[1:], os.Stdin, out, diagnostics)
	case "login":
		return runAccountLogin(ctx, args[1:], os.Stdin, out, diagnostics)
	case "list":
	default:
		return finish(errors.New("unknown account subcommand. Run tgsh-open account --help"))
	}

	flags := flag.NewFlagSet("account list", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	config := flags.String("config", "", "gotd/cli YAML configuration file")
	err := flags.Parse(args[1:])
	if errors.Is(err, flag.ErrHelp) {
		return writeHelp(out, flags.Name())
	}
	report := gotdconfig.LocalAccountList{Status: "invalid_arguments", Accounts: []gotdconfig.LocalAccount{}}
	if err == nil && flags.NArg() == 0 {
		report = gotdconfig.ListLocal(ctx, *config)
	}
	if err := inventory.WriteJSON(out, report); err != nil {
		return finish(err)
	}
	if report.Status == gotdconfig.LocalListOK {
		return 0, nil
	}
	return 1, nil
}
