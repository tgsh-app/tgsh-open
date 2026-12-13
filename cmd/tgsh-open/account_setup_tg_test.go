package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/crypto"
	"github.com/gotd/td/session"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

func setupTGTestBuildInfo() *debug.BuildInfo {
	return &debug.BuildInfo{
		Path:     "github.com/gotd/cli/cmd/tg",
		Main:     debug.Module{Path: "github.com/gotd/cli", Version: "v0.12.1"},
		Settings: []debug.BuildSetting{{Key: "-ldflags", Value: "synthetic-private-build-setting"}},
	}
}

func setupTGTestDependencies(t *testing.T) setupTGDependencies {
	t.Helper()
	return setupTGDependencies{
		lookPath: func(name string) (string, error) {
			if name != "tg" {
				t.Fatalf("looked up unexpected executable %q", name)
			}
			return "", errors.New("synthetic missing executable")
		},
		buildInfo: func(string) (*debug.BuildInfo, error) { return setupTGTestBuildInfo(), nil },
		terminal:  func(*os.File) bool { return false },
		login: func(context.Context, string, []string, *os.File, *os.File) error {
			t.Fatal("unexpected child process")
			return nil
		},
	}
}

func setupTGTestConfig(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gotd.cli.yaml")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func setupTGTestSession(t *testing.T, path, label string) string {
	t.Helper()
	_, destination, err := gotdconfig.Select(path, label)
	if err != nil {
		t.Fatal(err)
	}
	key := crypto.Key{1, 2, 3}
	id := key.ID()
	loader := session.Loader{Storage: &session.FileStorage{Path: destination}}
	if err := loader.Save(t.Context(), &session.Data{DC: 2, AuthKey: key[:], AuthKeyID: id[:]}); err != nil {
		t.Fatal(err)
	}
	return destination
}

func checkSetupTG(t *testing.T, ctx context.Context, deps setupTGDependencies, stdin *os.File, diagnostics io.Writer, status string, args ...string) setupTGReport {
	t.Helper()
	var out bytes.Buffer
	code, err := runSetupTG(ctx, args, stdin, &out, diagnostics, deps)
	var report setupTGReport
	wantCode := 1
	if status == "ready" || status == "login_available" {
		wantCode = 0
	}
	if code != wantCode || err != nil || json.Unmarshal(out.Bytes(), &report) != nil ||
		report.Status != status || report.NextStep == "" {
		t.Fatalf("want %q, got (%d, %v), output %q", status, code, err, out.String())
	}
	for _, secret := range []string{"synthetic-app-hash", "synthetic-token", "synthetic-private-build-setting", "synthetic-personal-output"} {
		if strings.Contains(out.String(), secret) {
			t.Fatalf("report disclosed %q", secret)
		}
	}
	if strings.Contains(out.String(), telegramConnectionNotice) || strings.Contains(out.String(), externalLoginNotice) {
		t.Fatal("connection disclosure leaked into the JSON report")
	}
	return report
}

func TestSetupTGCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*debug.BuildInfo)
		want   bool
	}{
		{"pinned release", func(*debug.BuildInfo) {}, true},
		{"other module", func(info *debug.BuildInfo) { info.Main.Path = "example.invalid/cli" }, false},
		{"other main", func(info *debug.BuildInfo) { info.Path = "github.com/gotd/cli" }, false},
		{"other version", func(info *debug.BuildInfo) { info.Main.Version = "v0.12.2" }, false},
		{"development version", func(info *debug.BuildInfo) { info.Main.Version = "(devel)" }, false},
		{"module replacement", func(info *debug.BuildInfo) { info.Main.Replace = &debug.Module{Path: "example.invalid/fork"} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := setupTGTestBuildInfo()
			tc.change(info)
			if got := setupTGCompatible("tg", func(string) (*debug.BuildInfo, error) { return info, nil }); got != tc.want {
				t.Fatalf("compatible = %t, want %t", got, tc.want)
			}
		})
	}
	for _, path := range []string{"tg.cmd", "tg.BAT"} {
		if setupTGCompatible(path, func(string) (*debug.BuildInfo, error) {
			t.Fatal("inspected a batch file")
			return nil, nil
		}) {
			t.Fatal("accepted a batch file")
		}
	}
	if setupTGCompatible("tg", func(string) (*debug.BuildInfo, error) { return nil, nil }) ||
		setupTGCompatible("tg", func(string) (*debug.BuildInfo, error) { return nil, errors.New("synthetic read error") }) {
		t.Fatal("accepted missing metadata")
	}
	// Exercise the real metadata reader without executing either file.
	script := filepath.Join(t.TempDir(), "tg")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if setupTGCompatible(script, readSetupTGBuildInfo) {
		t.Fatal("accepted a shell script")
	}
	if setupTGCompatible(filepath.Dir(script), readSetupTGBuildInfo) {
		t.Fatal("accepted a directory")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if setupTGCompatible(executable, readSetupTGBuildInfo) {
		t.Fatal("accepted the test executable as gotd/cli")
	}
}

