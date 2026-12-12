package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

func runProfile(ctx context.Context, args []string, out io.Writer) (int, error) {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		return writeHelp(out, "profile")
	}
	command, args := args[0], args[1:]
	flags := flag.NewFlagSet("profile "+command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var name string
	switch command {
	case "list":
	case "add", "use", "disconnect":
		if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
			return writeHelp(out, flags.Name())
		}
		if len(args) == 0 || !validProfileName.MatchString(args[0]) {
			return finish(withHelp(flags.Name(), errors.New("provide a profile name using letters, digits, dots, underscores or hyphens, starting with a letter or digit")))
		}
		name, args = args[0], args[1:]
	default:
		return finish(errors.New("unknown profile subcommand. Run tgsh-open profile --help"))
	}
	var binding profileBinding
	if command == "add" {
		flags.StringVar(&binding.Account, "account", "", "existing gotd/cli user-session label")
		flags.StringVar(&binding.Config, "config", "", "gotd/cli YAML configuration file")
		flags.StringVar(&binding.ExpectedOwner, "expect-owner", "", "expected Telegram user ID")
		for _, name := range []string{"account", "config", "expect-owner"} {
			rejectConflictingFlags(flags.Lookup(name))
		}
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeHelp(out, flags.Name())
		}
		return finish(withHelp(flags.Name(), err))
	}
	if flags.NArg() != 0 {
		return finish(withHelp(flags.Name(), errors.New("unexpected profile arguments")))
	}
	dir, err := profileDir()
	if err != nil {
		return finish(err)
	}
	if command == "list" {
		store, err := readProfileStore(dir)
		if err != nil {
			return finish(err)
		}
		return finish(inventory.WriteJSON(out, store))
	}
	if command == "add" {
		binding, err = checkProfileBinding(ctx, binding)
		if err != nil {
			return finish(err)
		}
	}
	store, err := updateProfileStore(dir, func(store *profileStore) error {
		_, exists := store.Profiles[name]
		if command == "add" {
			if exists {
				return fmt.Errorf("local session profile %q already exists", name)
			}
			store.Profiles[name] = binding
			return nil
		}
		if !exists {
			return fmt.Errorf("unknown local session profile %q", name)
		}
		if command == "use" {
			store.Current = name
		} else {
			delete(store.Profiles, name)
			if store.Current == name {
				store.Current = ""
			}
		}
		return nil
	})
	if err != nil {
		return finish(err)
	}
	return finish(inventory.WriteJSON(out, store))
}

func checkProfileBinding(ctx context.Context, binding profileBinding) (profileBinding, error) {
	if !gotdconfig.ValidUserLabel(binding.Account) || !inventory.ValidID(binding.ExpectedOwner) {
		return profileBinding{}, errors.New("profile add requires --account LABEL and --expect-owner with a positive decimal user ID")
	}
	var err error
	if binding.Config == "" {
		binding.Config, err = gotdconfig.DefaultConfigPath()
		if err != nil {
			return profileBinding{}, err
		}
	}
	binding.Config, err = filepath.Abs(binding.Config)
	if err != nil {
		return profileBinding{}, fmt.Errorf("resolve gotd/cli configuration path: %w", err)
	}
	if !binding.valid() {
		return profileBinding{}, errors.New("invalid gotd/cli configuration path")
	}
	if status := gotdconfig.CheckLocal(ctx, binding.Config, binding.Account); status != gotdconfig.LocalReady {
		return profileBinding{}, fmt.Errorf("profile add local session check returned %s. Run tgsh-open doctor with the same --account and --config", status)
	}
	return binding, nil
}
