package gotdconfig

import (
	"context"
	"errors"
	"os"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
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
	LocalProxyInvalid       LocalStatus = "proxy_invalid"
	LocalListOK             LocalStatus = "ok"
)

type LocalAccount struct {
	Label  string      `json:"label"`
	Status LocalStatus `json:"status"`
}

type LocalAccountList struct {
	Status   LocalStatus    `json:"status"`
	Accounts []LocalAccount `json:"accounts"`
}

// ListLocal discovers labels in one local configuration and checks their user files.
func ListLocal(ctx context.Context, path string) LocalAccountList {
	cfg, path, err := loadConfig(path, readRegularConfig)
	if err != nil {
		return LocalAccountList{Status: localConfigStatus(err), Accounts: []LocalAccount{}}
	}
	labels := make([]string, 1, len(cfg.Accounts)+1)
	labels[0] = "default"
	for label := range cfg.Accounts {
		if label != "default" && safeListLabel(label) {
			labels = append(labels, label)
		}
	}
	sort.Strings(labels[1:])

	report := LocalAccountList{Status: LocalListOK, Accounts: make([]LocalAccount, 0, len(labels))}
	for _, label := range labels {
		account, sessionPath, err := cfg.selectAccount(path, label)
		status := checkLocalAccount(ctx, account, sessionPath, err)
		report.Accounts = append(report.Accounts, LocalAccount{Label: label, Status: status})
	}
	return report
}

func safeListLabel(label string) bool {
	// Exclude unsafe filename components, Windows stream syntax and terminal controls.
	return validAccountLabel(label) && label != "." && label != ".." &&
		!strings.ContainsRune(label, ':') && !strings.ContainsFunc(label, func(r rune) bool {
		return !unicode.IsPrint(r)
	})
}

// ValidUserLabel reports whether the label can identify a local user session.
func ValidUserLabel(label string) bool {
	return safeListLabel(label) && strings.TrimSpace(label) != "" && utf8.ValidString(label)
}

// CheckLocal validates one selected user session without creating a Telegram client.
// The status contains no details from the configuration, paths, or session.
func CheckLocal(ctx context.Context, path, label string) LocalStatus {
	account, sessionPath, err := selectAccount(path, label, readRegularConfig)
	return checkLocalAccount(ctx, account, sessionPath, err)
}

// CheckLocalWithProxy also validates the selected proxy settings without dialing.
func CheckLocalWithProxy(ctx context.Context, path, label, proxy string) LocalStatus {
	account, sessionPath, err := selectAccount(path, label, readRegularConfig)
	if status := checkLocalAccount(ctx, account, sessionPath, err); status != LocalReady {
		return status
	}
	if _, err := resolver(account.Proxy, proxy); err != nil {
		return LocalProxyInvalid
	}
	return LocalReady
}

func localConfigStatus(err error) LocalStatus {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return LocalConfigMissing
	case errors.Is(err, errInvalidConfig):
		return LocalConfigInvalid
	default:
		return LocalConfigUnreadable
	}
}

func checkLocalAccount(ctx context.Context, account Account, sessionPath string, err error) LocalStatus {
	if status := localSelectionStatus(err); status != LocalReady {
		return status
	}
	_, err = loadSession(ctx, sessionPath)
	if status := localSessionStatus(account, err); status != LocalReady {
		return status
	}
	if _, _, err := account.Credentials(); err != nil {
		return LocalAppIDInvalid
	}
	return LocalReady
}

func localSelectionStatus(err error) LocalStatus {
	switch {
	case errors.Is(err, errInvalidLabel):
		return LocalInvalidAccount
	case errors.Is(err, errUnknownAccount):
		return LocalAccountUnknown
	case errors.Is(err, errUnsupportedStorage):
		return LocalSessionUnsupported
	case err != nil:
		return localConfigStatus(err)
	}
	return LocalReady
}

func localSessionStatus(account Account, err error) LocalStatus {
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
