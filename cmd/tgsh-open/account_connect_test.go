package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gotd/td/crypto"
	"github.com/gotd/td/session"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

func TestAccountConnectPreflight(t *testing.T) {
	profileTestDir(t)
	t.Setenv("TG_ACCOUNT", "default")
	t.Setenv("TG_PROXY", "socks5://synthetic-user:synthetic-password@example.invalid:1080")
	for _, tc := range []struct {
		name, status, config string
		flags                []string
	}{
		{name: "explicit account required", status: "invalid_account", flags: []string{"--online"}},
		{name: "reserved label", status: "invalid_account", flags: []string{"--account=all"}},
		{name: "empty owner", status: "invalid_arguments", flags: []string{"--account=default", "--online", "--expect-owner="}},
		{name: "invalid owner", status: "invalid_arguments", flags: []string{"--account=default", "--online", "--expect-owner=synthetic-secret"}},
		{name: "noncanonical owner", status: "invalid_arguments", flags: []string{"--account=default", "--online", "--expect-owner=001"}},
		{name: "extra argument", status: "invalid_arguments", flags: []string{"--account=default", "synthetic-secret"}},
		{name: "unknown flag", status: "invalid_arguments", flags: []string{"--synthetic-secret"}},
		{name: "missing config", status: "config_missing", flags: []string{"--account=default"}},
		{name: "blank config", status: "config_empty", flags: []string{"--account=default", "--online"}},
		{name: "comments only", status: "config_empty", config: "# synthetic comment\n", flags: []string{"--account=default"}},
		{name: "empty map", status: "config_empty", config: "{}", flags: []string{"--account=default"}},
		{name: "malformed config", status: "config_invalid", config: "app_hash: [synthetic-secret", flags: []string{"--account=default"}},
		{name: "unknown account", status: "account_unknown", config: "keychain: false\n", flags: []string{"--account=synthetic-unknown"}},
		{name: "bot only", status: "session_unsupported", config: "keychain: false\nbot_token: synthetic-token\n", flags: []string{"--account=default", "--online"}},
		{name: "missing session", status: "session_missing", config: "keychain: false\napp_id: 41\n", flags: []string{"--account=default"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "synthetic-config.yaml")
			if tc.status != "config_missing" {
				if err := os.WriteFile(path, []byte(tc.config), 0600); err != nil {
					t.Fatal(err)
				}
			}
			checkConnectStatus(t, t.Context(), path, tc.status, tc.flags...)
		})
	}
}

func TestAccountConnectOnlineOptInAndProxyPrecedence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "synthetic-config.yaml")
	const config = "keychain: false\napp_id: 41\napp_hash: synthetic-hash\n"
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	_, sessionPath, err := gotdconfig.Select(path, "default")
	if err != nil {
		t.Fatal(err)
	}
	key := crypto.Key{1}
	keyID := key.ID()
	loader := session.Loader{Storage: &session.FileStorage{Path: sessionPath}}
	if err := loader.Save(t.Context(), &session.Data{DC: 2, AuthKey: key[:], AuthKeyID: keyID[:]}); err != nil {
		t.Fatal(err)
	}

	const valid = "socks5://synthetic-user:synthetic-password@example.invalid:1080"
	const invalid = "socks5://synthetic-user:synthetic%zzpassword@example.invalid:1080"
	for _, tc := range []struct {
		name, yaml, env, status string
		flags                   []string
	}{
		{name: "direct default", status: "online_required"},
		{name: "valid YAML", yaml: valid, status: "online_required"},
		{name: "invalid YAML", yaml: invalid, status: "proxy_invalid"},
		{name: "env overrides YAML", yaml: invalid, env: valid, status: "online_required"},
		{name: "invalid env blocks YAML", yaml: valid, env: invalid, status: "proxy_invalid"},
		{name: "explicit overrides env and YAML", yaml: invalid, env: invalid, status: "online_required", flags: []string{"--proxy=" + valid}},
		{name: "invalid explicit blocks env and YAML", yaml: valid, env: valid, status: "proxy_invalid", flags: []string{"--proxy=" + invalid}},
		{name: "explicit empty selects YAML", yaml: valid, env: invalid, status: "online_required", flags: []string{"--proxy=", "--online=false"}},
		{name: "explicit empty still checks YAML", yaml: invalid, env: valid, status: "proxy_invalid", flags: []string{"--proxy="}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TG_PROXY", tc.env)
			if err := os.WriteFile(path, []byte(config+"proxy: "+tc.yaml+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			checkConnectStatus(t, t.Context(), path, tc.status, append([]string{"--account=default"}, tc.flags...)...)
		})
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	checkConnectStatus(t, ctx, path, "interrupted", "--account=default", "--proxy=", "--online")
}

func checkConnectStatus(t *testing.T, ctx context.Context, path, status string, flags ...string) {
	t.Helper()
	var out, diagnostics bytes.Buffer
	args := append([]string{"account", "connect", "--config", path}, flags...)
	code, err := run(ctx, args, &out, &diagnostics)
	var report map[string]string
	if code != 1 || err != nil || diagnostics.Len() != 0 ||
		json.Unmarshal(out.Bytes(), &report) != nil || len(report) != 2 || report["status"] != status || report["next_step"] == "" {
		t.Fatalf("want %q, connect = (%d, %v), output %q, diagnostics %q", status, code, err, &out, &diagnostics)
	}
	if strings.Contains(out.String(), "synthetic-") || strings.Contains(out.String(), filepath.Dir(path)) {
		t.Fatalf("connect disclosed an input: %q", &out)
	}
}
