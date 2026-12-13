package gotdconfig

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/crypto"
	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

var syntheticQRApp = QRCredentials{AppID: 42, AppHash: "00112233445566778899aabbccddeeff"}

func storeSyntheticQRSession(t *testing.T, ctx context.Context, storage session.Storage) {
	t.Helper()
	key := crypto.Key{7, 9}
	id := key.ID()
	loader := session.Loader{Storage: storage}
	if err := loader.Save(ctx, &session.Data{DC: 4, AuthKey: key[:], AuthKeyID: id[:]}); err != nil {
		t.Fatal(err)
	}
}

func TestQRLoginPersistsCompatibleSession(t *testing.T) {
	for _, tc := range []struct {
		name, expected, proxy string
		publisher             bool
	}{
		{name: "direct"},
		{name: "SOCKS5", expected: "101", proxy: "socks5://proxy-user:proxy-secret@proxy.example.invalid:1080"},
		{name: "SOCKS5h", expected: "101", proxy: "socks5h://proxy.example.invalid:1080"},
		{name: "publisher with SOCKS5", expected: "101", proxy: "socks5://proxy-user:proxy-secret@proxy.example.invalid:1080", publisher: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "new", "account.yaml")
			creds := syntheticQRApp
			creds.Password = "synthetic second factor"
			creds.Publisher = tc.publisher
			storedHash := creds.AppHash
			if tc.publisher {
				t.Setenv("APP_ID", "")
				storedHash = ""
			}
			var loginDevice telegram.DeviceConfig
			owner, err := qrLogin(t.Context(), path, tc.expected, tc.proxy, creds, nil,
				func(ctx context.Context, got QRCredentials, settings telegram.Options, _ qrDisplay) (*tg.AuthAuthorization, error) {
					assertCurrentDevice(t, settings.Device)
					loginDevice = settings.Device
					deadline, ok := ctx.Deadline()
					if !ok || time.Until(deadline) > QRLoginTimeout || got != creds {
						t.Fatal("login was not bounded or did not receive supplied credentials")
					}
					if settings.Resolver == nil {
						t.Fatal("login did not provide a resolver to the client")
					}
					entries, err := os.ReadDir(filepath.Dir(path))
					if err != nil || len(entries) != 0 {
						t.Fatal("wrote authorization data before checking owner")
					}
					storeSyntheticQRSession(t, ctx, settings.SessionStorage)
					return &tg.AuthAuthorization{User: &tg.User{ID: 101}}, nil
				})
			if err != nil || owner != "101" {
				t.Fatalf("login owner = %q, error = %v", owner, err)
			}
			account, sessionPath, err := Select(path, "default")
			if err != nil || account.AppID != creds.AppID || account.AppHash != storedHash {
				t.Fatal("generated config did not select the supplied app and session")
			}
			contents, err := os.ReadFile(path)
			if err != nil || account.Proxy != "" || strings.Contains(string(contents), "proxy-secret") ||
				(tc.publisher && strings.Contains(string(contents), creds.AppHash)) ||
				strings.Contains(string(contents), creds.Password) || strings.Contains(string(contents), "password") {
				t.Fatal("configuration is unreadable or exposes credentials")
			}
			entries, err := os.ReadDir(filepath.Dir(path))
			if err != nil || len(entries) != 2 {
				t.Fatal("did not save exactly one config and one session")
			}
			if status := CheckLocal(t.Context(), path, "default"); status != LocalReady {
				t.Fatalf("generated session failed existing local checks: %s", status)
			}
			if report := Connect(t.Context(), ConnectOptions{Account: "default", Config: path, ExpectedOwner: owner}); report.Status != "online_required" {
				t.Fatalf("generated session failed connect preflight: %+v", report)
			}
			before, err := os.ReadFile(sessionPath)
			if err != nil {
				t.Fatal(err)
			}
			report := connect(t.Context(), ConnectOptions{Account: "default", Config: path, ExpectedOwner: owner, Online: true},
				func(ctx context.Context, id int, hash string, settings telegram.Options, check identityCheck) error {
					assertCurrentDevice(t, settings.Device)
					if id != creds.AppID || hash != storedHash || !reflect.DeepEqual(settings.Device, loginDevice) {
						t.Fatal("saved session changed credentials or device identity")
					}
					return check(ctx, &fakeConnectUser{user: &tg.User{ID: 101}})
				})
			if report.Status != "verified" || report.OwnerUserID != owner {
				t.Fatalf("saved session connect = %+v", report)
			}
			// Construct both existing-session clients without Run: no dial or login.
			for _, newClient := range []func(context.Context, string, string, string, ...telegram.Middleware) (*telegram.Client, error){
				NewClient, NewClientWithoutTimedResends,
			} {
				if client, err := newClient(t.Context(), path, "default", tc.proxy); err != nil || client == nil {
					t.Fatalf("open saved session: %v", err)
				}
			}
			after, err := os.ReadFile(sessionPath)
			if err != nil || string(after) != string(before) {
				t.Fatal("opening the saved session changed its file")
			}
			if runtime.GOOS != "windows" {
				for name, mode := range map[string]os.FileMode{filepath.Dir(path): 0700, path: 0600, sessionPath: 0600} {
					info, err := os.Stat(name)
					if err != nil || info.Mode().Perm() != mode {
						t.Fatalf("expected private mode %o for %s", mode, filepath.Base(name))
					}
				}
			}
		})
	}
}

