package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/collector"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
	"github.com/tgsh-app/tgsh-open/internal/inventorydb"
)

const untrustedCollectError = "synthetic-secret socks5://user:password@proxy.invalid:1080 /synthetic/config.yaml owner=424242 expected=434343\nforged SDK message"

func TestCollectCLIStreamsAndExitCodes(t *testing.T) {
	for _, folders := range []bool{false, true} {
		for _, scenario := range []string{"complete", "main partial", "archive partial", "after disconnect", "partial disconnect", "owner mismatch", "self failure", "connection failure", "flood wait", "partial flood wait", "output failure", "storage failure"} {
			t.Run(fmt.Sprintf("folders=%t/%s", folders, scenario), func(t *testing.T) {
				if !folders && scenario == "storage failure" {
					return
				}
				var stdout, stderr bytes.Buffer
				var out io.Writer = &stdout
				if scenario == "output failure" {
					out = collectFailingWriter{}
				}
				var failure error
				warning, wantCategory := "", ""
				wantCode := 0
				partial := strings.Contains(scenario, "partial")
				if partial {
					wantCode = 2
					name := "main"
					if scenario == "archive partial" {
						name = "archive"
					}
					warning = name + ": partial/read_error (0 rows); collect again for a complete observation.\n"
				}
				switch scenario {
				case "owner mismatch":
					failure, wantCategory = collector.SafeError(gotdconfig.ErrOwnerMismatch, collector.IdentityFailure), "owner_mismatch:"
				case "self failure":
					failure, wantCategory = collector.SafeError(errors.New(untrustedCollectError), collector.IdentityFailure), "identity_failed:"
				case "connection failure":
					failure, wantCategory = collector.SafeError(errors.New(untrustedCollectError), collector.ConnectionFailure), "connection_failed:"
				case "flood wait":
					failure, wantCategory = collector.SafeError(tgerr.New(420, "FLOOD_WAIT_42"), collector.ReadFailure), "flood_wait: retry_after_seconds=42;"
				case "partial flood wait":
					warning += collector.SafeError(tgerr.New(420, "FLOOD_WAIT_42"), collector.ReadFailure).Error() + "\n"
				case "after disconnect", "partial disconnect":
					warning += "connection ended after observation: " + collector.SafeError(errors.New(untrustedCollectError), collector.ConnectionFailure).Error() + "\n"
				case "output failure":
					wantCode, wantCategory = 1, "output_failed:"
				case "storage failure":
					wantCode, wantCategory = 1, "storage_failed:"
				}
				if failure != nil {
					wantCode = 1
				}
				args := []string{"--account", "synthetic"}
				var code int
				var err error
				if folders {
					db := filepath.Join(t.TempDir(), "inventory.sqlite")
					args = append([]string{"collect", "--db", db, "--profile", "synthetic"}, args...)
					code, err = runFoldersWithCollector(t.Context(), args, out, &stderr, func(_ context.Context, _ collector.Options, diagnostics io.Writer) (string, *folderinventory.Snapshot, error) {
						fmt.Fprint(diagnostics, warning)
						if failure != nil {
							return "", nil, fmt.Errorf("%s: %w", untrustedCollectError, failure)
						}
						owner := "424242"
						if scenario == "storage failure" {
							// Simulate a conflicting profile binding between preflight and save.
							if _, err := inventorydb.SaveFolders(t.Context(), db, "synthetic", "434343", folderinventory.Snapshot{ObservedAt: time.Now().UTC(), Complete: true, Folders: []folderinventory.Folder{}}); err != nil {
								t.Fatal(err)
							}
						}
						return owner, &folderinventory.Snapshot{ObservedAt: time.Now().UTC(), Complete: !partial, Folders: []folderinventory.Folder{{ID: 2, Title: "Synthetic data"}}}, nil
					})
				} else {
					code, err = runCollect(t.Context(), args, out, &stderr, func(_ context.Context, _ collector.Options, diagnostics io.Writer) (*inventory.Observation, error) {
						fmt.Fprint(diagnostics, warning)
						if failure != nil {
							return nil, fmt.Errorf("%s: %w", untrustedCollectError, failure)
						}
						observation := &inventory.Observation{Format: "inventory", Source: "gotd", Version: "1", OwnerUserID: "424242",
							StartedAt: "2025-01-01T00:00:00Z", FinishedAt: "2025-01-01T00:00:01Z",
							Folders: inventory.Folders{
								Main:    inventory.Folder{Status: inventory.Complete, Count: "0", Dialogs: []inventory.Dialog{}},
								Archive: inventory.Folder{Status: inventory.Complete, Count: "0", Dialogs: []inventory.Dialog{}},
							}}
						if partial {
							folder := &observation.Folders.Main
							if scenario == "archive partial" {
								folder = &observation.Folders.Archive
							}
							folder.Status, folder.Reason = inventory.Partial, inventory.ReadError
						}
						return observation, nil
					})
				}
				if code != wantCode || (err != nil) != (wantCategory != "") {
					t.Fatalf("code=%d error=%v stdout=%s stderr=%s", code, err, &stdout, &stderr)
				}
				// Match main's final stderr write as well as collector diagnostics.
				if err != nil {
					if !strings.HasPrefix(err.Error(), wantCategory) {
						t.Fatalf("error=%v, want %s", err, wantCategory)
					}
					fmt.Fprintln(&stderr, err)
				}
				assertCollectCLIErrorSafe(t, stderr.String())
				if code == 1 {
					if stdout.Len() != 0 {
						t.Fatalf("failure stdout=%s", &stdout)
					}
				} else {
					var payload map[string]any
					if json.Unmarshal(stdout.Bytes(), &payload) != nil || payload["owner_user_id"] != "424242" {
						t.Fatalf("JSON contract lost: %s", &stdout)
					}
					if folders && !strings.Contains(stdout.String(), "Synthetic data") {
						t.Fatalf("folder data lost: %s", &stdout)
					}
					if stderr.String() != warning {
						t.Fatalf("stderr=%q, want %q", stderr.String(), warning)
					}
				}
			})
		}
	}
}

