package gotdconfig

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExplicitAccountSelection(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gotd.cli.yaml")
	err := os.WriteFile(path, []byte(`app_id: 41
app_hash: synthetic-top
proxy: socks5://127.0.0.1:1000
default_account: radio
keychain: false
accounts:
  default:
    app_id: 999
  radio:
    app_id: 73
    app_hash: synthetic-radio
    bot_token: fake-token
    proxy: socks5h://127.0.0.1:1001
    test: true
  empty: {}
`), 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TG_ACCOUNT", "radio")
	for _, tc := range []struct {
		label, file, proxy string
		id                 int
		isTest             bool
	}{
		{"default", "gotd.session.default.user.e2d82b69c20f92e586daf09225696352.json", "socks5://127.0.0.1:1000", 41, false},
		{"radio", "gotd.session.radio.user.152fdd610982bc84085229b75f123067.json", "socks5h://127.0.0.1:1001", 73, true},
	} {
		got, session, err := Select(path, tc.label)
		if err != nil || session != filepath.Join(dir, tc.file) ||
			got.AppID != tc.id || got.Proxy != tc.proxy || got.Test != tc.isTest {
			t.Fatalf("select %s: %s %v", tc.label, session, err)
		}
	}
	for _, label := range []string{"", "all", "missing", "../radio", "radio/other", "RADIO"} {
		if _, _, err := Select(path, label); err == nil {
			t.Errorf("accepted label %q", label)
		}
	}
	empty, file, err := Select(path, "empty")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("APP_ID", "45")
	t.Setenv("APP_HASH", "synthetic-fallback")
	id, hash, err := empty.Credentials()
	if err != nil || id != 45 || hash != "synthetic-fallback" {
		t.Fatal("configured fallback credentials were not used")
	}
	_, sameFile, err := Select(path, "empty")
	if err != nil || sameFile != file {
		t.Fatal("CLI filename must use the YAML seed even with fallback credentials")
	}
}

func TestConfigPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	cfgDir := filepath.Join(dir, "gotd")
	if err := os.Mkdir(cfgDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "gotd.cli.yaml"), []byte("app_id: 41\nkeychain: false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// The production lookup delegates platform-specific config directories
	// to os.UserConfigDir. XDG_CONFIG_HOME controls the Unix variant.
	base, err := os.UserConfigDir()
	if err != nil || base != dir {
		t.Skip("platform does not use XDG_CONFIG_HOME")
	}
	a, session, err := Select("", "default")
	if err != nil || a.AppID != 41 || filepath.Dir(session) != cfgDir {
		t.Fatalf("lookup in config directory: %s %v", session, err)
	}
}

func TestDefaultSessionWithAppIDOverride(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gotd.yml")
	if err := os.WriteFile(path, []byte("keychain: false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APP_ID", "45")
	t.Setenv("APP_HASH", "")
	a, file, err := Select(path, "default")
	if err != nil {
		t.Fatal(err)
	}
	const filename = "gotd.session.default.user.5c95b5f7c911682a4dbfd62fa3e787de.json"
	if file != filepath.Join(filepath.Dir(path), filename) {
		t.Fatalf("default session path = %q", file)
	}
	id, hash, err := a.Credentials()
	if err != nil || id != 45 || hash != "" {
		t.Fatalf("default credentials = (%d, %q, %v)", id, hash, err)
	}
}

func TestCredentials(t *testing.T) {
	for _, tc := range []struct {
		name    string
		account Account
		envID   string
		envHash string
		id      int
		hash    string
	}{
		{name: "full YAML pair takes priority", account: Account{AppID: 41, AppHash: "synthetic-yaml"}, envID: "45", envHash: "synthetic-env", id: 41, hash: "synthetic-yaml"},
		{name: "env pair stays together", account: Account{AppHash: "synthetic-yaml"}, envID: "45", envHash: "synthetic-env", id: 45, hash: "synthetic-env"},
		{name: "env ID overrides lone YAML ID", account: Account{AppID: 41}, envID: "45", id: 45},
		{name: "env ID ignores lone YAML hash", account: Account{AppHash: "synthetic-yaml"}, envID: "45", id: 45},
		{name: "YAML ID ignores lone env hash", account: Account{AppID: 41}, envHash: "synthetic-env", id: 41},
		{name: "missing ID", account: Account{AppHash: "synthetic-yaml"}, envHash: "synthetic-env"},
		{name: "negative YAML ID", account: Account{AppID: -1}},
		{name: "zero env ID", account: Account{AppID: 41}, envID: "0"},
		{name: "negative env ID", envID: "-1"},
		{name: "malformed env ID", envID: "abc"},
		{name: "out-of-range env ID", envID: "2147483648"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("APP_ID", tc.envID)
			t.Setenv("APP_HASH", tc.envHash)
			id, hash, err := tc.account.Credentials()
			if id != tc.id || hash != tc.hash || (err != nil) != (tc.id == 0) {
				t.Fatalf("credentials = (%d, %q, %v), want (%d, %q) with error = %t", id, hash, err, tc.id, tc.hash, tc.id == 0)
			}
		})
	}
}