func TestQRLoginCancellationAndRetry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "account.yaml")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if owner, err := qrLogin(ctx, path, "101", "", syntheticQRApp, nil,
		func(context.Context, QRCredentials, telegram.Options, qrDisplay) (*tg.AuthAuthorization, error) {
			t.Fatal("started QR login with an already canceled context")
			return nil, nil
		}); owner != "" || !errors.Is(err, errQRInterrupted) {
		t.Fatalf("canceled preflight: owner = %q, error = %v", owner, err)
	}
	var firstDevice telegram.DeviceConfig
	for attempt := range 2 {
		ctx, cancel := context.WithCancel(t.Context())
		runs := 0
		owner, err := qrLogin(ctx, path, "101", "", syntheticQRApp, nil,
			func(ctx context.Context, creds QRCredentials, settings telegram.Options, _ qrDisplay) (*tg.AuthAuthorization, error) {
				runs++
				assertCurrentDevice(t, settings.Device)
				if creds != syntheticQRApp {
					t.Fatal("retry changed the explicitly supplied credentials")
				}
				if _, err := (&session.Loader{Storage: settings.SessionStorage}).Load(ctx); !errors.Is(err, session.ErrNotFound) {
					t.Fatal("retry inherited authorization storage from a canceled login")
				}
				storeSyntheticQRSession(t, ctx, settings.SessionStorage)
				if attempt == 0 {
					firstDevice = settings.Device
					cancel()
				} else if !reflect.DeepEqual(settings.Device, firstDevice) {
					t.Fatal("QR retry changed device identity")
				}
				return &tg.AuthAuthorization{User: &tg.User{ID: 101}}, nil
			})
		cancel()
		if runs != 1 {
			t.Fatalf("attempt %d started %d clients", attempt, runs)
		}
		if attempt == 0 {
			if owner != "" || !errors.Is(err, errQRInterrupted) {
				t.Fatalf("canceled login: owner = %q, error = %v", owner, err)
			}
			if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("canceled login left a destination directory")
			}
		} else if owner != "101" || err != nil {
			t.Fatalf("retried login: owner = %q, error = %v", owner, err)
		}
	}
	if status := CheckLocal(t.Context(), path, "default"); status != LocalReady {
		t.Fatalf("retried session failed local checks: %s", status)
	}
}

func TestQRLoginRejectsInvalidProxyBeforeDestination(t *testing.T) {
	const invalid = "socks5://proxy-user:proxy%zzsecret@proxy.example.invalid:1080"
	parent := t.TempDir()
	for _, path := range []string{filepath.Join(parent, "new", "account.yaml"), filepath.Join(parent, "account.yaml")} {
		owner, err := qrLogin(t.Context(), path, "", invalid, syntheticQRApp, nil,
			func(context.Context, QRCredentials, telegram.Options, qrDisplay) (*tg.AuthAuthorization, error) {
				t.Fatal("started authorization despite invalid proxy")
				return nil, nil
			})
		if owner != "" || err != errQRProxyInvalid {
			t.Fatal("expected a redacted proxy error before destination setup")
		}
	}
	entries, err := os.ReadDir(parent)
	if err != nil || len(entries) != 0 {
		t.Fatal("invalid proxy changed the destination")
	}
}

