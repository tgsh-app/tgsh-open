package gotdconfig

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/crypto"
	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

type fakeConnectUser struct {
	user  *tg.User
	err   error
	reads int
}

func (u *fakeConnectUser) Self(context.Context) (*tg.User, error) {
	u.reads++
	return u.user, u.err
}

func TestConnectSyntheticAccounts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gotd.cli.yaml")
	const config = `keychain: false
app_id: 41
app_hash: synthetic-first-hash
proxy: socks5://synthetic-user:synthetic-password@example.invalid:1080
default_account: second
accounts:
  second:
    app_id: 42
    app_hash: synthetic-second-hash
    proxy: synthetic-invalid-proxy
`
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TG_ACCOUNT", "second")

	for _, profile := range []struct {
		label, hash string
		appID       int
		userID      int64
		key         crypto.Key
	}{
		{label: "default", hash: "synthetic-first-hash", appID: 41, userID: 101, key: crypto.Key{1}},
		{label: "second", hash: "synthetic-second-hash", appID: 42, userID: 202, key: crypto.Key{2}},
	} {
		t.Run(profile.label, func(t *testing.T) {
			_, sessionPath, err := Select(path, profile.label)
			if err != nil {
				t.Fatal(err)
			}
			keyID := profile.key.ID()
			loader := session.Loader{Storage: &session.FileStorage{Path: sessionPath}}
			if err := loader.Save(t.Context(), &session.Data{DC: 2, AuthKey: profile.key[:], AuthKeyID: keyID[:]}); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(sessionPath)
			if err != nil {
				t.Fatal(err)
			}
			opts := ConnectOptions{Config: path, Account: profile.label}
			neverRun := func(context.Context, int, string, telegram.Options, identityCheck) error {
				t.Fatal("started a Telegram client before online checks passed")
				return nil
			}
			if profile.label == "second" {
				opts.Online = true
				if got := connect(t.Context(), opts, neverRun); got.Status != "proxy_invalid" {
					t.Fatalf("invalid configured proxy = %+v", got)
				}
				opts.Proxy = "socks5h://example.invalid:1081"
				opts.Online = false
			}
			if got := connect(t.Context(), opts, neverRun); got.Status != "online_required" {
				t.Fatalf("offline = %+v", got)
			}

			owner := fmt.Sprint(profile.userID)
			for _, tc := range []struct {
				name, expected, status, revealed string
				bot                              bool
				err                              error
			}{
				{name: "match", expected: owner, status: "verified", revealed: owner},
				{name: "without expectation", status: "verified", revealed: owner},
				{name: "mismatch", expected: "303", status: "owner_mismatch"},
				{name: "bot user", status: "session_unsupported", bot: true},
				{name: "flood wait", status: "flood_wait", err: tgerr.New(420, "FLOOD_WAIT_42")},
				{name: "revoked", status: "session_revoked", err: tgerr.New(401, "SESSION_REVOKED")},
				{name: "unregistered key", status: "session_revoked", err: tgerr.New(401, "AUTH_KEY_UNREGISTERED")},
				{name: "proxy dial failure", status: "connection_failed", err: &net.OpError{
					Op: "dial", Net: "tcp", Err: errors.New("socks5://synthetic-user:synthetic-password@example.invalid:1080"),
				}},
				{name: "timeout", status: "timeout", err: context.DeadlineExceeded},
				{name: "canceled", status: "interrupted", err: context.Canceled},
			} {
				t.Run(tc.name, func(t *testing.T) {
					opts.Online = true
					opts.ExpectedOwner = tc.expected
					user := &fakeConnectUser{user: &tg.User{
						ID: profile.userID, Bot: tc.bot, Phone: "synthetic-phone", Username: "synthetic-name",
					}, err: tc.err}
					runs := 0
					report := connect(t.Context(), opts, func(ctx context.Context, id int, hash string, settings telegram.Options, check identityCheck) error {
						runs++
						assertCurrentDevice(t, settings.Device)
						deadline, ok := ctx.Deadline()
						if !ok || time.Until(deadline) > time.Minute {
							t.Fatal("missing bounded network deadline")
						}
						if id != profile.appID || hash != profile.hash || !settings.NoUpdates || settings.Resolver == nil ||
							settings.RetryInterval != noTimedResend || len(settings.Middlewares) != 1 {
							t.Fatal("incorrect client settings for selected profile")
						}
						memory := &session.Loader{Storage: settings.SessionStorage}
						saved, err := memory.Load(ctx)
						if err != nil || !bytes.Equal(saved.AuthKey, profile.key[:]) {
							t.Fatal("incorrect session for selected profile")
						}
						if err := settings.SessionStorage.StoreSession(ctx, []byte("synthetic in-memory change")); err != nil {
							t.Fatal(err)
						}
						if err := check(ctx, user); err != nil {
							return fmt.Errorf("synthetic client wrapper: %w", err)
						}
						return nil
					})
					if runs != 1 || user.reads != 1 {
						t.Fatalf("client runs = %d, identity reads = %d", runs, user.reads)
					}
					if report.Status != tc.status || report.OwnerUserID != tc.revealed {
						t.Fatalf("connect report = %+v", report)
					}
					data, err := json.Marshal(report)
					if err != nil {
						t.Fatal(err)
					}
					want := fmt.Sprintf(`{"status":%q}`, tc.status)
					switch {
					case tc.revealed != "":
						want = fmt.Sprintf(`{"status":"verified","owner_user_id":%q}`, tc.revealed)
					case tc.status == "flood_wait":
						want = `{"status":"flood_wait","retry_after_seconds":42}`
					}
					if string(data) != want {
						t.Fatalf("connect JSON = %s, want %s", data, want)
					}
				})
			}
			after, err := os.ReadFile(sessionPath)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("connect changed the session file")
			}
		})
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != config {
		t.Fatal("connect changed the configuration")
	}
}