func TestSetupTGLocalPrerequisites(t *testing.T) {
	t.Setenv("APP_ID", "")
	t.Setenv("APP_HASH", "")
	t.Setenv("TG_ACCOUNT", "default")
	for _, tc := range []struct {
		name, config, status string
		args                 []string
	}{
		{"explicit label", "keychain: false\n", "invalid_arguments", nil},
		{"all", "keychain: false\n", "invalid_arguments", []string{"--account=all", "--login"}},
		{"path label", "keychain: false\n", "invalid_arguments", []string{"--account=../default"}},
		{"control label", "keychain: false\n", "invalid_arguments", []string{"--account=synthetic\nlabel"}},
		{"conflicting labels", "keychain: false\n", "invalid_arguments", []string{"--account=default", "--account=other"}},
		{"extra argument", "keychain: false\n", "invalid_arguments", []string{"--account=default", "login"}},
		{"unknown flag", "keychain: false\n", "invalid_arguments", []string{"--account=default", "--synthetic-token"}},
		{"relative executable", "keychain: false\n", "invalid_arguments", []string{"--account=default", "--tg=tg"}},
		{"missing config", "", "config_missing", []string{"--account=default"}},
		{"invalid config", "app_hash: [synthetic-app-hash", "config_invalid", []string{"--account=default"}},
		{"unknown label", "keychain: false\n", "account_unknown", []string{"--account=other", "--login"}},
		{"bot", "keychain: false\nbot_token: synthetic-token\n", "session_unsupported", []string{"--account=default", "--login"}},
		{"no tg", "keychain: false\napp_id: 41\n", "tg_missing", []string{"--account=default"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "gotd.cli.yaml")
			if tc.config != "" {
				if err := os.WriteFile(path, []byte(tc.config), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var diagnostics bytes.Buffer
			checkSetupTG(t, t.Context(), setupTGTestDependencies(t), nil, &diagnostics, tc.status,
				append([]string{"--config", path}, tc.args...)...)
			if diagnostics.Len() != 0 {
				t.Fatalf("unexpected diagnostics %q", diagnostics.String())
			}
			after, err := os.ReadFile(path)
			if tc.config == "" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatal("created a missing config")
				}
			} else if err != nil || string(after) != tc.config {
				t.Fatal("changed the config")
			}
			entries, err := os.ReadDir(filepath.Dir(path))
			if err != nil || len(entries) > 1 {
				t.Fatal("created unexpected files")
			}
		})
	}
	path := setupTGTestConfig(t, "keychain: false\napp_id: 41\n")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	deps := setupTGTestDependencies(t)
	deps.lookPath = func(string) (string, error) {
		t.Fatal("discovery after cancellation")
		return "", nil
	}
	checkSetupTG(t, ctx, deps, nil, io.Discard, "interrupted", "--account=default", "--config", path, "--login")
	checkSetupTG(t, t.Context(), deps, nil, io.Discard, "config_unreadable", "--account=default", "--config", filepath.Dir(path))
	if runtime.GOOS == "darwin" {
		path := setupTGTestConfig(t, "keychain: true\napp_id: 41\n")
		checkSetupTG(t, t.Context(), deps, nil, io.Discard, "session_unsupported", "--account=default", "--config", path, "--login")
	}
}

