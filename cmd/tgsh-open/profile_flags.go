package main

import (
	"errors"
	"flag"
	"fmt"
)

type profileFlags struct {
	flags                  *flag.FlagSet
	profile                *string
	account, config, owner *string
}

// Register after the existing account flags to keep their per-command validation.
func bindProfileFlags(flags *flag.FlagSet, account, config, owner *string) profileFlags {
	profile := flags.String("session-profile", "", "select a local tgsh-open session profile")
	for _, name := range []string{"account", "config", "expect-owner", "session-profile"} {
		if f := flags.Lookup(name); f != nil {
			rejectConflictingFlags(f)
		}
	}
	return profileFlags{flags: flags, profile: profile, account: account, config: config, owner: owner}
}

// Use flag.Value so both flag spellings and values are handled by flag.Parse.
func rejectConflictingFlags(f *flag.Flag) {
	f.Value = &singleFlagValue{Value: f.Value, name: f.Name}
}

type singleFlagValue struct {
	flag.Value
	name    string
	last    string
	present bool
}

func (v *singleFlagValue) Set(value string) error {
	if v.present && v.last != value {
		if v.name == "account" {
			return errors.New("provide one --account LABEL")
		}
		return fmt.Errorf("conflicting --%s values", v.name)
	}
	if err := v.Value.Set(value); err != nil {
		return err
	}
	v.present, v.last = true, value
	return nil
}

func (p profileFlags) resolve(useCurrent bool) error {
	var accountSet, configSet, profileSet, ownerSet bool
	p.flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "account":
			accountSet = true
		case "config":
			configSet = true
		case "session-profile":
			profileSet = true
		case "expect-owner":
			ownerSet = true
		}
	})
	if profileSet && *p.profile == "" {
		return errors.New("--session-profile requires a profile name")
	}
	if profileSet && (accountSet || configSet) {
		return errors.New("--session-profile cannot be combined with --account or --config")
	}
	if accountSet || (!profileSet && !useCurrent) {
		return nil
	}
	dir, err := profileDir()
	if err != nil {
		return err
	}
	store, err := readProfileStore(dir)
	if err != nil {
		return err
	}
	name := *p.profile
	if !profileSet {
		name = store.Current
		if name == "" {
			return nil
		}
		if configSet {
			return errors.New("--config requires --account when a session profile is current")
		}
	}
	binding, ok := store.Profiles[name]
	if !ok {
		return fmt.Errorf("unknown local session profile %q", name)
	}
	if p.owner != nil {
		if ownerSet && *p.owner != binding.ExpectedOwner {
			return errors.New("--expect-owner differs from the selected session profile's expected owner")
		}
		*p.owner = binding.ExpectedOwner
	}
	*p.account, *p.config = binding.Account, binding.Config
	return nil
}
