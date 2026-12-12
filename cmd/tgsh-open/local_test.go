package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/gotd/td/crypto"
	"github.com/gotd/td/session"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

func TestVersion(t *testing.T) {
	for _, moduleVersion := range []string{"", "(devel)", "v1.2.3"} {
		want := "dev"
		if moduleVersion == "v1.2.3" {
			want = moduleVersion
		}
		info := &debug.BuildInfo{Main: debug.Module{Version: moduleVersion}}
		if got := buildVersion(info); got != want {
			t.Errorf("build version for %q = %q, want %q", moduleVersion, got, want)
		}
	}
	if got := buildVersion(nil); got != "dev" {
		t.Errorf("build version without build info = %q", got)
	}
	var out, diagnostics bytes.Buffer
	code, err := run(t.Context(), []string{"--version"}, &out, &diagnostics)
	var report map[string]string
	if code != 0 || err != nil || diagnostics.Len() != 0 ||
		json.Unmarshal(out.Bytes(), &report) != nil || len(report) != 1 || report["version"] == "" {
		t.Fatalf("version = (%d, %v), output %q, diagnostics %q", code, err, &out, &diagnostics)
	}
}

func TestReleaseVersionOverridesBuildInfo(t *testing.T) {
	previous := releaseVersion
	t.Cleanup(func() { releaseVersion = previous })
	releaseVersion = "v1.2.3-rc.1"

	info := &debug.BuildInfo{Main: debug.Module{Version: "v1.2.2"}}
	if got := buildVersion(info); got != releaseVersion {
		t.Fatalf("build version = %q, want %q", got, releaseVersion)
	}
	var out, diagnostics bytes.Buffer
	code, err := run(t.Context(), []string{"--version"}, &out, &diagnostics)
	var report map[string]string
	if code != 0 || err != nil || diagnostics.Len() != 0 ||
		json.Unmarshal(out.Bytes(), &report) != nil || len(report) != 1 || report["version"] != releaseVersion {
		t.Fatalf("release version = (%d, %v), output %q, diagnostics %q", code, err, &out, &diagnostics)
	}
}

func TestDoctorLocalStatus(t *testing.T) {
	profileTestDir(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "synthetic-config.yaml")
	const config = `keychain: false
app_id: 41
app_hash: synthetic-app-hash
proxy: invalid-synthetic-proxy
accounts:
  synthetic-other:
    bot_token: synthetic-other-token
  synthetic-bot:
    app_id: 42
    bot_token: synthetic-bot-token
`
	writeConfig := func(data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}

	check := func(want gotdconfig.LocalStatus, args ...string) {
		t.Helper()
		wantCode := 1
		if want == gotdconfig.LocalReady {
			wantCode = 0
		}
		var out, diagnostics bytes.Buffer
		code, err := run(t.Context(), append([]string{"doctor"}, args...), &out, &diagnostics)
		var report struct {
			Status        gotdconfig.LocalStatus   `json:"status"`
			NextStep      string                   `json:"next_step"`
			Privacy       *gotdconfig.LocalPrivacy `json:"privacy"`
			TelegramOwner string                   `json:"telegram_owner"`
		}
		if code != wantCode || err != nil || diagnostics.Len() != 0 ||
			json.Unmarshal(out.Bytes(), &report) != nil || report.Status != want || report.NextStep == "" {
			t.Fatalf("wanted %q, got (%d, %v), output %q, diagnostics %q", want, code, err, &out, &diagnostics)
		}
		if want != "invalid_arguments" && (report.Privacy == nil || report.TelegramOwner != "not_checked") {
			t.Fatalf("doctor omitted separate privacy and identity diagnostics: %q", &out)
		}
		if strings.Contains(out.String(), "synthetic-") || strings.Contains(out.String(), dir) {
			t.Fatalf("doctor disclosed an input: %q", &out)
		}
	}
	t.Setenv("TG_PROXY", "socks5://synthetic-user:synthetic-proxy-secret@example.invalid:1080")
	args := []string{"--account", "default", "--config", path}
	check("invalid_arguments", "--synthetic-secret")
	check("invalid_arguments", append(args, "--online")...)
	check(gotdconfig.LocalInvalidAccount, "--config", path)
	check(gotdconfig.LocalConfigMissing, args...)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("missing config was created: %v", err)
	}
	check(gotdconfig.LocalConfigUnreadable, "--account", "default", "--config", dir)
	writeConfig("app_hash: [synthetic-invalid")
	check(gotdconfig.LocalConfigInvalid, args...)
	if runtime.GOOS == "darwin" {
		writeConfig("app_id: 41\nkeychain: true\n")
		check(gotdconfig.LocalSessionUnsupported, args...)
	}
	writeConfig(config)
	check(gotdconfig.LocalAccountUnknown, "--account", "synthetic-unknown", "--config", path)
	check(gotdconfig.LocalSessionUnsupported, "--account", "synthetic-bot", "--config", path)
	check(gotdconfig.LocalSessionMissing, args...)

	_, sessionPath, err := gotdconfig.Select(path, "default")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sessionPath, 0700); err != nil {
		t.Fatal(err)
	}
	check(gotdconfig.LocalSessionUnreadable, args...)
	if err := os.Remove(sessionPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sessionPath, []byte("synthetic-session-format"), 0600); err != nil {
		t.Fatal(err)
	}
	check(gotdconfig.LocalSessionInvalid, args...)

	key := crypto.Key{1, 2, 3}
	id := key.ID()
	loader := session.Loader{Storage: &session.FileStorage{Path: sessionPath}}
	if err := loader.Save(t.Context(), &session.Data{DC: 2, AuthKey: key[:], AuthKeyID: id[:]}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(sessionPath)
	if err != nil {
		t.Fatal(err)
	}
	check(gotdconfig.LocalReady, args...)
	check(gotdconfig.LocalProxyInvalid, append(args, "--proxy=")...)
	t.Setenv("TG_PROXY", "http://synthetic-user:synthetic-proxy-secret@example.invalid:1080")
	check(gotdconfig.LocalProxyInvalid, args...)
	check(gotdconfig.LocalReady, append(args, "--proxy=socks5h://example.invalid:1080")...)
	writeConfig(strings.Replace(config, "app_hash: synthetic-app-hash\n", "", 1))
	t.Setenv("APP_ID", "synthetic-invalid-app-id")
	check(gotdconfig.LocalAppIDInvalid, args...)
	after, err := os.ReadFile(sessionPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("doctor changed the session file")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("unexpected files after doctor: %v, %v", entries, err)
	}
}