func TestSetupTGExistingSessionAndMissingID(t *testing.T) {
	t.Setenv("APP_ID", "")
	t.Setenv("APP_HASH", "")
	for _, idLine := range []string{"app_id: 41\n", ""} {
		path := setupTGTestConfig(t, "# synthetic preserved comment\nkeychain: false\n"+idLine)
		sessionPath := setupTGTestSession(t, path, "default")
		beforeConfig, _ := os.ReadFile(path)
		beforeSession, _ := os.ReadFile(sessionPath)
		deps := setupTGTestDependencies(t)
		deps.lookPath = func(string) (string, error) {
			t.Fatal("looked for tg with an existing session")
			return "", nil
		}
		deps.buildInfo = func(string) (*debug.BuildInfo, error) {
			t.Fatal("read tg with an existing session")
			return nil, nil
		}
		status := "ready"
		if idLine == "" {
			status = "app_id_invalid"
		}
		report := checkSetupTG(t, t.Context(), deps, nil, io.Discard, status, "--account=default", "--config", path)
		if idLine == "" {
			if !report.AppIDRequired || !strings.Contains(report.NextStep, "APP_ID") || !strings.Contains(report.NextStep, "own Telegram application") {
				t.Fatal("missing actionable APP_ID guidance")
			}
			t.Setenv("APP_ID", "41")
			checkSetupTG(t, t.Context(), deps, nil, io.Discard, "ready", "--account=default", "--config", path)
			t.Setenv("APP_ID", "")
		} else if !strings.Contains(report.NextStep, "account connect") || !strings.Contains(report.NextStep, "--online --expect-owner") || !strings.Contains(report.NextStep, "profile add") {
			t.Fatal("missing connection and profile guidance")
		}
		checkSetupTG(t, t.Context(), deps, nil, io.Discard, "session_exists", "--account=default", "--config", path, "--login")
		afterConfig, _ := os.ReadFile(path)
		afterSession, _ := os.ReadFile(sessionPath)
		if !bytes.Equal(beforeConfig, afterConfig) || !bytes.Equal(beforeSession, afterSession) {
			t.Fatal("changed existing config or session")
		}
	}
}

