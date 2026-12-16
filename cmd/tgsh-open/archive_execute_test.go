package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/archivefetch"
)

func TestArchiveExecuteCLI(t *testing.T) {
	dir := profileTestDir(t)
	b := profileBinding{Account: "demo", ExpectedOwner: "101", Config: filepath.Join(t.TempDir(), "PRIVATE.yaml")}
	if _, err := updateProfileStore(dir, func(store *profileStore) error {
		store.Profiles["first"] = b
		other := b
		other.Account = "second"
		store.Profiles["other"] = other
		store.Current = "first"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "PRIVATE.sqlite")
	if _, err := archivedb.Import(t.Context(), path, "desktop", profileTestExportPath(t)); err != nil {
		t.Fatal(err)
	}
	base := []string{"archive", "execute", "--db", path, "--account", "demo", "--owner", "101", "--peer-type", "channel", "--peer-id", "725",
		"--from", "2020-01-01", "--to", "2020-01-01", "--timezone", "UTC", "--types", "photo,document", "--execution-forbidden"}
	check := func(code int, args ...string) string {
		t.Helper()
		var out, diag bytes.Buffer
		got, err := run(t.Context(), args, &out, &diag)
		if got != code || (err != nil) != (code == 1) || diag.Len() != 0 || strings.Contains(out.String(), "PRIVATE") || code == 1 && out.Len() != 0 {
			t.Fatalf("exit %d %v %s %s", got, err, &out, &diag)
		}
		return out.String()
	}
	check(1, append(slices.Clone(base), "--online")...)
	check(1, append(slices.Clone(base), "--session-profile", "first")...)
	check(1, append(slices.Clone(base), "--online", "--session-profile", "other")...)
	args := append(slices.Clone(base), "--online", "--session-profile", "first")
	for _, extra := range [][]string{{"--peer-id", "725"}, {"--owner", "102"}, {"--types", "photo"}, {"--online=false"}, {"--execution-forbidden=false"}, {"--config", "other"}, {"--filter", "own"}, {"--as-of", "2026-01-01T00:00:00Z"}, {"--plan", "external.json"}, {"--feed", "replies"}} {
		check(1, append(slices.Clone(args), extra...)...)
	}
	var report archivefetch.Execution
	raw := check(2, args...)
	if err := json.Unmarshal([]byte(raw), &report); err != nil || report.After.Decision != "blocked" || len(report.Steps) != 0 {
		t.Fatal(raw)
	}
	if help := check(0, "archive", "execute", "--help"); !strings.Contains(help, "--online") || !strings.Contains(help, "сессия") {
		t.Fatal(help)
	}
	// Execution flags never turn an offline request into a live one.
	var out bytes.Buffer
	code, err := run(t.Context(), []string{"archive", "plan", "--online"}, &out, &bytes.Buffer{})
	if code != 1 || err != nil || !strings.Contains(out.String(), "refused") {
		t.Fatal(code, err, &out)
	}
}