func TestCollectCLIStartupErrorsAreSafe(t *testing.T) {
	profileTestDir(t)
	for _, command := range [][]string{{"collect"}, {"folders", "collect", "--db", filepath.Join(t.TempDir(), "inventory.sqlite"), "--profile", "synthetic"}} {
		for _, tc := range []struct {
			args []string
			want string
		}{
			{[]string{"--timeout=" + untrustedCollectError}, "invalid_arguments:"},
			{[]string{"--limit=" + untrustedCollectError}, "invalid_arguments:"},
			{[]string{"--expect-owner=" + untrustedCollectError}, "invalid_arguments:"},
			{[]string{"--" + untrustedCollectError}, "invalid_arguments:"},
			{[]string{"--session-profile=" + untrustedCollectError}, "profile_failed:"},
			{[]string{"--account", untrustedCollectError, "--config", filepath.Join(t.TempDir(), "synthetic-secret.yaml")}, "startup_failed:"},
			{[]string{"--account", "default", "--config", filepath.Join(t.TempDir(), "synthetic-secret.yaml")}, "startup_failed:"},
		} {
			var stdout, stderr bytes.Buffer
			args := append(append([]string{}, command...), tc.args...)
			code, err := run(t.Context(), args, &stdout, &stderr)
			if code != 1 || err == nil || !strings.HasPrefix(err.Error(), tc.want) || stdout.Len() != 0 {
				t.Fatalf("%s: code=%d error=%v stdout=%s", command, code, err, &stdout)
			}
			fmt.Fprintln(&stderr, err)
			assertCollectCLIErrorSafe(t, stderr.String())
		}
	}
}

type collectFailingWriter struct{}

func (collectFailingWriter) Write([]byte) (int, error) { return 0, errors.New(untrustedCollectError) }

func assertCollectCLIErrorSafe(t *testing.T, text string) {
	t.Helper()
	for _, forbidden := range []string{"424242", "434343", "synthetic-secret", "password", "proxy.invalid", "/synthetic", "forged SDK message", "FLOOD_WAIT"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("stderr contains %q: %s", forbidden, text)
		}
	}
}