func TestConnectCancellationAndReconnect(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "account.yaml")
	const config = "keychain: false\napp_id: 42\napp_hash: synthetic-app-hash\n"
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	_, sessionPath, err := Select(path, "default")
	if err != nil {
		t.Fatal(err)
	}
	key := crypto.Key{7, 9}
	keyID := key.ID()
	loader := session.Loader{Storage: &session.FileStorage{Path: sessionPath}}
	if err := loader.Save(t.Context(), &session.Data{DC: 4, AuthKey: key[:], AuthKeyID: keyID[:]}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(sessionPath)
	if err != nil {
		t.Fatal(err)
	}
	opts := ConnectOptions{Config: path, Account: "default", Online: true, ExpectedOwner: "101"}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if report := connect(ctx, opts, func(context.Context, int, string, telegram.Options, identityCheck) error {
		t.Fatal("started a client with an already canceled context")
		return nil
	}); report.Status != "interrupted" {
		t.Fatalf("canceled preflight = %+v", report)
	}
	var firstStorage session.Storage
	var firstDevice telegram.DeviceConfig
	for attempt := range 3 {
		ctx, cancel := context.WithCancel(t.Context())
		runs := 0
		report := connect(ctx, opts, func(ctx context.Context, id int, hash string, settings telegram.Options, check identityCheck) error {
			runs++
			assertCurrentDevice(t, settings.Device)
			if id != 42 || hash != "synthetic-app-hash" {
				t.Fatal("reconnect changed application credentials")
			}
			saved, err := (&session.Loader{Storage: settings.SessionStorage}).Load(ctx)
			if err != nil || !bytes.Equal(saved.AuthKey, key[:]) {
				t.Fatal("reconnect did not reload the selected authorization")
			}
			if attempt == 0 {
				firstStorage, firstDevice = settings.SessionStorage, settings.Device
				if err := settings.SessionStorage.StoreSession(ctx, []byte("discard on cancel")); err != nil {
					t.Fatal(err)
				}
				cancel()
				return ctx.Err()
			}
			if settings.SessionStorage == firstStorage || !reflect.DeepEqual(settings.Device, firstDevice) {
				t.Fatal("reconnect reused canceled storage or changed device identity")
			}
			return check(ctx, &fakeConnectUser{user: &tg.User{ID: 101}})
		})
		cancel()
		want := ConnectResult{Status: "verified", OwnerUserID: "101"}
		if attempt == 0 {
			want = ConnectResult{Status: "interrupted"}
		}
		if runs != 1 || report != want {
			t.Fatalf("attempt %d: client runs = %d, report = %+v, want %+v", attempt, runs, report, want)
		}
	}
	after, err := os.ReadFile(sessionPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("cancel or reconnect changed the session file")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != config {
		t.Fatal("cancel or reconnect changed the configuration")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Fatal("cancel or reconnect created extra files")
	}
}

type identityInvoker func(context.Context, bin.Encoder, bin.Decoder) error

func (f identityInvoker) Invoke(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
	return f(ctx, in, out)
}

func TestConnectIdentityEncodingRejectsReplay(t *testing.T) {
	next := identityInvoker(func(_ context.Context, in bin.Encoder, _ bin.Decoder) error {
		var first, second bin.Buffer
		if err := in.Encode(&first); err != nil {
			return err
		}
		return in.Encode(&second)
	})
	req := &tg.UsersGetUsersRequest{ID: []tg.InputUserClass{&tg.InputUserSelf{}}}
	if err := singleIdentityEncoding()(next)(t.Context(), req, nil); err == nil || !strings.Contains(err.Error(), "already encoded") {
		t.Fatalf("identity replay = %v", err)
	}
}