func TestQRLoginFailureDiscardsSession(t *testing.T) {
	for _, tc := range []struct {
		name        string
		expected    string
		proxy       string
		user        *tg.User
		runErr      error
		want        error
		cancel      bool
		omitStorage bool
	}{
		{name: "owner mismatch", expected: "202", user: &tg.User{ID: 101}, want: ErrOwnerMismatch},
		{name: "not a user account", user: &tg.User{ID: 101, Bot: true}, want: errQRIdentity},
		{name: "cancel after authorization", user: &tg.User{ID: 101}, cancel: true, want: errQRInterrupted},
		{name: "expired token", runErr: tgerr.New(400, "AUTH_TOKEN_EXPIRED"), want: errQRExpired},
		{name: "deadline", runErr: context.DeadlineExceeded, want: errQRExpired},
		{name: "password rejected", runErr: auth.ErrPasswordInvalid, want: errQRPasswordInvalid},
		{name: "invalid storage", user: &tg.User{ID: 101}, omitStorage: true, want: errQRSessionInvalid},
		{name: "opaque error after authorization", user: &tg.User{ID: 101},
			runErr: errors.New("tg://login?token=synthetic-secret with synthetic-password"), want: errQRLoginFailed},
		{name: "application credentials in SDK error", runErr: fmt.Errorf("rejected app %d, hash %s", syntheticQRApp.AppID, syntheticQRApp.AppHash), want: errQRLoginFailed},
		{name: "proxy dial failure", proxy: "socks5://user:synthetic-proxy-secret@proxy.example.invalid:1080",
			runErr: errors.New("dial through socks5://user:synthetic-proxy-secret@proxy.example.invalid:1080"), want: errQRLoginFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "new", "login.yaml")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			runs := 0
			owner, err := qrLogin(ctx, path, tc.expected, tc.proxy, syntheticQRApp, nil,
				func(ctx context.Context, _ QRCredentials, settings telegram.Options, _ qrDisplay) (*tg.AuthAuthorization, error) {
					runs++
					if !tc.omitStorage {
						storeSyntheticQRSession(t, ctx, settings.SessionStorage)
					}
					if tc.cancel {
						cancel()
					}
					return &tg.AuthAuthorization{User: tc.user}, tc.runErr
				})
			if owner != "" || !errors.Is(err, tc.want) {
				t.Fatalf("failed login returned a nonempty owner or an error other than %v", tc.want)
			}
			if runs != 1 {
				t.Fatalf("login started %d clients, want 1", runs)
			}
			if strings.Contains(err.Error(), "synthetic") || strings.Contains(err.Error(), "101") || strings.Contains(err.Error(), syntheticQRApp.AppHash) {
				t.Fatal("failure disclosed credentials or unverified owner")
			}
			if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("failed login left a local session directory")
			}
		})
	}
}

func TestQRLoginRefusesExistingDestination(t *testing.T) {
	path := filepath.Join(t.TempDir(), "existing.yaml")
	sessionPath := filepath.Join(filepath.Dir(path), "existing-session.json")
	const before = "existing configuration or session"
	for _, file := range []string{path, sessionPath} {
		if err := os.WriteFile(file, []byte(before), 0600); err != nil {
			t.Fatal(err)
		}
	}
	owner, err := qrLogin(t.Context(), path, "", "", syntheticQRApp, nil,
		func(context.Context, QRCredentials, telegram.Options, qrDisplay) (*tg.AuthAuthorization, error) {
			t.Fatal("started authorization despite existing directory")
			return nil, nil
		})
	if owner != "" || !errors.Is(err, errQRPathExists) {
		t.Fatalf("login owner = %q, error = %v", owner, err)
	}
	for _, file := range []string{path, sessionPath} {
		data, err := os.ReadFile(file)
		if err != nil || string(data) != before {
			t.Fatal("existing data changed")
		}
	}
}

