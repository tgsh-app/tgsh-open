package gotdconfig

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/crypto"
	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/dcs"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/transport"
	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/appversion"
	xproxy "golang.org/x/net/proxy"
)

// NewClient loads one existing file-backed session into memory.
func NewClient(ctx context.Context, config, account, proxy string, middlewares ...telegram.Middleware) (*telegram.Client, error) {
	return newClient(ctx, config, account, proxy, 0, middlewares...)
}

// NewClientWithoutTimedResends puts MTProto's retry timer beyond the command budget.
func NewClientWithoutTimedResends(ctx context.Context, config, account, proxy string, middlewares ...telegram.Middleware) (*telegram.Client, error) {
	return newClient(ctx, config, account, proxy, noTimedResend, middlewares...)
}

const noTimedResend = time.Duration(1<<63 - 1)

func newClient(ctx context.Context, config, account, proxy string, retryInterval time.Duration, middlewares ...telegram.Middleware) (*telegram.Client, error) {
	acc, path, err := Select(config, account)
	if err != nil {
		return nil, err
	}
	storage, err := loadSession(ctx, path)
	if err != nil {
		return nil, err
	}
	id, hash, err := acc.Credentials()
	if err != nil {
		return nil, err
	}
	resolver, err := resolver(acc.Proxy, proxy)
	if err != nil {
		return nil, err
	}
	settings := fileClientOptions(storage, resolver, acc.Test)
	settings.Middlewares = middlewares
	settings.RetryInterval = retryInterval
	return telegram.NewClient(id, hash, settings), nil
}

func fileClientOptions(storage *session.StorageMemory, resolver dcs.Resolver, test bool) telegram.Options {
	settings := telegram.Options{
		Device:         clientDevice(runtime.GOOS, runtime.GOARCH, appversion.Current()),
		SessionStorage: storage,
		Resolver:       resolver,
		NoUpdates:      true,
	}
	if test {
		settings.DCList = dcs.Test()
	}
	return settings
}

func ValidateExpectedOwner(expected string) error {
	if expected != "" && !inventory.ValidID(expected) {
		return errors.New("--expect-owner must be a positive decimal inventory ID")
	}
	return nil
}

var ErrOwnerMismatch = errors.New("selected session owner does not match --expect-owner")

var errInvalidSessionUser = errors.New("selected session did not resolve to a valid user account")

type selfReader = interface {
	Self(context.Context) (*tg.User, error)
}

// ConfirmOwner checks that the session belongs to a user and matches any requested owner.
func ConfirmOwner(ctx context.Context, client selfReader, expected string) (string, error) {
	self, err := client.Self(ctx)
	if err != nil {
		return "", fmt.Errorf("read self with the selected session: %w", err)
	}
	return confirmSessionUser(self, expected)
}

func confirmSessionUser(self *tg.User, expected string) (string, error) {
	if self == nil || self.ID <= 0 || self.Bot {
		return "", errInvalidSessionUser
	}
	owner := strconv.FormatInt(self.ID, 10)
	if expected != "" && owner != expected {
		return owner, ErrOwnerMismatch
	}
	return owner, nil
}

func resolver(configured, override string) (dcs.Resolver, error) {
	raw := override
	if raw == "" {
		raw = configured
	}
	if raw == "" {
		return telegram.TDesktopResolver(), nil
	}
	u, err := url.Parse(raw)
	// Query and fragment delimiters are invalid even with empty values.
	if err != nil || u.Opaque != "" || u.Path != "" || strings.ContainsAny(raw, "?#") {
		return nil, errors.New("invalid gotd proxy URL")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "socks5" && u.Scheme != "socks5h" {
		return nil, errors.New("gotd proxy must use socks5:// or socks5h://")
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 || u.Hostname() == "" {
		return nil, errors.New("SOCKS proxy requires a host and numeric port")
	}
	dialer, err := xproxy.FromURL(u, &net.Dialer{})
	if err != nil {
		return nil, errors.New("cannot configure SOCKS proxy dialer")
	}
	contextDialer, ok := dialer.(xproxy.ContextDialer)
	if !ok {
		return nil, errors.New("SOCKS proxy dialer does not support cancellation")
	}
	return dcs.Plain(dcs.PlainOptions{
		Dial:       contextDialer.DialContext,
		Protocol:   transport.Abridged,
		Obfuscated: true,
	}), nil
}

var (
	errSessionMissing = errors.New("selected gotd/cli file session is missing; use tg --account=<label> login")
	errSessionInvalid = errors.New("selected gotd/cli file has an invalid or unsupported session format")
	errSessionKey     = errors.New("selected session has no valid authorization key")
)

func loadSession(ctx context.Context, path string) (*session.StorageMemory, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errSessionMissing
	}
	if err != nil {
		return nil, fmt.Errorf("stat selected session: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("selected session must be a regular file")
	}
	file := &session.FileStorage{Path: path}
	data, err := file.LoadSession(ctx)
	if err != nil {
		return nil, fmt.Errorf("read selected session: %w", err)
	}
	memory := &session.StorageMemory{}
	if err := memory.StoreSession(ctx, data); err != nil {
		return nil, err
	}
	if err := validateSessionKey(ctx, memory); err != nil {
		return nil, err
	}
	return memory, nil
}

func validateSessionKey(ctx context.Context, memory *session.StorageMemory) error {
	loader := session.Loader{Storage: memory}
	saved, err := loader.Load(ctx)
	if err != nil {
		return errSessionInvalid
	}
	var key crypto.Key
	if len(saved.AuthKey) != len(key) {
		return errSessionKey
	}
	copy(key[:], saved.AuthKey)
	id := key.ID()
	if key.Zero() || !bytes.Equal(id[:], saved.AuthKeyID) {
		return errSessionKey
	}
	return nil
}
