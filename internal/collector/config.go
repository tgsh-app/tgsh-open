package collector

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/gotd/td/crypto"
	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/dcs"
	"github.com/gotd/td/transport"
	xproxy "golang.org/x/net/proxy"
)

func resolver(configured, override string) (dcs.Resolver, error) {
	raw := override
	if raw == "" {
		raw = configured
	}
	if raw == "" {
		return telegram.TDesktopResolver(), nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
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

func loadSession(ctx context.Context, path string) (*session.StorageMemory, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("selected gotd/cli file session is missing; use tg --account=<label> login")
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
	loader := session.Loader{Storage: memory}
	saved, err := loader.Load(ctx)
	if err != nil {
		return nil, errors.New("selected gotd/cli file has an invalid or unsupported session format")
	}
	var key crypto.Key
	if len(saved.AuthKey) != len(key) {
		return nil, errors.New("selected session has no valid authorization key")
	}
	copy(key[:], saved.AuthKey)
	id := key.ID()
	if key.Zero() || !bytes.Equal(id[:], saved.AuthKeyID) {
		return nil, errors.New("selected session has no valid authorization key")
	}
	return memory, nil
}
