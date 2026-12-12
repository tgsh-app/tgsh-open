package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/gotd/td/crypto"
	"github.com/gotd/td/session"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

func TestProfileLifecycle(t *testing.T) {
	dir := profileTestDir(t)
	t.Setenv("TG_PROXY", "")
	export := profileTestExportPath(t)
	source := t.TempDir()
	t.Chdir(source)
	config, err := filepath.Abs("example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	yaml := []byte(`keychain: false
app_id: 41
app_hash: synthetic-app-secret
accounts:
  other:
    app_id: 42
    app_hash: synthetic-other-secret
    proxy: socks5://example.invalid:1080
`)
	if err := os.WriteFile(config, yaml, 0600); err != nil {
		t.Fatal(err)
	}
	sourceFiles := map[string][]byte{config: yaml}
	for i, label := range []string{"default", "other"} {
		_, path, err := gotdconfig.Select(config, label)
		if err != nil {
			t.Fatal(err)
		}
		key := crypto.Key{byte(i + 1)}
		id := key.ID()
		loader := session.Loader{Storage: &session.FileStorage{Path: path}}
		if err := loader.Save(t.Context(), &session.Data{DC: 2, AuthKey: key[:], AuthKeyID: id[:]}); err != nil {
			t.Fatal(err)
		}
		sourceFiles[path], err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"archive", "import", "--db", filepath.Join(source, "archive.sqlite"), "--source", "desktop"}
	profileTestRun(t, append(args, export)...)
	archive := args[3]
	sourceFiles[archive], err = os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}

	profileTestRun(t, "profile", "list")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("profile list created a directory: %v", err)
	}
	profileTestRun(t, "profile", "add", "first", "--account", "default", "--config", "example.yaml", "--expect-owner", "101")
	profileTestRun(t, "profile", "add", "second", "-account=other", "-config", "example.yaml", "-expect-owner=202")
	profileTestReject(t, "already exists", "profile", "add", "first", "--account", "other", "--config", "example.yaml", "--expect-owner", "202")
	t.Chdir(t.TempDir())

	read := func() profileStore {
		var store profileStore
		if err := json.Unmarshal(profileTestRun(t, "profile", "list"), &store); err != nil {
			t.Fatal(err)
		}
		return store
	}
	first := profileBinding{Account: "default", Config: config, ExpectedOwner: "101"}
	second := profileBinding{Account: "other", Config: config, ExpectedOwner: "202"}
	if store := read(); store.Current != "" || len(store.Profiles) != 2 || store.Profiles["first"] != first || store.Profiles["second"] != second {
		t.Fatalf("unexpected bindings: %+v", store)
	}
	profileTestRun(t, "profile", "use", "first")
	checkProfileResolution(t, first)
	checkProfileResolution(t, second, "-session-profile=second", "--expect-owner=202")
	explicit := profileBinding{Account: "other", Config: "explicit.yaml", ExpectedOwner: "303"}
	checkProfileResolution(t, explicit, "-account=other", "--config=explicit.yaml", "-expect-owner=303")
	checkProfileResolution(t, first)
	profileTestRun(t, "profile", "use", "second")
	checkProfileResolution(t, second)
	profileTestRun(t, "doctor", "--session-profile", "first")
	profileTestRun(t, "doctor")

	profileTestRun(t, "profile", "disconnect", "second")
	checkProfileResolution(t, profileBinding{})
	profileTestReject(t, "profile_failed:", "collect", "--session-profile=second")
	if store := read(); store.Current != "" || len(store.Profiles) != 1 || store.Profiles["first"] != first {
		t.Fatalf("unexpected bindings after disconnect: %+v", store)
	}
	for path, before := range sourceFiles {
		if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, before) {
			t.Fatalf("profile commands changed %s: %v", filepath.Base(path), err)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, profileFilename))
	if err != nil || bytes.Contains(data, []byte("synthetic-app-secret")) || bytes.Contains(data, []byte("proxy")) {
		t.Fatalf("unexpected profile file: %q, %v", data, err)
	}
	if runtime.GOOS != "windows" {
		for _, path := range []string{dir, filepath.Join(dir, profileFilename)} {
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm()&0077 != 0 {
				t.Fatalf("expected private profile permissions at %s: %v, %v", path, info, err)
			}
		}
	}
}

func TestProfileSelectionRejectsConflictingFlags(t *testing.T) {
	dir := profileTestDir(t)
	binding := profileBinding{Account: "default", Config: filepath.Join(t.TempDir(), "absent.yaml"), ExpectedOwner: "101"}
	if _, err := updateProfileStore(dir, func(store *profileStore) error {
		store.Profiles["first"] = binding
		store.Current = "first"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"collect", "--expect-owner=202"},
		{"archive", "fetch", "--session-profile", "first", "-expect-owner", "202"},
		{"archive", "update", "--expect-owner=202"},
		{"archive", "backfill", "--expect-owner=202"},
		{"archive", "update-folder", "--expect-owner=202"},
		{"folders", "collect", "--expect-owner=202"},
		{"folders", "edit", "--expect-owner=202"},
		{"messages", "recent", "--expect-owner=202"},
		{"messages", "send", "--expect-owner=202"},
		{"messages", "edit", "--expect-owner=202"},
		{"membership", "join", "--expect-owner=202"},
		{"membership", "join-invite", "--expect-owner=202"},
		{"membership", "leave", "--expect-owner=202"},
	} {
		want := "differs from"
		if args[0] == "collect" || args[0] == "folders" && args[1] == "collect" {
			want = "profile_failed:"
		}
		profileTestReject(t, want, args...)
	}
	for _, tc := range []struct {
		want string
		args []string
	}{
		{"invalid_arguments:", []string{"-expect-owner=202", "--expect-owner", "101"}},
		{"invalid_arguments:", []string{"-account", "other", "--account=default"}},
		{"invalid_arguments:", []string{"--config=other.yaml", "-config", binding.Config}},
		{"invalid_arguments:", []string{"--session-profile=unknown", "-session-profile", "first"}},
		{"profile_failed:", []string{"--session-profile=first", "-account=default"}},
		{"profile_failed:", []string{"--session-profile=first", "-config", binding.Config}},
		{"profile_failed:", []string{"--config", binding.Config}},
	} {
		profileTestReject(t, tc.want, append([]string{"collect"}, tc.args...)...)
	}
	path := filepath.Join(t.TempDir(), "inventory.sqlite")
	profileTestRun(t, "db", "import", "--db", path, "--profile", "sample-b", "--bind-owner", "202",
		filepath.Join("..", "..", "docs", "contracts", "inventory-v1", "examples", "b-complete.json"))
	profileTestReject(t, "owner_mismatch:",
		"folders", "collect", "--db", path, "--profile", "sample-b", "--session-profile=first")
}

func TestCorruptProfilesDoNotAffectExplicitOrOfflineCommands(t *testing.T) {
	dir := profileTestDir(t)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, profileFilename)
	for _, data := range []string{
		"]",
		"version: 2\nprofiles: {}\n",
		"version: 1\ncurrent: missing\nprofiles: {}\n",
		"version: 1\nprofiles: {}\nprofiles: {}\n",
		"version: 1\nprofiles: {first: {account: default, config: relative.yaml, expected_owner: '101'}}\n",
		"version: 1\nprofiles: {}\n---\n{}\n",
	} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		profileTestReject(t, "profile_failed:", "collect")
		profileTestReject(t, "profile_failed:", "collect", "--session-profile=first")
		profileTestReject(t, "invalid local profiles.yaml", "profile", "list")
		profileTestReject(t, "invalid local profiles.yaml", "profile", "use", "first")
		profileTestReject(t, "invalid local profiles.yaml", "profile", "disconnect", "first")
		if after, err := os.ReadFile(path); err != nil || string(after) != data {
			t.Fatalf("profile commands changed corrupt data: %q, %v", after, err)
		}
	}
	missing := filepath.Join(dir, "absent.yaml")
	profileTestReject(t, "startup_failed:", "collect", "-account=default", "--config", missing)
	profileTestRun(t, "archive", "import", "--db", filepath.Join(t.TempDir(), "archive.sqlite"), "--source", "desktop",
		"--account", "synthetic", profileTestExportPath(t))
	profileTestRun(t, "list", filepath.Join("..", "..", "docs", "contracts", "inventory-v1", "examples", "a-complete.json"))
	profileTestRun(t, "collect", "--help")
	profileTestRun(t, "--version")
}

func profileTestDir(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	switch runtime.GOOS {
	case "windows":
		t.Setenv("APPDATA", root)
	case "darwin":
		t.Setenv("HOME", root)
	default:
		t.Setenv("XDG_CONFIG_HOME", root)
	}
	dir, err := profileDir()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func profileTestExportPath(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "..", "docs", "examples", "archive-export", "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func profileTestRun(t *testing.T, args ...string) []byte {
	t.Helper()
	var out bytes.Buffer
	if code, err := run(t.Context(), args, &out, io.Discard); code != 0 || err != nil {
		t.Fatalf("%v = (%d, %v), output %s", args, code, err, &out)
	}
	return out.Bytes()
}

func profileTestReject(t *testing.T, want string, args ...string) {
	t.Helper()
	if code, err := run(t.Context(), args, io.Discard, io.Discard); code != 1 || err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("%v = (%d, %v), want %q", args, code, err, want)
	}
}

func checkProfileResolution(t *testing.T, want profileBinding, args ...string) {
	t.Helper()
	flags := flag.NewFlagSet("profile test", flag.ContinueOnError)
	var got profileBinding
	flags.StringVar(&got.Account, "account", "", "")
	flags.StringVar(&got.Config, "config", "", "")
	flags.StringVar(&got.ExpectedOwner, "expect-owner", "", "")
	selection := bindProfileFlags(flags, &got.Account, &got.Config, &got.ExpectedOwner)
	if err := flags.Parse(args); err != nil {
		t.Fatal(err)
	}
	if err := selection.resolve(true); err != nil || got != want {
		t.Fatalf("resolve %v = %+v, %v; want %+v", args, got, err, want)
	}
}
