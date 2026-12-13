package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/mattn/go-isatty"
	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
	"rsc.io/qr"
)

const accountLoginUsage = `  tgsh-open account login --online --config FILE [--expect-owner ID] [--publisher] < CREDENTIALS_JSON`

const accountLoginDetails = `Create a separate Telegram user session with an explicit --online opt-in.
This connects through the Telegram API and authorizes an existing account.
` + telegramIdentityHelp + `
Pass a YAML destination in a new directory and keep stderr on a terminal for QR.
Redirect a private file or pipe with app_id, app_hash and optional password as JSON.
With a configured publisher build, --publisher accepts {} or password-only JSON.
Public builds require your own app_id and app_hash. A supplied pair takes priority.
Publisher sign-in availability is unconfirmed; --publisher alone supplies no credentials.
Set TG_PROXY to a socks5:// or socks5h:// URL with a host and port for this run.
An unset or empty TG_PROXY means a direct connection.
Scan the QR code in Telegram. The attempt has a 3m budget. Ctrl+C cancels it.
On success, stdout reports the verified owner and the account label default.
Run doctor with that label and --config FILE. Use profile add to save the binding.
For unattended use, start with an existing session and see account connect --help.`

// The private candidate builder embeds this input in its temporary source tree.
var publisherQRInput string

func runAccountLogin(ctx context.Context, args []string, stdin *os.File, out, diagnostics io.Writer) (int, error) {
	flags := flag.NewFlagSet("account login", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	config := flags.String("config", "", "YAML file in a new private directory")
	online := flags.Bool("online", false, "allow Telegram QR sign-in")
	publisher := flags.Bool("publisher", false, "explicitly select the configured publisher application")
	var expected string
	flags.Func("expect-owner", "positive decimal Telegram user ID", func(value string) error {
		if value == "" {
			return errors.New("empty expected owner")
		}
		expected = value
		return gotdconfig.ValidateExpectedOwner(expected)
	})
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return writeHelp(out, flags.Name())
	}
	if err != nil || flags.NArg() != 0 || !*online || *config == "" {
		return finish(errors.New("account login requires --online and --config FILE, with optional positive --expect-owner ID and --publisher"))
	}
	terminal, ok := diagnostics.(*os.File)
	if !ok || !isatty.IsTerminal(terminal.Fd()) {
		return finish(errQRTerminal)
	}
	info, err := stdin.Stat()
	if err != nil || isatty.IsTerminal(stdin.Fd()) || isatty.IsCygwinTerminal(stdin.Fd()) ||
		!(info.Mode().IsRegular() || info.Mode()&os.ModeNamedPipe != 0) {
		return finish(errors.New("redirect credentials JSON through stdin from a private file or pipe"))
	}

	ctx, cancel := context.WithTimeout(ctx, gotdconfig.QRLoginTimeout)
	defer cancel()
	creds, err := readQRCredentials(ctx, stdin, *publisher)
	if err != nil {
		return finish(err)
	}
	restore, err := enableQRConsole(terminal)
	if err != nil {
		return finish(errQRTerminal)
	}
	// stderr was checked as a terminal above. Never add this notice to stdout.
	_, _ = io.WriteString(terminal, telegramConnectionNotice+nativeLoginNotice)
	active := false
	owner, err := gotdconfig.QRLogin(ctx, *config, expected, os.Getenv("TG_PROXY"), creds, func(_ context.Context, token qrlogin.Token) error {
		frame, err := qrFrame(token)
		if err != nil {
			return err
		}
		if !active {
			active = true
			frame = "\x1b[?1049h" + frame
		}
		_, err = terminal.WriteString(frame)
		return err
	})
	if active {
		_, _ = terminal.WriteString("\x1b[0m\x1b[2J\x1b[H\x1b[?1049l")
	}
	restore()
	if err != nil {
		return finish(err)
	}
	report := struct {
		Status      string `json:"status"`
		Account     string `json:"account"`
		OwnerUserID string `json:"owner_user_id"`
	}{"created", "default", owner}
	if err := inventory.WriteJSON(out, report); err != nil {
		return finish(errors.New("session created but could not write the login result"))
	}
	return 0, nil
}

