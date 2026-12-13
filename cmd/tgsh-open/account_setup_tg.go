package main

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/hex"
	"errors"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"

	"github.com/mattn/go-isatty"
	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

const accountSetupTGUsage = `  tgsh-open account setup-tg --account LABEL [--config FILE] [--tg ABSOLUTE_PATH] [--login]`

const accountSetupTGDetails = `Assist with one label in an existing gotd/cli configuration.
` + telegramIdentityHelp + `
The default is a local dry run and works without a terminal. Use account list
to choose a label. For a ready session, see account connect --online and profile add.
For a label with no user session, discover tg on PATH or select --tg ABSOLUTE_PATH.
Compatibility requires Go build metadata for github.com/gotd/cli v0.12.1,
main path github.com/gotd/cli/cmd/tg. Metadata provides no proof of trust.
Choose an executable you trust and pass both --tg ABSOLUTE_PATH and --login
to allow one foreground child with arguments --config=FILE --account=LABEL login.
The external client connects to Telegram, displays QR/2FA on stderr and writes
its session. It controls its own requests and file writes. Keep stdin and stderr
on a terminal. Child stdout is discarded because it contains account data.
TG_PROXY is preserved. Other TG_* variables and DEBUG are removed for the child.
Ctrl+C cancels the attempt. Inspect local files and Telegram Devices after an
interruption. Run a dry check before deciding on another attempt.
The assistant reads application credentials only from YAML or APP_ID/APP_HASH.
For missing APP_ID, use a known correct application ID, or create a separate
session with your own credentials. Run account login --help for that flow.
JSON includes status and next_step, plus login_command as an argument array
when a compatible executable is found. Exit 0 means ready or login_available.
Other statuses exit 1. Local readiness still needs an online owner check.`

const setupTGAppIDGuidance = "Provide a known correct positive 32-bit application ID through APP_ID for tgsh-open, with APP_HASH when needed. If you do not know it, obtain your own Telegram application ID/hash and create a separate session and configuration, or see tgsh-open account login --help. Changing app_id in existing YAML changes the session filename. Embedded application credentials are not inspected."

const setupTGConnectGuidance = "Run tgsh-open account connect --account LABEL --config FILE --online --expect-owner ID with your expected Telegram user ID, then tgsh-open profile add NAME --account LABEL --config FILE --expect-owner ID."

type setupTGReport struct {
	Status        string   `json:"status"`
	NextStep      string   `json:"next_step"`
	Executable    string   `json:"executable,omitempty"`
	Version       string   `json:"version,omitempty"`
	LoginCommand  []string `json:"login_command,omitempty"`
	AppIDRequired bool     `json:"app_id_required,omitempty"`
}

type setupTGOptions struct {
	account, config, executable string
	login                       bool
}

type setupTGDependencies struct {
	lookPath  func(string) (string, error)
	buildInfo func(string) (*debug.BuildInfo, error)
	terminal  func(*os.File) bool
	login     func(context.Context, string, []string, *os.File, *os.File) error
}

func runAccountSetupTG(ctx context.Context, args []string, stdin *os.File, out, diagnostics io.Writer) (int, error) {
	return runSetupTG(ctx, args, stdin, out, diagnostics, setupTGDependencies{
		lookPath:  exec.LookPath,
		buildInfo: readSetupTGBuildInfo,
		terminal:  func(f *os.File) bool { return f != nil && isatty.IsTerminal(f.Fd()) },
		login:     setupTGChild,
	})
}

func runSetupTG(ctx context.Context, args []string, stdin *os.File, out, diagnostics io.Writer, deps setupTGDependencies) (int, error) {
	flags := flag.NewFlagSet("account setup-tg", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var opts setupTGOptions
	flags.StringVar(&opts.account, "account", "", "one explicit gotd/cli user-session label")
	flags.StringVar(&opts.config, "config", "", "existing gotd/cli YAML configuration file")
	flags.StringVar(&opts.executable, "tg", "", "absolute path to an executable you trust")
	flags.BoolVar(&opts.login, "login", false, "allow one foreground tg login for a label with no user session")
	for _, name := range []string{"account", "config", "tg"} {
		rejectConflictingFlags(flags.Lookup(name))
	}
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return writeHelp(out, flags.Name())
	}
	if err != nil || flags.NArg() != 0 || !gotdconfig.ValidUserLabel(opts.account) ||
		(opts.executable != "" && !filepath.IsAbs(opts.executable)) {
		return writeSetupTGReport(out, setupTGReport{Status: "invalid_arguments",
			NextStep: "Run tgsh-open account setup-tg --help. Choose one explicit --account LABEL and use an absolute path for --tg."})
	}
	if opts.config == "" {
		opts.config, err = gotdconfig.DefaultConfigPath()
	}
	if err == nil {
		opts.config, err = filepath.Abs(opts.config)
	}
	if err != nil {
		return writeSetupTGReport(out, setupTGReport{Status: "config_unreadable", NextStep: doctorNextSteps[gotdconfig.LocalConfigUnreadable]})
	}
	return writeSetupTGReport(out, prepareSetupTG(ctx, opts, stdin, diagnostics, deps))
}

