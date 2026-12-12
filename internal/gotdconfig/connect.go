package gotdconfig

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"gopkg.in/yaml.v3"
)

type ConnectOptions struct {
	Config, Account, Proxy, ExpectedOwner string
	Online                                bool
}

type ConnectResult struct {
	Status            string `json:"status"`
	OwnerUserID       string `json:"owner_user_id,omitempty"`
	RetryAfterSeconds *int64 `json:"retry_after_seconds,omitempty"`
}

const connectTimeout = time.Minute

type identityCheck func(context.Context, selfReader) error
type identityRunner func(context.Context, int, string, telegram.Options, identityCheck) error

// Connect checks a selected file-backed user session with a single identity read.
func Connect(ctx context.Context, opts ConnectOptions) ConnectResult {
	return connect(ctx, opts, func(ctx context.Context, id int, hash string, settings telegram.Options, check identityCheck) error {
		client := telegram.NewClient(id, hash, settings)
		return client.Run(ctx, func(ctx context.Context) error { return check(ctx, client) })
	})
}

func connect(ctx context.Context, opts ConnectOptions, run identityRunner) ConnectResult {
	if !safeListLabel(opts.Account) || strings.TrimSpace(opts.Account) == "" || !utf8.ValidString(opts.Account) {
		return ConnectResult{Status: string(LocalInvalidAccount)}
	}
	if ValidateExpectedOwner(opts.ExpectedOwner) != nil {
		return ConnectResult{Status: "invalid_arguments"}
	}
	if err := ctx.Err(); err != nil {
		return connectFailure(err)
	}
	account, sessionPath, err := selectAccount(opts.Config, opts.Account, readConnectConfig)
	if errors.Is(err, errEmptyConfig) {
		return ConnectResult{Status: "config_empty"}
	}
	if status := localSelectionStatus(err); status != LocalReady {
		return ConnectResult{Status: string(status)}
	}
	storage, err := loadSession(ctx, sessionPath)
	if status := localSessionStatus(account, err); status != LocalReady {
		return ConnectResult{Status: string(status)}
	}
	id, hash, err := account.Credentials()
	if err != nil {
		return ConnectResult{Status: string(LocalAppIDInvalid)}
	}
	dcResolver, err := resolver(account.Proxy, opts.Proxy)
	if err != nil {
		return ConnectResult{Status: "proxy_invalid"}
	}
	if !opts.Online {
		return ConnectResult{Status: "online_required"}
	}

	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return connectFailure(err)
	}
	settings := fileClientOptions(storage, dcResolver, account.Test)
	settings.RetryInterval = noTimedResend
	settings.Middlewares = []telegram.Middleware{singleIdentityEncoding()}

	var owner string
	err = run(ctx, id, hash, settings, func(ctx context.Context, client selfReader) error {
		verified, err := ConfirmOwner(ctx, client, opts.ExpectedOwner)
		if err == nil {
			owner = verified
		}
		return err
	})
	if err != nil {
		return connectFailure(err)
	}
	if owner == "" {
		return connectFailure(ctx.Err())
	}
	return ConnectResult{Status: "verified", OwnerUserID: owner}
}

var errEmptyConfig = errors.New("empty gotd/cli configuration")

func readConnectConfig(path string) ([]byte, error) {
	data, err := readRegularConfig(path)
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, errInvalidConfig
	}
	if len(doc.Content) == 0 {
		return nil, errEmptyConfig
	}
	root := doc.Content[0]
	if root.Tag == "!!null" || (root.Kind == yaml.MappingNode && len(root.Content) == 0) {
		return nil, errEmptyConfig
	}
	return data, nil
}

func connectFailure(err error) ConnectResult {
	if wait, ok := tgerr.AsFloodWait(err); ok && wait >= 0 {
		seconds := int64(wait / time.Second)
		return ConnectResult{Status: "flood_wait", RetryAfterSeconds: &seconds}
	}
	switch {
	case errors.Is(err, ErrOwnerMismatch):
		return ConnectResult{Status: "owner_mismatch"}
	case errors.Is(err, errInvalidSessionUser):
		return ConnectResult{Status: string(LocalSessionUnsupported)}
	case tgerr.Is(err, "SESSION_REVOKED", "SESSION_EXPIRED", "AUTH_KEY_UNREGISTERED", "AUTH_KEY_INVALID", "AUTH_KEY_DUPLICATED"):
		return ConnectResult{Status: "session_revoked"}
	case errors.Is(err, context.DeadlineExceeded):
		return ConnectResult{Status: "timeout"}
	case errors.Is(err, context.Canceled):
		return ConnectResult{Status: "interrupted"}
	default:
		return ConnectResult{Status: "connection_failed"}
	}
}

// Guard against a client replay below the middleware, including on DC migration.
func singleIdentityEncoding() telegram.MiddlewareFunc {
	var used atomic.Bool
	return func(next tg.Invoker) telegram.InvokeFunc {
		return func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
			if _, ok := in.(*tg.UsersGetUsersRequest); ok {
				in = &identityRequest{Encoder: in, used: &used}
			}
			return next.Invoke(ctx, in, out)
		}
	}
}

type identityRequest struct {
	bin.Encoder
	used *atomic.Bool
}

func (r *identityRequest) Encode(buf *bin.Buffer) error {
	if r.used.Swap(true) {
		return errors.New("identity request was already encoded")
	}
	return r.Encoder.Encode(buf)
}