func TestSetupTGBlocksPreviousAndInvalidSessions(t *testing.T) {
	for _, kind := range []string{"invalid", "directory", "previous app ID", "dangling symlink"} {
		t.Run(kind, func(t *testing.T) {
			path := setupTGTestConfig(t, "keychain: false\napp_id: 41\n")
			_, sessionPath, err := gotdconfig.Select(path, "default")
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "invalid":
				err = os.WriteFile(sessionPath, []byte("synthetic invalid session"), 0600)
			case "directory":
				err = os.Mkdir(sessionPath, 0700)
			case "previous app ID":
				err = os.WriteFile(filepath.Join(filepath.Dir(path), "gotd.session.default.user.00000000000000000000000000000000.json"), []byte("synthetic old session"), 0600)
			case "dangling symlink":
				err = os.Symlink(filepath.Join(t.TempDir(), "missing"), sessionPath)
				if err != nil {
					t.Skip("symlinks are unavailable")
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			checkSetupTG(t, t.Context(), setupTGTestDependencies(t), nil, io.Discard, "session_exists", "--account=default", "--config", path, "--login")
		})
	}
	// Labels can themselves contain the filename separator words.
	path := setupTGTestConfig(t, "keychain: false\naccounts:\n  example: {app_id: 41}\n  example.user.other: {app_id: 41}\n")
	setupTGTestSession(t, path, "example.user.other")
	checkSetupTG(t, t.Context(), setupTGTestDependencies(t), nil, io.Discard, "tg_missing", "--account=example", "--config", path)
}

func TestSetupTGDryRunAndExplicitTrust(t *testing.T) {
	t.Setenv("APP_ID", "")
	t.Setenv("APP_HASH", "")
	path := setupTGTestConfig(t, "keychain: false\napp_id: 41\naccounts:\n  'new label;$(synthetic)': {app_id: 42, app_hash: synthetic-app-hash}\n")
	executable := filepath.Join(t.TempDir(), "trusted tg")
	deps := setupTGTestDependencies(t)
	deps.lookPath = func(string) (string, error) { return executable, nil }
	for _, extra := range [][]string{nil, {"--tg", executable}} {
		args := append([]string{"--account=new label;$(synthetic)", "--config", path}, extra...)
		report := checkSetupTG(t, t.Context(), deps, nil, io.Discard, "login_available", args...)
		want := []string{executable, "--config=" + path, "--account=new label;$(synthetic)", "login"}
		if !reflect.DeepEqual(report.LoginCommand, want) || report.Version != "v0.12.1" || report.Executable != executable {
			t.Fatalf("incorrect command plan %+v", report)
		}
	}
	checkSetupTG(t, t.Context(), deps, nil, io.Discard, "trust_required", "--account=default", "--config", path, "--login")
	checkSetupTG(t, t.Context(), deps, nil, io.Discard, "terminal_required", "--account=default", "--config", path, "--tg", executable, "--login")
	deps.buildInfo = func(string) (*debug.BuildInfo, error) { return nil, errors.New("synthetic-private-build-setting") }
	checkSetupTG(t, t.Context(), deps, nil, io.Discard, "tg_incompatible", "--account=default", "--config", path, "--tg", executable, "--login")
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 {
		t.Fatal("dry runs created files")
	}
	missingID := setupTGTestConfig(t, "keychain: false\n")
	deps = setupTGTestDependencies(t)
	deps.lookPath = func(string) (string, error) { return executable, nil }
	report := checkSetupTG(t, t.Context(), deps, nil, io.Discard, "login_available", "--account=default", "--config", missingID)
	if !report.AppIDRequired || !strings.Contains(report.NextStep, "APP_ID") {
		t.Fatal("dry run omitted missing APP_ID instructions")
	}
}

func TestSetupTGEnvironment(t *testing.T) {
	input := []string{"PATH=synthetic-bin", "HOME=synthetic-home", "TG_ACCOUNT=all", "TG_CONFIG=other", "TG_APP_ID=999", "TG_APP_HASH=synthetic-token", "TG_DEBUG=true", "TG_LOG_LEVEL=debug", "tg_trace=true", "Debug=true", "TG_PROXY=socks5://example.invalid:1080", "APP_ID=41", "APP_HASH=synthetic-app-hash"}
	want := []string{input[0], input[1], input[10], input[11], input[12]}
	if got := setupTGEnvironment(input); !reflect.DeepEqual(got, want) {
		t.Fatalf("filtered environment = %v, want %v", got, want)
	}
}

func TestSetupTGRedirectedDiagnostics(t *testing.T) {
	t.Setenv("APP_ID", "")
	t.Setenv("APP_HASH", "")
	path := setupTGTestConfig(t, "keychain: false\napp_id: 41\n")
	file, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var buffer bytes.Buffer
	for _, diagnostics := range []io.Writer{&buffer, file} {
		checkSetupTG(t, t.Context(), setupTGTestDependencies(t), nil, diagnostics, "terminal_required",
			"--account=default", "--config", path, "--tg", filepath.Join(t.TempDir(), "tg"), "--login")
	}
	info, err := file.Stat()
	if err != nil || info.Size() != 0 || buffer.Len() != 0 {
		t.Fatal("redirected setup received a connection disclosure")
	}
}

func TestSetupTGRechecksBeforeLaunch(t *testing.T) {
	for _, change := range []string{"config", "session", "cancel", "lock"} {
		t.Run(change, func(t *testing.T) {
			path := setupTGTestConfig(t, "keychain: false\napp_id: 41\n")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			deps := setupTGTestDependencies(t)
			deps.terminal = func(*os.File) bool { return true }
			deps.buildInfo = func(string) (*debug.BuildInfo, error) {
				switch change {
				case "config":
					if err := os.WriteFile(path, []byte("keychain: false\napp_id: 42\n"), 0600); err != nil {
						t.Fatal(err)
					}
				case "session":
					setupTGTestSession(t, path, "default")
				case "cancel":
					cancel()
				case "lock":
					if err := os.WriteFile(filepath.Join(filepath.Dir(path), ".tgsh-open-setup-tg.lock"), nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
				return setupTGTestBuildInfo(), nil
			}
			status := map[string]string{"config": "config_changed", "session": "session_exists", "cancel": "interrupted", "lock": "login_locked"}[change]
			checkSetupTG(t, ctx, deps, os.Stdin, os.Stderr, status, "--account=default", "--config", path, "--tg", filepath.Join(t.TempDir(), "tg"), "--login")
			_, err := os.Stat(filepath.Join(filepath.Dir(path), ".tgsh-open-setup-tg.lock"))
			if change != "lock" && !errors.Is(err, os.ErrNotExist) {
				t.Fatal("left a login lock after stopping")
			}
			if change == "lock" && err != nil {
				t.Fatal("removed another login's lock")
			}
		})
	}
}

// TestMain lets the existing test executable act as a native offline child
// with the production argv. No shell, compilation, or Telegram access is needed.
func TestMain(m *testing.M) {
	if mode := os.Getenv("TGSH_OPEN_SETUP_TG_FAKE_CHILD"); mode != "" {
		os.Exit(setupTGFakeChild(mode))
	}
	os.Exit(m.Run())
}

func setupTGFakeChild(mode string) int {
	if len(os.Args) != 4 || !strings.HasPrefix(os.Args[1], "--config=") ||
		!strings.HasPrefix(os.Args[2], "--account=") || os.Args[3] != "login" {
		return 10
	}
	for _, key := range []string{"TG_ACCOUNT", "TG_CONFIG", "TG_APP_ID", "TG_APP_HASH", "TG_DEBUG", "TG_LOG_LEVEL", "DEBUG"} {
		if os.Getenv(key) != "" {
			return 11
		}
	}
	if os.Getenv("TG_PROXY") != "socks5://example.invalid:1080" {
		return 12
	}
	// Production must attach stdout to the null device, never to the report or
	// terminal. stderr stays attached to the caller's terminal (a file here).
	stdoutInfo, stdoutErr := os.Stdout.Stat()
	nullInfo, nullErr := os.Stat(os.DevNull)
	if stdoutErr != nil || nullErr != nil || !os.SameFile(stdoutInfo, nullInfo) {
		return 13
	}
	fmt.Fprintln(os.Stdout, "synthetic-personal-output")
	fmt.Fprintln(os.Stderr, "synthetic QR/2FA terminal output")
	data, err := io.ReadAll(os.Stdin)
	if err != nil || string(data) != "synthetic terminal input" {
		return 14
	}
	args, _ := json.Marshal(os.Args[1:])
	capture := os.Getenv("TGSH_OPEN_SETUP_TG_CAPTURE")
	if err := os.WriteFile(capture+".tmp", args, 0600); err != nil {
		return 15
	}
	if err := os.Rename(capture+".tmp", capture); err != nil {
		return 15
	}
	if mode == "wait" {
		for {
			time.Sleep(time.Second)
		}
	}
	if mode == "fail" {
		return 16
	}
	if mode == "incomplete" {
		return 0
	}
	config := strings.TrimPrefix(os.Args[1], "--config=")
	label := strings.TrimPrefix(os.Args[2], "--account=")
	_, path, err := gotdconfig.Select(config, label)
	if err != nil {
		return 17
	}
	key := crypto.Key{1, 2, 3}
	id := key.ID()
	loader := session.Loader{Storage: &session.FileStorage{Path: path}}
	if err := loader.Save(context.Background(), &session.Data{DC: 2, AuthKey: key[:], AuthKeyID: id[:]}); err != nil {
		return 18
	}
	if mode == "partial" {
		return 19
	}
	return 0
}

func TestSetupTGOfflineChild(t *testing.T) {
	for _, mode := range []string{"success", "success_missing_id", "fail", "partial", "incomplete", "wait"} {
		t.Run(mode, func(t *testing.T) {
			config := "# synthetic preserved comment\nkeychain: false\napp_id: 41\napp_hash: synthetic-app-hash\naccounts:\n  'new label;$(synthetic)': {app_id: 42}\n"
			if mode == "success_missing_id" {
				config = strings.Replace(config, "{app_id: 42}", "{}", 1)
			}
			path := setupTGTestConfig(t, config)
			existing := setupTGTestSession(t, path, "default")
			beforeSession, _ := os.ReadFile(existing)
			capture := filepath.Join(t.TempDir(), "child-args.json")
			t.Setenv("TGSH_OPEN_SETUP_TG_FAKE_CHILD", mode)
			t.Setenv("TGSH_OPEN_SETUP_TG_CAPTURE", capture)
			t.Setenv("TG_PROXY", "socks5://example.invalid:1080")
			for _, key := range []string{"TG_ACCOUNT", "TG_CONFIG", "TG_APP_ID", "TG_APP_HASH", "TG_DEBUG", "TG_LOG_LEVEL", "DEBUG"} {
				t.Setenv(key, "synthetic-unwanted-override")
			}
			t.Setenv("APP_ID", "")
			t.Setenv("APP_HASH", "")
			stdin, err := os.CreateTemp(t.TempDir(), "stdin")
			if err != nil {
				t.Fatal(err)
			}
			defer stdin.Close()
			if _, err := stdin.WriteString("synthetic terminal input"); err != nil {
				t.Fatal(err)
			}
			if _, err := stdin.Seek(0, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			terminal, err := os.CreateTemp(t.TempDir(), "stderr")
			if err != nil {
				t.Fatal(err)
			}
			defer terminal.Close()
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			deps := setupTGTestDependencies(t)
			deps.terminal = func(*os.File) bool { return true }
			calls := 0
			deps.login = func(ctx context.Context, executable string, args []string, stdin, terminal *os.File) error {
				calls++
				before, err := os.ReadFile(terminal.Name())
				if err != nil || string(before) != telegramConnectionNotice+externalLoginNotice {
					t.Fatal("missing bilingual disclosure before external tg starts")
				}
				return setupTGChild(ctx, executable, args, stdin, terminal)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			finished := make(chan struct{})
			defer close(finished)
			if mode == "wait" {
				go func() {
					ticker := time.NewTicker(10 * time.Millisecond)
					defer ticker.Stop()
					for {
						select {
						case <-finished:
							return
						case <-ctx.Done():
							return
						case <-ticker.C:
							if _, err := os.Stat(capture); err == nil {
								cancel()
								return
							}
						}
					}
				}()
			}
			status := map[string]string{"success": "ready", "success_missing_id": "app_id_invalid", "fail": "login_failed", "partial": "login_failed", "incomplete": "login_incomplete", "wait": "interrupted"}[mode]
			args := []string{"--account=new label;$(synthetic)", "--config", path, "--tg", executable, "--login"}
			checkSetupTG(t, ctx, deps, stdin, terminal, status, args...)
			if calls != 1 {
				t.Fatalf("child was called %d times", calls)
			}
			captured, err := os.ReadFile(capture)
			var childArgs []string
			wantArgs := []string{"--config=" + path, "--account=new label;$(synthetic)", "login"}
			if err != nil || json.Unmarshal(captured, &childArgs) != nil || !reflect.DeepEqual(childArgs, wantArgs) {
				t.Fatalf("child arguments %q, error %v", captured, err)
			}
			diagnostics, err := os.ReadFile(terminal.Name())
			if err != nil || string(diagnostics) != telegramConnectionNotice+externalLoginNotice+"synthetic QR/2FA terminal output\n" {
				t.Fatalf("child terminal output %q, error %v", diagnostics, err)
			}
			afterConfig, err := os.ReadFile(path)
			if err != nil || string(afterConfig) != config {
				t.Fatal("changed configuration")
			}
			afterSession, err := os.ReadFile(existing)
			if err != nil || !bytes.Equal(beforeSession, afterSession) {
				t.Fatal("changed another label's session")
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(path), ".tgsh-open-setup-tg.lock")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("left a login lock")
			}
			if mode == "success" || mode == "success_missing_id" || mode == "partial" {
				deps = setupTGTestDependencies(t)
				checkSetupTG(t, t.Context(), deps, nil, io.Discard, "session_exists", args...)
				localStatus := "ready"
				if mode == "success_missing_id" {
					localStatus = "app_id_invalid"
				}
				checkSetupTG(t, t.Context(), deps, nil, io.Discard, localStatus, args[:len(args)-1]...)
			}
		})
	}
}

func TestSetupTGHelpAndDispatch(t *testing.T) {
	t.Setenv("APP_ID", "")
	t.Setenv("APP_HASH", "")
	for _, args := range [][]string{{"account", "setup-tg", "--help"}, {"help", "account", "setup-tg"}, {"account", "--help"}} {
		var out, diagnostics bytes.Buffer
		code, err := run(t.Context(), args, &out, &diagnostics)
		if code != 0 || err != nil || !strings.Contains(out.String(), "account setup-tg") || diagnostics.Len() != 0 {
			t.Fatalf("help dispatch = (%d, %v), %q", code, err, out.String())
		}
	}
	path := setupTGTestConfig(t, "keychain: false\napp_id: 41\n")
	setupTGTestSession(t, path, "default")
	var out, diagnostics bytes.Buffer
	code, err := run(t.Context(), []string{"account", "setup-tg", "--account=default", "--config", path}, &out, &diagnostics)
	var report setupTGReport
	if code != 0 || err != nil || json.Unmarshal(out.Bytes(), &report) != nil || report.Status != "ready" || diagnostics.Len() != 0 {
		t.Fatalf("existing session dispatch = (%d, %v), %q", code, err, out.String())
	}
	t.Setenv("PATH", t.TempDir())
	path = setupTGTestConfig(t, "keychain: false\napp_id: 41\n")
	out.Reset()
	code, err = run(t.Context(), []string{"account", "setup-tg", "--account=default", "--config", path}, &out, &diagnostics)
	if code != 1 || err != nil || json.Unmarshal(out.Bytes(), &report) != nil || report.Status != "tg_missing" || diagnostics.Len() != 0 {
		t.Fatalf("missing tg dispatch = (%d, %v), %q", code, err, out.String())
	}
}