func writeSetupTGReport(out io.Writer, report setupTGReport) (int, error) {
	if report.AppIDRequired && !strings.Contains(report.NextStep, setupTGAppIDGuidance) {
		report.NextStep += " " + setupTGAppIDGuidance
	}
	if err := inventory.WriteJSON(out, report); err != nil {
		return finish(err)
	}
	if report.Status == "ready" || report.Status == "login_available" {
		return 0, nil
	}
	return 1, nil
}

func setupTGLocalReport(ctx context.Context, opts setupTGOptions) setupTGReport {
	if ctx.Err() != nil {
		return setupTGReport{Status: "interrupted", NextStep: "Inspect the selected session locally with account setup-tg before deciding on another login attempt."}
	}
	status := gotdconfig.CheckLocal(ctx, opts.config, opts.account)
	report := setupTGReport{Status: string(status), NextStep: doctorNextSteps[status]}
	switch status {
	case gotdconfig.LocalReady:
		report.NextStep = setupTGConnectGuidance
	case gotdconfig.LocalAppIDInvalid:
		report.AppIDRequired = true
		report.NextStep = setupTGAppIDGuidance
	case gotdconfig.LocalSessionMissing:
		report.Status = "login_available"
		report.NextStep = "Choose an executable you trust. Pass --tg ABSOLUTE_PATH and --login to allow one external login for this unused label."
	case gotdconfig.LocalAccountUnknown:
		report.NextStep = "Use tgsh-open account list --config FILE to choose a configured label. Prepare a new named label in the existing gotd/cli YAML yourself before requesting login."
	case gotdconfig.LocalSessionUnsupported:
		report.NextStep = "Choose a file-backed user account. Bot login is unsupported. On macOS, use a separate configuration with keychain: false and a new label for file storage."
	case gotdconfig.LocalSessionInvalid, gotdconfig.LocalSessionUnreadable:
		report.NextStep = "Inspect the existing session and its permissions, or choose another configured label. " + setupTGConnectGuidance
	}
	return report
}

