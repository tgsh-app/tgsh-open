package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/telegram/auth/qrlogin"
)

func TestAccountLoginPreflight(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new")
	path := filepath.Join(dir, "account.yaml")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--config", path}, "requires --online"},
		{[]string{"--online"}, "requires --online and --config"},
		{[]string{"--online", "--config", path, "--expect-owner", "0"}, "positive --expect-owner"},
		{[]string{"--online", "--config", path, "--app-hash", "synthetic-secret"}, "requires --online"},
		{[]string{"--online", "--config", path}, "requires an interactive terminal"},
	} {
		var out, diagnostics bytes.Buffer
		code, err := run(t.Context(), append([]string{"account", "login"}, tc.args...), &out, &diagnostics)
		if code != 1 || err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("exit = %d, error = %v, want %s", code, err, tc.want)
		}
		if out.Len() != 0 || diagnostics.Len() != 0 || strings.Contains(err.Error(), "synthetic-secret") {
			t.Fatal("login wrote output or disclosed input during preflight")
		}
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("preflight created destination directory")
		}
	}
	var help bytes.Buffer
	code, err := run(t.Context(), []string{"account", "login", "--help"}, &help, &bytes.Buffer{})
	if code != 0 || err != nil || !strings.Contains(help.String(), accountLoginUsage) {
		t.Fatalf("login help exit = %d, error = %v, output = %q", code, err, help.String())
	}
}

func TestQRCredentialsJSON(t *testing.T) {
	const valid = `{"app_id":42,"app_hash":"00112233445566778899aabbccddeeff","password":"  synthetic \"secret\"  "}`
	creds, err := parseQRCredentials(strings.NewReader(valid))
	if err != nil || creds.AppID != 42 || creds.Password != `  synthetic "secret"  ` {
		t.Fatal("did not preserve valid input")
	}
	for _, input := range []string{
		`{"synthetic-secret": "synthetic-secret"}`,
		`{"app_id":"synthetic-secret"}`,
		`{"app_id":2147483648,"app_hash":"00112233445566778899aabbccddeeff"}`,
		`{"app_id":42,"app_hash":"synthetic-secret"}`,
		valid + " " + valid,
		valid + strings.Repeat(" ", 4096),
	} {
		if _, err := parseQRCredentials(strings.NewReader(input)); err == nil ||
			strings.Contains(err.Error(), "synthetic") || strings.Contains(err.Error(), "001122") {
			t.Fatal("accepted invalid input or disclosed credentials")
		}
	}
}

func TestQRCredentialsReadCanBeCancelled(t *testing.T) {
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if creds, err := readQRCredentials(ctx, reader); err == nil || creds.AppID != 0 {
		t.Fatal("cancellation did not stop reading credentials from an open pipe")
	}
}

func TestQRFrameContainsOnlyRenderedToken(t *testing.T) {
	token := qrlogin.NewToken([]byte("synthetic-secret"), int(time.Now().Add(time.Minute).Unix()))
	frame, err := qrFrame(token)
	if err != nil || strings.Contains(frame, token.String()) || strings.Contains(frame, "tg://") {
		t.Fatal("QR frame exposed raw login data")
	}
	if !strings.HasPrefix(frame, "\x1b[0m\x1b[2J\x1b[H") ||
		!strings.Contains(frame, "▀") || !strings.Contains(frame, "▄") ||
		!strings.Contains(frame, "\x1b[40m") || !strings.Contains(frame, "\x1b[107m") {
		t.Fatal("expected a QR raster with a clean screen and both module colors")
	}
}
