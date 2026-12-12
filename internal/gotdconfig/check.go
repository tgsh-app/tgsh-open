package gotdconfig

import (
	"context"
	"errors"
	"os"
)

type LocalStatus string

const (
	LocalReady              LocalStatus = "ready"
	LocalInvalidAccount     LocalStatus = "invalid_account"
	LocalConfigMissing      LocalStatus = "config_missing"
	LocalConfigUnreadable   LocalStatus = "config_unreadable"
	LocalConfigInvalid      LocalStatus = "config_invalid"
	LocalAccountUnknown     LocalStatus = "account_unknown"
	LocalSessionUnsupported LocalStatus = "session_unsupported"
	LocalSessionMissing     LocalStatus = "session_missing"
	LocalSessionUnreadable  LocalStatus = "session_unreadable"
	LocalSessionInvalid     LocalStatus = "session_invalid"
	LocalAppIDInvalid       LocalStatus = "app_id_invalid"
)

// CheckLocal validates one selected user session without creating a Telegram client.
// The status contains no details from the configuration, paths, or session.
func CheckLocal(ctx context.Context, path, label string) LocalStatus {
	account, sessionPath, err := selectAccount(path, label, readRegularConfig)
	switch {
	case errors.Is(err, errInvalidLabel):
		return LocalInvalidAccount
	case errors.Is(err, os.ErrNotExist):
		return LocalConfigMissing
	case errors.Is(err, errInvalidConfig):
		return LocalConfigInvalid
	case errors.Is(err, errUnknownAccount):
		return LocalAccountUnknown
	case errors.Is(err, errUnsupportedStorage):
		return LocalSessionUnsupported
	case err != nil:
		return LocalConfigUnreadable
	}

	_, err = loadSession(ctx, sessionPath)
	switch {
	case errors.Is(err, errSessionMissing), errors.Is(err, os.ErrNotExist):
		// A bot token can coexist with a user session. If the user file is
		// absent, direct a bot-configured account to the user sign-in flow.
		if account.BotToken != "" {
			return LocalSessionUnsupported
		}
		return LocalSessionMissing
	case errors.Is(err, errSessionInvalid), errors.Is(err, errSessionKey):
		return LocalSessionInvalid
	case err != nil:
		return LocalSessionUnreadable
	}
	if _, _, err := account.Credentials(); err != nil {
		return LocalAppIDInvalid
	}
	return LocalReady
}

func readRegularConfig(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("gotd/cli configuration must be a regular file")
	}
	return os.ReadFile(path)
}