func TestDoctorAndConnectRedactProfileSelectionFailures(t *testing.T) {
	dir := profileTestDir(t)
	assertFailure := func(command []string, args ...string) {
		t.Helper()
		var out, diagnostics bytes.Buffer
		code, err := run(t.Context(), append(command, args...), &out, &diagnostics)
		var report map[string]string
		if code != 1 || err != nil || diagnostics.Len() != 0 ||
			json.Unmarshal(out.Bytes(), &report) != nil || len(report) != 2 ||
			report["status"] != "invalid_arguments" || !strings.Contains(report["next_step"], "profile list") ||
			strings.Contains(report["next_step"], "synthetic-") || strings.Contains(report["next_step"], filepath.Dir(dir)) {
			t.Fatalf("profile failure = (%d, %v), output %q, diagnostics %q", code, err, &out, &diagnostics)
		}
	}
	config := filepath.Join(t.TempDir(), "synthetic-session.yaml")
	if _, err := updateProfileStore(dir, func(store *profileStore) error {
		store.Profiles["first"] = profileBinding{Account: "default", Config: config, ExpectedOwner: "101"}
		store.Current = "first"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	assertFailure([]string{"account", "connect"}, "--expect-owner=202")
	commands := [][]string{{"doctor"}, {"account", "connect"}}
	for _, command := range commands {
		assertFailure(command, "--session-profile=synthetic-secret")
		assertFailure(command, "--session-profile=first", "--account=default")
	}

	if err := os.WriteFile(filepath.Join(dir, profileFilename), []byte("synthetic-malformed-profile"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, command := range commands {
		var out, diagnostics bytes.Buffer
		assertFailure(command)
		args := append(command, "--account=default", "--config", config)
		code, err := run(t.Context(), args, &out, &diagnostics)
		if code != 1 || err != nil || diagnostics.Len() != 0 || !strings.Contains(out.String(), `"config_missing"`) {
			t.Fatalf("explicit account = (%d, %v), output %q, diagnostics %q", code, err, &out, &diagnostics)
		}
	}
}

func TestAccountListSingleProfile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gotd.cli.yaml")
	if err := os.WriteFile(path, []byte("keychain: false\napp_id: 41\n"), 0600); err != nil {
		t.Fatal(err)
	}
	const want = `{"status":"ok","accounts":[{"label":"default","status":"session_missing"}]}`
	if got := accountListJSON(t, 0, "--config", path); got != want {
		t.Fatalf("list = %s, want %s", got, want)
	}
}

func TestAccountListMultipleProfiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gotd.cli.yaml")
	const config = `keychain: false
app_id: 41
app_hash: synthetic-config-hash
proxy: socks5://synthetic-user:synthetic-proxy-secret@example.invalid:1080
default_account: zeta
accounts:
  zeta:
    app_id: 42
    app_hash: synthetic-named-hash
    bot_token: synthetic-token-with-user-file
  bot:
    bot_token: synthetic-token-without-user-file
  default:
    bot_token: synthetic-shadow-token
  alpha: {}
  example: {}
  "пример": {}
  all: {}
  "": {}
  "..": {}
  "../synthetic-traversal": {}
  'synthetic\path': {}
  "synthetic:stream": {}
  "synthetic\u001b[31m": {}
  "synthetic\u0085control": {}
  "synthetic\u202edirection": {}
`
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APP_ID", "synthetic-invalid-app-id")
	t.Setenv("APP_HASH", "synthetic-env-hash")
	t.Setenv("TG_ACCOUNT", "zeta")
	key := crypto.Key{1, 2, 3}
	id := key.ID()
	before := map[string][]byte{path: []byte(config)}
	for _, label := range []string{"default", "alpha", "zeta"} {
		_, sessionPath, err := gotdconfig.Select(path, label)
		if err != nil {
			t.Fatal(err)
		}
		loader := session.Loader{Storage: &session.FileStorage{Path: sessionPath}}
		if err := loader.Save(t.Context(), &session.Data{DC: 2, AuthKey: key[:], AuthKeyID: id[:]}); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(sessionPath)
		if err != nil {
			t.Fatal(err)
		}
		before[sessionPath] = data
	}

	const want = `{"status":"ok","accounts":[` +
		`{"label":"default","status":"ready"},` +
		`{"label":"alpha","status":"app_id_invalid"},` +
		`{"label":"bot","status":"session_unsupported"},` +
		`{"label":"example","status":"session_missing"},` +
		`{"label":"zeta","status":"ready"},` +
		`{"label":"пример","status":"session_missing"}]}`
	for range 3 {
		if got := accountListJSON(t, 0, "--config", path); got != want {
			t.Fatalf("list = %s, want %s", got, want)
		}
	}
	for file, data := range before {
		after, err := os.ReadFile(file)
		if err != nil || !bytes.Equal(data, after) {
			t.Fatalf("list changed %s: %v", filepath.Base(file), err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != len(before) {
		t.Fatalf("unexpected files after list: %v, %v", entries, err)
	}
}

func TestAccountListConfigErrors(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "synthetic-missing.yaml")
	invalid := filepath.Join(dir, "synthetic-invalid.yaml")
	if err := os.WriteFile(invalid, []byte("app_hash: [synthetic-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		status string
		args   []string
	}{
		{"config_missing", []string{"--config", missing}},
		{"config_unreadable", []string{"--config", dir}},
		{"config_invalid", []string{"--config", invalid}},
		{"invalid_arguments", []string{"--account", "synthetic-secret"}},
		{"invalid_arguments", []string{"--config", missing, "synthetic-secret"}},
	} {
		want := `{"status":"` + tc.status + `","accounts":[]}`
		if got := accountListJSON(t, 1, tc.args...); got != want {
			t.Errorf("list = %s, want %s", got, want)
		}
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("list created the missing config: %v", err)
	}
}

func TestAccountListKeychain(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("gotd/cli Keychain storage is specific to macOS")
	}
	path := filepath.Join(t.TempDir(), "gotd.cli.yaml")
	if err := os.WriteFile(path, []byte("keychain: true\naccounts:\n  example: {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	const want = `{"status":"ok","accounts":[{"label":"default","status":"session_unsupported"},{"label":"example","status":"session_unsupported"}]}`
	if got := accountListJSON(t, 0, "--config", path); got != want {
		t.Fatalf("list = %s, want %s", got, want)
	}
}

func accountListJSON(t *testing.T, wantCode int, args ...string) string {
	t.Helper()
	var out, diagnostics, compact bytes.Buffer
	code, err := run(t.Context(), append([]string{"account", "list"}, args...), &out, &diagnostics)
	if code != wantCode || err != nil || diagnostics.Len() != 0 {
		t.Fatalf("list = (%d, %v), output %q, diagnostics %q", code, err, &out, &diagnostics)
	}
	if err := json.Compact(&compact, out.Bytes()); err != nil {
		t.Fatalf("list output is invalid JSON: %v", err)
	}
	return compact.String()
}
