package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
	"gopkg.in/yaml.v3"
)

const profileFilename = "profiles.yaml"

var validProfileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

type profileBinding struct {
	Account       string `yaml:"account" json:"account"`
	Config        string `yaml:"config" json:"config"`
	ExpectedOwner string `yaml:"expected_owner" json:"expected_owner"`
}

func (b profileBinding) valid() bool {
	return gotdconfig.ValidUserLabel(b.Account) && inventory.ValidID(b.ExpectedOwner) &&
		filepath.IsAbs(b.Config) && b.Config == filepath.Clean(b.Config) &&
		utf8.ValidString(b.Config) && !strings.ContainsRune(b.Config, 0)
}

type profileStore struct {
	Version  int                       `yaml:"version" json:"-"`
	Current  string                    `yaml:"current" json:"current"`
	Profiles map[string]profileBinding `yaml:"profiles" json:"profiles"`
}

var errInvalidProfiles = errors.New("invalid local profiles.yaml; restore a valid profile file before selecting a profile")

func profileDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("determine local profile directory: %w", err)
	}
	return filepath.Join(dir, "tgsh-open"), nil
}

func readProfileStore(dir string) (profileStore, error) {
	empty := profileStore{Version: 1, Profiles: make(map[string]profileBinding)}
	if err := checkProfileDir(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return empty, nil
		}
		return profileStore{}, err
	}
	path := filepath.Join(dir, profileFilename)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return empty, nil
	}
	if err != nil {
		return profileStore{}, fmt.Errorf("inspect local profile file: %w", err)
	}
	if !info.Mode().IsRegular() || !privateProfileMode(info.Mode()) {
		return profileStore{}, errors.New("local profiles.yaml must be a private regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return profileStore{}, fmt.Errorf("open local profile file: %w", err)
	}
	defer file.Close()

	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	var store profileStore
	if err := decoder.Decode(&store); err != nil || store.Version != 1 || store.Profiles == nil {
		return profileStore{}, errInvalidProfiles
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return profileStore{}, errInvalidProfiles
	}
	for name, binding := range store.Profiles {
		if !validProfileName.MatchString(name) || !binding.valid() {
			return profileStore{}, errInvalidProfiles
		}
	}
	if _, ok := store.Profiles[store.Current]; store.Current != "" && !ok {
		return profileStore{}, errInvalidProfiles
	}
	return store, nil
}

func checkProfileDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("inspect local profile directory: %w", err)
	}
	if !info.IsDir() || !privateProfileMode(info.Mode()) {
		return errors.New("tgsh-open profile directory must be a private directory")
	}
	return nil
}

func privateProfileMode(mode os.FileMode) bool {
	// Windows uses the ACL inherited from the user's configuration directory.
	return runtime.GOOS == "windows" || mode.Perm()&0077 == 0
}

func updateProfileStore(dir string, edit func(*profileStore) error) (profileStore, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return profileStore{}, fmt.Errorf("create local profile directory: %w", err)
	}
	if err := checkProfileDir(dir); err != nil {
		return profileStore{}, err
	}
	lock := filepath.Join(dir, "profiles.lock")
	if err := os.Mkdir(lock, 0700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return profileStore{}, errors.New("local profile update is locked by profiles.lock")
		}
		return profileStore{}, fmt.Errorf("lock local profile update: %w", err)
	}
	defer os.Remove(lock)

	store, err := readProfileStore(dir)
	if err != nil {
		return profileStore{}, err
	}
	if err := edit(&store); err != nil {
		return profileStore{}, err
	}
	if err := writeProfileStore(dir, store); err != nil {
		return profileStore{}, fmt.Errorf("save local profiles: %w", err)
	}
	return store, nil
}

func writeProfileStore(dir string, store profileStore) error {
	data, err := yaml.Marshal(store)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".profiles-*.yaml")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(dir, profileFilename))
}