func TestQRLoginDoesNotOverwriteConflictingConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "login.yaml")
	const before = "file created by another process during login"
	owner, err := qrLogin(t.Context(), path, "", "", syntheticQRApp, nil,
		func(ctx context.Context, _ QRCredentials, settings telegram.Options, _ qrDisplay) (*tg.AuthAuthorization, error) {
			if err := os.WriteFile(path, []byte(before), 0600); err != nil {
				t.Fatal(err)
			}
			storeSyntheticQRSession(t, ctx, settings.SessionStorage)
			return &tg.AuthAuthorization{User: &tg.User{ID: 101}}, nil
		})
	if owner != "" || !errors.Is(err, errQRPublish) {
		t.Fatalf("login owner = %q, error = %v", owner, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != before {
		t.Fatal("conflicting file changed")
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 {
		t.Fatal("failed persistence left credential or session files")
	}
}

type qrInvoker func(in bin.Encoder, out bin.Decoder) error

func (f qrInvoker) Invoke(_ context.Context, in bin.Encoder, out bin.Decoder) error {
	return f(in, out)
}

func TestAuthorizeQRRefreshAndMigration(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	loggedIn := make(chan struct{}, 1)
	var exports, migrated, imports, shown int
	api := tg.NewClient(qrInvoker(func(in bin.Encoder, out bin.Decoder) error {
		var result tg.AuthLoginTokenClass
		switch req := in.(type) {
		case *tg.AuthExportLoginTokenRequest:
			if req.APIID != syntheticQRApp.AppID || req.APIHash != syntheticQRApp.AppHash {
				t.Fatal("QR request did not use the explicitly supplied app credentials")
			}
			exports++
			switch exports {
			case 1:
				result = &tg.AuthLoginToken{Token: []byte("expired"), Expires: int(time.Now().Add(-time.Minute).Unix())}
			case 2:
				result = &tg.AuthLoginToken{Token: []byte("fresh"), Expires: int(time.Now().Add(time.Minute).Unix())}
			case 3:
				result = &tg.AuthLoginTokenMigrateTo{DCID: 4, Token: []byte("import-me")}
			default:
				t.Fatal("unexpected additional token export")
			}
		case *tg.AuthImportLoginTokenRequest:
			if migrated != 4 || string(req.Token) != "import-me" {
				t.Fatal("token imported before migration or into the wrong DC")
			}
			imports++
			result = &tg.AuthLoginTokenSuccess{Authorization: &tg.AuthAuthorization{User: &tg.User{ID: 101}}}
		default:
			t.Fatalf("unexpected Telegram request %T", req)
		}
		buffer := &bin.Buffer{}
		if err := (&tg.AuthLoginTokenBox{LoginToken: result}).Encode(buffer); err != nil {
			return err
		}
		return out.Decode(buffer)
	}))
	authorization, err := authorizeQR(ctx, api, syntheticQRApp, func(_ context.Context, dc int) error {
		migrated = dc
		return nil
	}, loggedIn, func(_ context.Context, token qrlogin.Token) error {
		shown++
		if !time.Now().Before(token.Expires()) {
			t.Fatal("displayed an expired login token")
		}
		loggedIn <- struct{}{}
		return nil
	})
	if err != nil || authorization == nil || exports != 3 || migrated != 4 || imports != 1 || shown != 1 {
		t.Fatalf("exports = %d, DC = %d, imports = %d, displays = %d, error = %v", exports, migrated, imports, shown, err)
	}
}

func TestAuthorizeQRSecondFactor(t *testing.T) {
	for _, supplied := range []bool{false, true} {
		t.Run(fmt.Sprint(supplied), func(t *testing.T) {
			creds := syntheticQRApp
			if supplied {
				creds.Password = "  synthetic password with spaces  "
			}
			want := errQRPasswordRequired
			var passwordRequests int
			api := tg.NewClient(qrInvoker(func(in bin.Encoder, _ bin.Decoder) error {
				switch in.(type) {
				case *tg.AuthExportLoginTokenRequest:
					return tgerr.New(401, "SESSION_PASSWORD_NEEDED")
				case *tg.AccountGetPasswordRequest:
					passwordRequests++
					return errors.New("unavailable SRP parameters with confidential diagnostic")
				default:
					t.Fatalf("unexpected RPC %T", in)
					return nil
				}
			}))
			_, err := authorizeQR(t.Context(), api, creds, nil, nil, nil)
			expectedRequests := 0
			if supplied {
				want, expectedRequests = errQRLoginFailed, 1
			}
			if err == nil || qrLoginFailure(err) != want || passwordRequests != expectedRequests {
				t.Fatalf("redacted error = %v, password requests = %d", qrLoginFailure(err), passwordRequests)
			}
		})
	}
}

func TestAuthorizeQRDisplayFailureAndCancel(t *testing.T) {
	for _, interrupt := range []bool{false, true} {
		t.Run(fmt.Sprint(interrupt), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			api := tg.NewClient(qrInvoker(func(in bin.Encoder, out bin.Decoder) error {
				calls++
				if _, ok := in.(*tg.AuthExportLoginTokenRequest); !ok || calls != 1 {
					t.Fatalf("unexpected Telegram request %T", in)
				}
				result := &tg.AuthLoginTokenBox{LoginToken: &tg.AuthLoginToken{
					Token: []byte("synthetic"), Expires: int(time.Now().Add(time.Minute).Unix()),
				}}
				buffer := &bin.Buffer{}
				if err := result.Encode(buffer); err != nil {
					return err
				}
				return out.Decode(buffer)
			}))
			want := errQRDisplay
			if interrupt {
				want = errQRInterrupted
			}
			_, err := authorizeQR(ctx, api, syntheticQRApp, nil, nil, func(_ context.Context, token qrlogin.Token) error {
				if interrupt {
					cancel()
					return nil
				}
				return errors.New(token.URL())
			})
			if err == nil || qrLoginFailure(err) != want || calls != 1 {
				t.Fatalf("redacted error = %v, request count = %d", qrLoginFailure(err), calls)
			}
		})
	}
}
