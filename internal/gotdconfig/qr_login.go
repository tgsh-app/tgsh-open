package gotdconfig

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

const QRLoginTimeout = 3 * time.Minute

type QRCredentials struct {
	AppID     int    `json:"app_id"`
	AppHash   string `json:"app_hash"`
	Password  string `json:"password"`
	Publisher bool   `json:"-"`
}

func (c QRCredentials) Validate() error {
	if c.AppID <= 0 || c.AppID > math.MaxInt32 || len(c.AppHash) != 32 {
		return errQRAppCredentials
	}
	if _, err := hex.DecodeString(c.AppHash); err != nil {
		return errQRAppCredentials
	}
	return nil
}

type qrDisplay func(context.Context, qrlogin.Token) error
type qrRunner func(context.Context, QRCredentials, telegram.Options, qrDisplay) (*tg.AuthAuthorization, error)

// QRLogin creates a separate file-backed user session using only the supplied credentials.
func QRLogin(ctx context.Context, configPath, expected, proxy string, creds QRCredentials, show func(context.Context, qrlogin.Token) error) (string, error) {
	return qrLogin(ctx, configPath, expected, proxy, creds, show, runQRClient)
}

func qrLogin(ctx context.Context, configPath, expected, proxy string, creds QRCredentials, show qrDisplay, run qrRunner) (owner string, err error) {
	if err := creds.Validate(); err != nil {
		return "", err
	}
	if err := ValidateExpectedOwner(expected); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, QRLoginTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return "", qrLoginFailure(err)
	}
	dcResolver, err := resolver("", proxy)
	if err != nil {
		return "", errQRProxyInvalid
	}
	// The application ID is part of the gotd/cli session filename. An existing
	// authorization can be used without the publisher hash in its YAML.
	account := Account{AppID: creds.AppID}
	if !creds.Publisher {
		account.AppHash = creds.AppHash
	}
	target, err := reserveQRDestination(configPath, account)
	if err != nil {
		return "", err
	}
	defer func() {
		if cleanupErr := target.close(err != nil); cleanupErr != nil {
			err = errors.Join(err, cleanupErr)
		}
	}()
	if err := ctx.Err(); err != nil {
		return "", qrLoginFailure(err)
	}

	memory := &session.StorageMemory{}
	authorization, runErr := run(ctx, creds, fileClientOptions(memory, dcResolver, false), show)
	if err := ctx.Err(); err != nil {
		return "", qrLoginFailure(err)
	}
	if runErr != nil {
		return "", qrLoginFailure(runErr)
	}
	// A successful QR import or password check returns the session owner.
	// Verify that user once before allowing any local write.
	var user *tg.User
	if authorization != nil && authorization.User != nil {
		user, _ = authorization.User.AsNotEmpty()
	}
	verified, err := confirmSessionUser(user, expected)
	if err != nil {
		return "", qrLoginFailure(err)
	}
	if err := validateSessionKey(ctx, memory); err != nil {
		return "", errQRSessionInvalid
	}
	data, err := memory.Bytes(nil)
	if err != nil {
		return "", errQRSessionInvalid
	}
	defer clear(data)
	if err := target.publish(ctx, data); err != nil {
		return "", err
	}
	return verified, nil
}

func runQRClient(ctx context.Context, creds QRCredentials, settings telegram.Options, show qrDisplay) (*tg.AuthAuthorization, error) {
	dispatcher := tg.NewUpdateDispatcher()
	loggedIn := qrlogin.OnLoginToken(dispatcher)
	settings.NoUpdates = false
	settings.UpdateHandler = dispatcher
	settings.RetryInterval = noTimedResend
	client := telegram.NewClient(creds.AppID, creds.AppHash, settings)
	var authorization *tg.AuthAuthorization
	err := client.Run(ctx, func(ctx context.Context) error {
		var err error
		authorization, err = authorizeQR(ctx, client.API(), creds, client.MigrateTo, loggedIn, show)
		return err
	})
	return authorization, err
}

func authorizeQR(ctx context.Context, api *tg.Client, creds QRCredentials, migrate func(context.Context, int) error, loggedIn qrlogin.LoggedIn, show qrDisplay) (*tg.AuthAuthorization, error) {
	login := qrlogin.NewQR(api, creds.AppID, creds.AppHash, qrlogin.Options{
		Migrate: migrate,
		Password: func(ctx context.Context) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			if creds.Password == "" {
				return "", errQRPasswordRequired
			}
			return creds.Password, nil
		},
	})
	return login.Auth(ctx, loggedIn, func(ctx context.Context, token qrlogin.Token) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if token.Empty() {
			return errQRDisplay
		}
		if !time.Now().Before(token.Expires()) {
			return nil // gotd will refresh the expired token.
		}
		if err := show(ctx, token); err != nil {
			return errQRDisplay
		}
		return nil
	})
}

var (
	errQRAppCredentials   = errors.New("provide a positive 32-bit app_id and a 32-digit hexadecimal app_hash in the credentials JSON")
	errQRPasswordRequired = errors.New("Telegram requires the two-step verification password in the credentials JSON")
	errQRPasswordInvalid  = errors.New("Telegram rejected the two-step verification password")
	errQRAppRejected      = errors.New("Telegram rejected the application credentials")
	errQRProxyInvalid     = errors.New("invalid TG_PROXY setting. Use a socks5:// or socks5h:// URL with a host and numeric port")
	errQRIdentity         = errors.New("could not verify the QR session as a Telegram user")
	errQRSessionInvalid   = errors.New("Telegram login did not produce a usable file session")
	errQRDisplay          = errors.New("could not display the Telegram login QR")
	errQRInterrupted      = errors.New("Telegram QR login interrupted")
	errQRExpired          = errors.New("Telegram QR login expired or timed out")
	errQRLoginFailed      = errors.New("Telegram QR login failed")
)

// SDK and terminal errors can carry secrets. Return only fixed messages and numeric delays.
func qrLoginFailure(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return errQRInterrupted
	case errors.Is(err, context.DeadlineExceeded), tgerr.Is(err, "AUTH_TOKEN_EXPIRED"):
		return errQRExpired
	case errors.Is(err, errQRDisplay):
		return errQRDisplay
	case errors.Is(err, ErrOwnerMismatch):
		return ErrOwnerMismatch
	case errors.Is(err, errInvalidSessionUser):
		return errQRIdentity
	case errors.Is(err, errQRPasswordRequired), tgerr.Is(err, "SESSION_PASSWORD_NEEDED"):
		return errQRPasswordRequired
	case errors.Is(err, auth.ErrPasswordInvalid), tgerr.Is(err, "PASSWORD_HASH_INVALID"):
		return errQRPasswordInvalid
	case tgerr.Is(err, "API_ID_INVALID", "API_ID_PUBLISHED_FLOOD"):
		return errQRAppRejected
	}
	if wait, ok := tgerr.AsFloodWait(err); ok && wait >= 0 {
		return fmt.Errorf("Telegram limited QR login; retry after %d seconds", int64(wait/time.Second))
	}
	return errQRLoginFailed
}
