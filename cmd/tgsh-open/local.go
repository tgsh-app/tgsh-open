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
	Status   gotdconfig.LocalStatus `json:"status"`
	NextStep string                 `json:"next_step"`
}

var doctorNextSteps = map[gotdconfig.LocalStatus]string{
	gotdconfig.LocalReady:              "Files and application ID are usable locally. To connect, run tgsh-open collect with the same --account and --config options.",
	gotdconfig.LocalInvalidAccount:     "Pass one explicit gotd/cli user-session label to --account, for example --account default.",
	gotdconfig.LocalConfigMissing:      "Run tg init to create a gotd/cli configuration or pass your existing configuration with --config FILE.",
	gotdconfig.LocalConfigUnreadable:   "Check permissions or pass a readable gotd/cli YAML file with --config FILE.",
	gotdconfig.LocalConfigInvalid:      "Correct the gotd/cli YAML or pass a valid configuration with --config FILE.",
	gotdconfig.LocalAccountUnknown:     "Choose default or a user-session label from the configuration's accounts section.",
	gotdconfig.LocalSessionUnsupported: "Sign in with tg --account=LABEL login to create a file-backed user session. On macOS, set keychain: false before signing in.",
	gotdconfig.LocalSessionMissing:     "Run tg --account=LABEL login for the selected configuration. The user session file belongs beside the YAML.",
	gotdconfig.LocalSessionUnreadable:  "Check that the selected gotd/cli session is a readable regular file beside the YAML.",
	gotdconfig.LocalSessionInvalid:     "Sign in with gotd/cli to create a supported user session file for the selected label.",
	gotdconfig.LocalAppIDInvalid:       "Set a positive 32-bit app_id in the gotd/cli YAML or provide APP_ID.",
}

func runDoctor(ctx context.Context, args []string, out io.Writer) (int, error) {
	flags := flag.NewFlagSet("doctor", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	label := flags.String("account", "", "explicit gotd/cli user-session label")
	config := flags.String("config", "", "gotd/cli YAML configuration file")
	sessionProfile := bindProfileFlags(flags, label, config, nil)

	report := doctorReport{Status: "invalid_arguments", NextStep: "Run tgsh-open doctor --help for the supported options."}
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return writeHelp(out, "doctor")
	}
	if err == nil && flags.NArg() == 0 {
		if err := sessionProfile.resolve(true); err != nil {
			return finish(err)
		}
		report.Status = gotdconfig.CheckLocal(ctx, *config, *label)
		report.NextStep = doctorNextSteps[report.Status]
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
