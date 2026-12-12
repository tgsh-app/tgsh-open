package collector

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

const untrustedCollectionMessage = "synthetic-secret socks5://user:password@proxy.invalid:1080 /synthetic/session.json messages.getDialogs owner=424242 expected=434343\nforged diagnostic"

func TestCollectionSafeError(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		stage FailureStage
		want  string
	}{
		{"arguments", errors.New(untrustedCollectionMessage), ArgumentsFailure, "invalid_arguments:"},
		{"profile", errors.New(untrustedCollectionMessage), ProfileFailure, "profile_failed:"},
		{"startup", &os.PathError{Op: "open", Path: untrustedCollectionMessage, Err: os.ErrNotExist}, StartupFailure, "startup_failed:"},
		{"identity", errors.New(untrustedCollectionMessage), IdentityFailure, "identity_failed:"},
		{"owner", fmt.Errorf("%s: %w", untrustedCollectionMessage, gotdconfig.ErrOwnerMismatch), IdentityFailure, "owner_mismatch:"},
		{"read", tgerr.New(500, untrustedCollectionMessage), ReadFailure, "read_failed:"},
		{"connection", errors.New(untrustedCollectionMessage), ConnectionFailure, "connection_failed:"},
		{"transport", &net.OpError{Op: untrustedCollectionMessage, Net: "tcp", Err: io.EOF}, ReadFailure, "connection_failed:"},
		{"timeout", fmt.Errorf("%s: %w", untrustedCollectionMessage, context.DeadlineExceeded), ConnectionFailure, "timeout:"},
		{"cancel", context.Canceled, ReadFailure, "interrupted:"},
		{"revoked", tgerr.New(401, "SESSION_REVOKED"), IdentityFailure, "session_revoked:"},
		{"storage", errors.New(untrustedCollectionMessage), StorageFailure, "storage_failed:"},
		{"output", errors.New(untrustedCollectionMessage), OutputFailure, "output_failed:"},
		{"clock", errors.New(untrustedCollectionMessage), ClockFailure, "clock_changed:"},
		{"flood", fmt.Errorf("%s: %w", untrustedCollectionMessage, tgerr.New(420, "FLOOD_WAIT_42")), ReadFailure, "flood_wait: retry_after_seconds=42;"},
		{"joined flood", fmt.Errorf("%s: %w", untrustedCollectionMessage, errors.Join(tgerr.New(420, "FLOOD_WAIT_12"), tgerr.New(420, "FLOOD_WAIT_60"))), ReadFailure, "flood_wait: retry_after_seconds=60;"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := SafeError(tc.err, tc.stage)
			if !strings.HasPrefix(got.Error(), tc.want) || !strings.Contains(got.Error(), ";") && !strings.Contains(got.Error(), ".") {
				t.Fatalf("safe error = %q, want category and action %q", got, tc.want)
			}
			assertCollectionDiagnosticSafe(t, got.Error())
			if errors.Unwrap(got) != nil {
				t.Fatal("safe error exposes its cause")
			}
			if wrapped := SafeError(fmt.Errorf("%s: %w", untrustedCollectionMessage, got), StartupFailure); wrapped != got {
				t.Fatalf("safe category was lost: %v", wrapped)
			}
		})
	}
	if SafeError(nil, ReadFailure) != nil {
		t.Fatal("nil error became a failure")
	}
}

