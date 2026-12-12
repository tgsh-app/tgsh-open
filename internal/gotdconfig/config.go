// Package gotdconfig selects file-backed user sessions from gotd/cli v0.12.1.
package gotdconfig

import (
	"crypto/md5" // The upstream filename discriminator, independent of authentication.
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

type Account struct {
	AppID    int    `yaml:"app_id"`
	AppHash  string `yaml:"app_hash"`
	BotToken string `yaml:"bot_token"`
	Proxy    string `yaml:"proxy"`
	Test     bool   `yaml:"test"`
}

type config struct {
	Default  Account            `yaml:",inline"`
	Keychain *bool              `yaml:"keychain"`
	Accounts map[string]Account `yaml:"accounts"`
}

var (
	errInvalidLabel       = errors.New("--account must name one explicit user-session label")
	errInvalidConfig      = errors.New("invalid gotd/cli YAML configuration")
	errUnknownAccount     = errors.New("unknown gotd/cli account")
	errUnsupportedStorage = errors.New("this collector supports file-backed gotd/cli sessions; macOS Keychain is enabled")
)

func Select(path, label string) (Account, string, error) {
	return selectAccount(path, label, os.ReadFile)
}

func selectAccount(path, label string, readConfig func(string) ([]byte, error)) (Account, string, error) {
	if !validAccountLabel(label) {
		return Account{}, "", errInvalidLabel
	}
	cfg, path, err := loadConfig(path, readConfig)
	if err != nil {
		return Account{}, "", err
	}
	return cfg.selectAccount(path, label)
}

func validAccountLabel(label string) bool {
	return label != "" && label != "all" && !strings.ContainsAny(label, "/\\")
}

func loadConfig(path string, readFile func(string) ([]byte, error)) (config, string, error) {
	if path == "" {
		var err error
		path, err = DefaultConfigPath()
		if err != nil {
			return config{}, "", err
		}
	}
	data, err := readFile(path)
	if err != nil {
		return config{}, "", fmt.Errorf("read gotd/cli config: %w", err)
	}
	var cfg config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return config{}, "", errInvalidConfig
	}
	return cfg, path, nil
}

// DefaultConfigPath returns the gotd/cli YAML path for this user.
func DefaultConfigPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("determine gotd/cli config directory: %w", err)
	}
	return filepath.Join(dir, "gotd", "gotd.cli.yaml"), nil
}

func (cfg config) selectAccount(path, label string) (Account, string, error) {
	selected := cfg.Default
	if label != "default" {
		var exists bool
		selected, exists = cfg.Accounts[label]
		if !exists {
			return Account{}, "", fmt.Errorf("%w %q", errUnknownAccount, label)
		}
	}
	if runtime.GOOS == "darwin" && (cfg.Keychain == nil || *cfg.Keychain) {
		return Account{}, "", errUnsupportedStorage
	}
	seed := md5.Sum([]byte(fmt.Sprintf("%s:%d:user:%s", label, selected.AppID, selected.BotToken)))
	name := fmt.Sprintf("gotd.session.%s.user.%x.json", label, seed)
	return selected, filepath.Join(filepath.Dir(path), name), nil
}

// Credentials selects application credentials for reading an authorized session.
func (a Account) Credentials() (int, string, error) {
	// MTProto encodes the application ID as a signed 32-bit integer.
	validConfiguredID := a.AppID > 0 && a.AppID <= math.MaxInt32
	if validConfiguredID && a.AppHash != "" {
		return a.AppID, a.AppHash, nil
	}
	// A CLI release may use injected credentials while its YAML app_id is
	// zero. The session path still uses the stored value in that case.
	if value := os.Getenv("APP_ID"); value != "" {
		id, err := strconv.ParseInt(value, 10, 32)
		if err != nil || id <= 0 {
			return 0, "", errors.New("APP_ID must be a positive 32-bit integer")
		}
		return int(id), os.Getenv("APP_HASH"), nil
	}
	if validConfiguredID {
		return a.AppID, "", nil
	}
	return 0, "", errors.New("provide a positive 32-bit app ID in gotd/cli YAML or APP_ID")
}
