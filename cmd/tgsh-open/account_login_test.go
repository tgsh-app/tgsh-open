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
		{[]string{"--online=false", "--config", path}, "requires --online"},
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
	creds, err := parseQRCredentials(strings.NewReader(valid), false, "")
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
		if _, err := parseQRCredentials(strings.NewReader(input), false, ""); err == nil ||
			strings.Contains(err.Error(), "synthetic") || strings.Contains(err.Error(), "001122") {
			t.Fatal("accepted invalid input or disclosed credentials")
		}
	}
}

func TestAccountLoginRedirectedDiagnostics(t *testing.T) {
	// A regular stderr file or pipe must never receive the notice or QR data.
	file, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	for _, diagnostics := range []*os.File{file, writer} {
		var out bytes.Buffer
		path := filepath.Join(t.TempDir(), "new", "account.yaml")
		code, err := runAccountLogin(t.Context(), []string{"--online", "--config", path}, nil, &out, diagnostics)
		if code != 1 || !errors.Is(err, errQRTerminal) || out.Len() != 0 {
			t.Fatalf("redirected login = (%d, %v), stdout %q", code, err, &out)
		}
		if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("redirected login created a destination")
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(reader)
	if err != nil || len(data) != 0 {
		t.Fatalf("redirected pipe = %q, %v", data, err)
	}
	info, err := file.Stat()
	if err != nil || info.Size() != 0 {
		t.Fatal("redirected stderr received login output")
	}
}

func TestQRPublisherSelection(t *testing.T) {
	publisherHash := strings.Repeat("aB", 16)
	publisherInput := "417\n" + publisherHash + "\n"
	userHash := strings.Repeat("cD", 16)
	userInput := `{"app_id":421,"app_hash":"` + userHash + `"}`
	t.Setenv("APP_ID", "419")
	t.Setenv("APP_HASH", strings.Repeat("eF", 16))
	for _, tc := range []struct {
		name, json, embedded string
		optIn, wantPublisher bool
		wantID               int
		wantHash, wantPass   string
		wantErr              string
	}{
		{name: "publisher", json: `{"password":"synthetic-password"}`, embedded: publisherInput, optIn: true,
			wantPublisher: true, wantID: 417, wantHash: publisherHash, wantPass: "synthetic-password"},
		{name: "user on configured build", json: userInput, embedded: publisherInput, wantID: 421, wantHash: userHash},
		{name: "user overrides publisher", json: userInput, embedded: publisherInput, optIn: true, wantID: 421, wantHash: userHash},
		{name: "user overrides publisher on stock", json: userInput, optIn: true, wantID: 421, wantHash: userHash},
		{name: "no automatic publisher", json: `{}`, embedded: publisherInput, wantErr: "provide a positive"},
		{name: "stock opt in", json: `{}`, optIn: true, wantErr: "unavailable"},
		{name: "invalid embedded input", json: `{}`, embedded: "417\ninvalid", optIn: true, wantErr: "unavailable"},
		{name: "no redirected JSON", embedded: publisherInput, optIn: true, wantErr: "one credentials JSON object"},
		{name: "null document", json: `null`, embedded: publisherInput, optIn: true, wantErr: "one credentials JSON object"},
		{name: "id alone", json: `{"app_id":421}`, embedded: publisherInput, optIn: true, wantErr: "provide a positive"},
		{name: "hash alone", json: `{"app_hash":"` + userHash + `"}`, embedded: publisherInput, optIn: true, wantErr: "provide a positive"},
		{name: "explicit null fields", json: `{"app_id":null,"app_hash":null}`, embedded: publisherInput, optIn: true, wantErr: "provide a positive"},
		{name: "invalid user hash", json: `{"app_id":421,"app_hash":"synthetic-secret"}`, embedded: publisherInput, optIn: true, wantErr: "provide a positive"},
		{name: "invalid user type", json: `{"app_id":"synthetic-secret"}`, embedded: publisherInput, optIn: true, wantErr: "one credentials JSON object"},
		{name: "invalid duplicate type", json: `{"app_id":"synthetic-secret",` + userInput[1:], embedded: publisherInput, optIn: true, wantErr: "one credentials JSON object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			creds, err := parseQRCredentials(strings.NewReader(tc.json), tc.optIn, tc.embedded)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || strings.Contains(err.Error(), "synthetic") ||
					strings.Contains(err.Error(), publisherHash) || strings.Contains(err.Error(), userHash) || creds.AppID != 0 || creds.AppHash != "" {
					t.Fatal("did not reject and redact invalid credentials")
				}
				return
			}
			if err != nil || creds.AppID != tc.wantID || creds.AppHash != tc.wantHash ||
				creds.Publisher != tc.wantPublisher || creds.Password != tc.wantPass {
				t.Fatal("selected the wrong credentials")
			}
		})
	}
}

func TestQRCredentialsReadCanBeCancelled(t *testing.T) {
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if creds, err := readQRCredentials(ctx, reader, false); err == nil || creds.AppID != 0 {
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
	for _, notice := range []string{telegramConnectionNotice, nativeLoginNotice} {
		if !strings.Contains(frame, strings.ReplaceAll(notice, "\n", "\r\n")) {
			t.Fatal("QR refresh lost the bilingual connection disclosure")
		}
	}
	if strings.Index(frame, "Telegram API") > strings.Index(frame, "\x1b[40m") {
		t.Fatal("connection disclosure must precede the QR raster")
	}
}