func TestCollectionDiagnosticsWithSyntheticConnection(t *testing.T) {
	for _, folders := range []bool{false, true} {
		for _, scenario := range []string{"complete", "wrong owner", "self failure", "before disconnect", "after disconnect", "partial disconnect", "main failure", "archive failure", "pinned failure", "rules failure", "flood wait"} {
			t.Run(fmt.Sprintf("folders=%t/%s", folders, scenario), func(t *testing.T) {
				if !folders && scenario == "rules failure" {
					return
				}
				failed := errors.New(untrustedCollectionMessage)
				rpcCalls := 0
				rpc := dialogRPC{
					filters: &tg.MessagesDialogFilters{Filters: []tg.DialogFilterClass{&tg.DialogFilter{ID: 2, Groups: true}}},
					getDialogs: func(_ context.Context, req *tg.MessagesGetDialogsRequest) (tg.MessagesDialogsClass, error) {
						rpcCalls++
						if scenario == "main failure" && req.FolderID == 0 || (scenario == "archive failure" || scenario == "partial disconnect") && req.FolderID == 1 {
							return nil, failed
						}
						if scenario == "flood wait" && req.FolderID == 1 {
							return nil, fmt.Errorf("%s: %w", untrustedCollectionMessage, tgerr.New(420, "FLOOD_WAIT_42"))
						}
						return &tg.MessagesDialogs{Dialogs: []tg.DialogClass{chat(int64(700 + req.FolderID))}}, nil
					},
					getPinnedDialogs: func(_ context.Context, req *tg.MessagesGetPinnedDialogsRequest) (*tg.MessagesPeerDialogs, error) {
						rpcCalls++
						if scenario == "pinned failure" && req.FolderID == 0 {
							return nil, failed
						}
						return &tg.MessagesPeerDialogs{}, nil
					},
				}
				conn := fakeConnection{owner: &tg.User{ID: 424242}}
				expected := "424242"
				wantCategory := ""
				switch scenario {
				case "wrong owner":
					expected, wantCategory = "434343", "owner_mismatch:"
				case "self failure":
					conn.selfErr, wantCategory = failed, "identity_failed:"
				case "before disconnect":
					conn.beforeErr, wantCategory = failed, "connection_failed:"
				case "after disconnect", "partial disconnect":
					conn.afterErr = failed
				case "rules failure":
					rpc.filtersErr, wantCategory = failed, "read_failed:"
				}
				conn.api = tg.NewClient(rpc)
				// A nil API proves identity failures happen before any data RPC.
				if scenario == "wrong owner" || scenario == "self failure" {
					conn.api = nil
				}
				var diagnostics, payload bytes.Buffer
				var err error
				partial := scenario == "partial disconnect" || scenario == "main failure" || scenario == "archive failure" || scenario == "pinned failure" || scenario == "flood wait"
				if folders {
					owner, snapshot, failure := observeFolders(t.Context(), conn, expected, &diagnostics)
					err = failure
					if snapshot != nil {
						if owner != "424242" || snapshot.Complete == partial || len(snapshot.Folders) != 1 {
							t.Fatalf("snapshot = %+v, owner=%s", snapshot, owner)
						}
						if err := inventory.WriteJSON(&payload, snapshot); err != nil {
							t.Fatal(err)
						}
					} else if wantCategory == "" {
						t.Fatal("missing snapshot")
					}
				} else {
					observation, failure := observe(t.Context(), conn, Options{ExpectedOwner: expected}, &diagnostics)
					err = failure
					if observation != nil {
						if observation.OwnerUserID != "424242" || observation.Summary().Complete == partial {
							t.Fatalf("observation = %+v", observation)
						}
						if err := inventory.WriteJSON(&payload, observation); err != nil {
							t.Fatal(err)
						}
					} else if wantCategory == "" {
						t.Fatal("missing observation")
					}
				}
				if wantCategory != "" {
					if err == nil || !strings.HasPrefix(err.Error(), wantCategory) || payload.Len() != 0 || diagnostics.Len() != 0 || rpcCalls != 0 {
						t.Fatalf("failure=%v, stdout=%s, stderr=%s, calls=%d", err, &payload, &diagnostics, rpcCalls)
					}
					assertCollectionDiagnosticSafe(t, err.Error())
					return
				}
				if err != nil || rpcCalls != 4 {
					t.Fatalf("failure=%v, calls=%d", err, rpcCalls)
				}
				assertCollectionDiagnosticSafe(t, diagnostics.String())
				if partial && (!strings.Contains(diagnostics.String(), "partial/read_error") || !strings.Contains(payload.String(), `"read_error"`)) {
					t.Fatalf("lost incomplete status: stdout=%s, stderr=%s", &payload, &diagnostics)
				}
				if scenario == "flood wait" && !strings.Contains(diagnostics.String(), "flood_wait: retry_after_seconds=42;") {
					t.Fatalf("lost retry delay: %s", &diagnostics)
				}
				if (scenario == "after disconnect" || scenario == "partial disconnect") && !strings.Contains(diagnostics.String(), "connection ended after observation: connection_failed:") {
					t.Fatalf("lost connection diagnostic: %s", &diagnostics)
				}
				if scenario == "complete" {
					if diagnostics.Len() != 0 {
						t.Fatalf("unexpected stderr: %s", &diagnostics)
					}
					for _, id := range []string{`"peer_id": "700"`, `"peer_id": "701"`} {
						if !strings.Contains(payload.String(), id) {
							t.Fatalf("contract data missing %s: %s", id, &payload)
						}
					}
				}
			})
		}
	}
}

func assertCollectionDiagnosticSafe(t *testing.T, text string) {
	t.Helper()
	for _, forbidden := range []string{"424242", "434343", "synthetic-secret", "password", "proxy.invalid", "/synthetic", "messages.get", "forged diagnostic", "synthetic SDK wrapper", "SESSION_REVOKED", "FLOOD_WAIT"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("diagnostic contains %q: %s", forbidden, text)
		}
	}
}