func prepareSetupTG(ctx context.Context, opts setupTGOptions, stdin *os.File, diagnostics io.Writer, deps setupTGDependencies) setupTGReport {
	report := setupTGLocalReport(ctx, opts)
	if report.Status != "login_available" {
		if opts.login && (report.Status == "ready" || report.Status == "app_id_invalid" ||
			report.Status == "session_invalid" || report.Status == "session_unreadable") {
			report.Status = "session_exists"
		}
		return report
	}
	// Select reuses the upstream session filename rules. APP_ID affects the
	// reader's credentials, while the filename always uses the YAML value.
	account, _, err := gotdconfig.Select(opts.config, opts.account)
	if err != nil {
		return setupTGReport{Status: "config_changed", NextStep: "Run a fresh local dry check after reviewing the configuration."}
	}
	if _, _, err := account.Credentials(); err != nil {
		report.AppIDRequired = true
	}
	// Also guard files from a previous app_id, invalid files, and dangling
	// symlinks. A missing current filename alone does not make a label new.
	if status := setupTGUnusedLabel(opts.config, opts.account); status != "" {
		report.Status = status
		report.NextStep = "Inspect existing files for this label or choose a new configured label. " + setupTGConnectGuidance
		return report
	}
	configBefore, err := os.ReadFile(opts.config)
	if err != nil {
		return setupTGReport{Status: "config_unreadable", NextStep: doctorNextSteps[gotdconfig.LocalConfigUnreadable]}
	}
	executable := opts.executable
	if executable == "" {
		executable, err = deps.lookPath("tg")
	}
	if err != nil || executable == "" {
		report.Status = "tg_missing"
		report.NextStep = "Install a trusted gotd/cli v0.12.1 executable separately, then select it with --tg ABSOLUTE_PATH. An existing locally usable session can be connected without tg."
		return report
	}
	executable, err = filepath.Abs(executable)
	if err != nil || !setupTGCompatible(executable, deps.buildInfo) {
		report.Status = "tg_incompatible"
		report.NextStep = "Select a trusted native gotd/cli v0.12.1 executable with module and main-path build metadata and check executable permissions. Run a local dry check with --tg ABSOLUTE_PATH."
		return report
	}
	report.Executable, report.Version = executable, "v0.12.1"
	childArgs := []string{"--config=" + opts.config, "--account=" + opts.account, "login"}
	report.LoginCommand = append([]string{executable}, childArgs...)
	if ctx.Err() != nil {
		return setupTGLocalReport(ctx, opts)
	}
	if !opts.login {
		return report
	}
	if opts.executable == "" {
		report.Status = "trust_required"
		report.NextStep = "Review the discovered executable and choose a trusted one explicitly with --tg ABSOLUTE_PATH together with --login. Build metadata establishes compatibility only."
		return report
	}
	terminal, ok := diagnostics.(*os.File)
	if !ok || !deps.terminal(terminal) || !deps.terminal(stdin) {
		report.Status = "terminal_required"
		report.NextStep = "Keep stdin and stderr connected to a terminal for the external client's QR and 2FA flow, then explicitly request login when ready."
		return report
	}
	// Serialize cooperating assistants and recheck after all preparation.
	// Other clients must be kept idle while the external login is active.
	lockPath := filepath.Join(filepath.Dir(opts.config), ".tgsh-open-setup-tg.lock")
	lock, err := os.OpenFile(lockPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		report.Status = "login_locked"
		report.NextStep = "Check directory permissions and any active setup-tg process. After a forced stop, inspect the session and remove a stale .tgsh-open-setup-tg.lock only when no login is running."
		return report
	}
	_ = lock.Close()
	defer os.Remove(lockPath)
	configNow, err := os.ReadFile(opts.config)
	if err != nil || !bytes.Equal(configBefore, configNow) {
		return setupTGReport{Status: "config_changed", NextStep: "Run a fresh local dry check after reviewing the configuration."}
	}
	current := setupTGLocalReport(ctx, opts)
	if current.Status != "login_available" {
		if current.Status == "ready" || current.Status == "app_id_invalid" {
			current.Status = "session_exists"
		}
		return current
	}
	if status := setupTGUnusedLabel(opts.config, opts.account); status != "" {
		return setupTGReport{Status: status, NextStep: "Inspect the session locally before deciding on another attempt. " + setupTGConnectGuidance}
	}
	// Only the explicitly requested, terminal-checked interactive path gets a notice.
	_, _ = io.WriteString(terminal, telegramConnectionNotice+externalLoginNotice)
	if err := deps.login(ctx, executable, childArgs, stdin, terminal); err != nil {
		if ctx.Err() != nil {
			return setupTGLocalReport(ctx, opts)
		}
		report.Status = "login_failed"
		report.NextStep = "The external login stopped. Inspect the selected local files with account setup-tg and check Telegram Devices before deciding on another attempt."
		return report
	}
	report = setupTGLocalReport(ctx, opts)
	if report.Status == "login_available" {
		report.Status = "login_incomplete"
		report.NextStep = "The external client exited without a usable selected session. Inspect its terminal output and local files before deciding on another attempt."
	}
	return report
}

func setupTGUnusedLabel(config, label string) string {
	entries, err := os.ReadDir(filepath.Dir(config))
	if err != nil {
		return "session_unreadable"
	}
	prefix := "gotd.session." + label + ".user."
	if runtime.GOOS == "windows" {
		prefix = strings.ToLower(prefix)
	}
	for _, entry := range entries {
		name := entry.Name()
		if runtime.GOOS == "windows" {
			name = strings.ToLower(name)
		}
		if strings.HasPrefix(name, prefix) && strings.HasSuffix(name, ".json") {
			seed := strings.TrimSuffix(strings.TrimPrefix(name, prefix), ".json")
			if decoded, err := hex.DecodeString(seed); err == nil && len(decoded) == 16 {
				return "session_exists"
			}
		}
	}
	return ""
}

func readSetupTGBuildInfo(path string) (*debug.BuildInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("tg must be a regular executable file")
	}
	if _, err := exec.LookPath(path); err != nil {
		return nil, err
	}
	return buildinfo.ReadFile(path)
}

func setupTGCompatible(path string, read func(string) (*debug.BuildInfo, error)) bool {
	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".bat" || ext == ".cmd" {
		return false
	}
	info, err := read(path)
	return err == nil && info != nil && info.Path == "github.com/gotd/cli/cmd/tg" &&
		info.Main.Path == "github.com/gotd/cli" && info.Main.Version == "v0.12.1" && info.Main.Replace == nil
}

func setupTGChild(ctx context.Context, executable string, args []string, stdin, stderr *os.File) error {
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Stdin, cmd.Stderr = stdin, stderr
	// A nil Stdout uses the null device, keeping the client's account data private.
	cmd.Env = setupTGEnvironment(os.Environ())
	return cmd.Run()
}

func setupTGEnvironment(env []string) []string {
	filtered := make([]string, 0, len(env))
	for _, item := range env {
		key, _, _ := strings.Cut(item, "=")
		key = strings.ToUpper(key)
		if (strings.HasPrefix(key, "TG_") && key != "TG_PROXY") || key == "DEBUG" {
			continue
		}
		filtered = append(filtered, item)
	}
	return filtered
}
