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
		var report doctorReport
		if code != wantCode || err != nil || diagnostics.Len() != 0 ||
			json.Unmarshal(out.Bytes(), &report) != nil || report.Status != want || report.NextStep == "" {
			t.Fatalf("wanted %q, got (%d, %v), output %q, diagnostics %q", want, code, err, &out, &diagnostics)
		}
		if strings.Contains(out.String(), "synthetic-") || strings.Contains(out.String(), dir) {
			t.Fatalf("doctor disclosed an input: %q", &out)
		}
	}
	t.Setenv("TG_PROXY", "socks5://synthetic-user:synthetic-proxy-secret@example.invalid:1080")
	args := []string{"--account", "default", "--config", path}
	check("invalid_arguments", "--synthetic-secret")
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