var (
	errQRTerminal             = errors.New("account login requires an interactive terminal on stderr with ANSI and Unicode support")
	errQRCredentials          = errors.New("stdin must contain one credentials JSON object (at most 4096 bytes). Supply app_id and app_hash together, with optional password")
	errQRPublisherUnavailable = errors.New("publisher application credentials are unavailable in this build")
)

func readQRCredentials(ctx context.Context, input io.Reader, publisher bool) (gotdconfig.QRCredentials, error) {
	type result struct {
		creds gotdconfig.QRCredentials
		err   error
	}
	ready := make(chan result, 1)
	// A pipe producer may keep stdin open. Let the CLI exit on cancellation.
	go func() {
		creds, err := parseQRCredentials(input, publisher, publisherQRInput)
		ready <- result{creds: creds, err: err}
	}()
	select {
	case <-ctx.Done():
		return gotdconfig.QRCredentials{}, errors.New("cancelled or timed out reading credentials from stdin")
	case r := <-ready:
		return r.creds, r.err
	}
}

func parseQRCredentials(input io.Reader, publisher bool, publisherInput string) (gotdconfig.QRCredentials, error) {
	const maxBytes = 4096
	data, err := io.ReadAll(io.LimitReader(input, maxBytes+1))
	defer clear(data)
	if err != nil || len(data) > maxBytes {
		return gotdconfig.QRCredentials{}, errQRCredentials
	}
	var creds *gotdconfig.QRCredentials
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&creds); err != nil || creds == nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return gotdconfig.QRCredentials{}, errQRCredentials
	}
	validationErr := creds.Validate()
	if validationErr == nil {
		return *creds, nil
	}
	if !publisher {
		return gotdconfig.QRCredentials{}, validationErr
	}

	// An explicitly supplied zero, empty string or null still selects user input.
	var fields struct {
		AppID   json.RawMessage `json:"app_id"`
		AppHash json.RawMessage `json:"app_hash"`
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		return gotdconfig.QRCredentials{}, errQRCredentials
	}
	if fields.AppID != nil || fields.AppHash != nil {
		return gotdconfig.QRCredentials{}, validationErr
	}
	id, hash, _ := strings.Cut(strings.TrimSuffix(publisherInput, "\n"), "\n")
	parsed, err := strconv.ParseInt(id, 10, 32)
	creds.AppID, creds.AppHash, creds.Publisher = int(parsed), hash, true
	if err != nil || creds.Validate() != nil {
		return gotdconfig.QRCredentials{}, errQRPublisherUnavailable
	}
	return *creds, nil
}

func qrFrame(token qrlogin.Token) (string, error) {
	code, err := qr.Encode(token.URL(), qr.M)
	if err != nil {
		return "", err
	}
	const quiet = 4 // White border required by QR scanners, in modules.
	var frame strings.Builder
	frame.WriteString("\x1b[0m\x1b[2J\x1b[H")
	// QR refreshes clear the screen, so keep the disclosure beside every QR.
	frame.WriteString(strings.ReplaceAll(telegramConnectionNotice+nativeLoginNotice, "\n", "\r\n"))
	frame.WriteString("Telegram: Settings > Devices > Link Desktop Device\r\n")
	frame.WriteString("Scan with your account. Ctrl+C cancels.\r\n")
	for y := -quiet; y < code.Size+quiet; y += 2 {
		for x := -quiet; x < code.Size+quiet; x++ {
			top, bottom := code.Black(x, y), code.Black(x, y+1)
			switch {
			case top && bottom:
				frame.WriteString("\x1b[40m ")
			case top:
				frame.WriteString("\x1b[30;107m▀")
			case bottom:
				frame.WriteString("\x1b[30;107m▄")
			default:
				frame.WriteString("\x1b[107m ")
			}
		}
		frame.WriteString("\x1b[0m\r\n")
	}
	return frame.String(), nil
}
