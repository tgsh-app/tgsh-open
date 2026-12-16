package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"strings"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/archivefetch"
)

func runArchiveExecute(ctx context.Context, args []string, out, diagnostics io.Writer) (int, error) {
	flags := flag.NewFlagSet("archive execute", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var opts archivefetch.ExecuteOptions
	var profile, types string
	r := &opts.Request
	r.Scope.Feed = "main"
	r.Mode = "strict"
	opts.Proxy = os.Getenv("TG_PROXY")
	timeout := 5 * time.Minute
	// Reject even identical duplicate flags. Never let a later value
	// replace a denial or change the request being authorized.
	bind := func(name string, dst *string) {
		flags.StringVar(dst, name, *dst, "")
	}
	bind("db", &opts.DB)
	bind("account", &r.Scope.Account)
	bind("owner", &r.Scope.Owner)
	bind("session-profile", &profile)
	bind("peer-type", &r.Scope.PeerType)
	bind("peer-id", &r.Scope.PeerID)
	bind("channel", &opts.Channel)
	bind("from", &r.First)
	bind("to", &r.Last)
	bind("timezone", &r.Timezone)
	bind("types", &types)
	bind("mode", &r.Mode)
	bind("proxy", &opts.Proxy)
	flags.DurationVar(&timeout, "timeout", timeout, "command time budget")
	flags.BoolVar(&opts.Online, "online", false, "allow execution")
	flags.BoolVar(&opts.ExecutionForbidden, "execution-forbidden", false, "forbid execution")
	flags.VisitAll(func(f *flag.Flag) { f.Value = &onceValue{Value: f.Value, allowEmpty: f.Name == "proxy"} })
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return writeHelp(out, flags.Name())
	}
	if err != nil || flags.NArg() != 0 || timeout <= 0 || !opts.Online || !validProfileName.MatchString(profile) {
		return finish(withHelp(flags.Name(), errors.New("provide one explicit request, --session-profile and --online")))
	}
	r.Types = strings.Split(types, ",")
	// The profile is the only session selector. The archive label and
	// owner are independent assertions, never profile overrides.
	dir, err := profileDir()
	if err != nil {
		return finish(errors.New("cannot locate local session profiles"))
	}
	store, err := readProfileStore(dir)
	binding, ok := store.Profiles[profile]
	if err != nil || !ok || binding.Account != r.Scope.Account || binding.ExpectedOwner != r.Scope.Owner {
		return finish(errors.New("archive account and owner must match the explicit session profile"))
	}
	opts.Account, opts.Config, opts.ExpectedOwner = binding.Account, binding.Config, binding.ExpectedOwner
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	report, err := archivefetch.Execute(ctx, opts, diagnostics)
	if report != nil {
		if writeErr := inventory.WriteJSON(out, report); writeErr != nil {
			return finish(writeErr)
		}
	}
	if err != nil {
		return finish(withHelp(flags.Name(), errors.New("archive execution failed, check the request, local archive and session access")))
	}
	if report.After.Decision != "satisfied" {
		return 2, nil
	}
	return 0, nil
}

type onceValue struct {
	flag.Value
	seen, allowEmpty bool
}

func (v *onceValue) Set(s string) error {
	if v.seen || !v.allowEmpty && s == "" {
		return errors.New("empty or duplicate flag")
	}
	v.seen = true
	return v.Value.Set(s)
}

func (v *onceValue) IsBoolFlag() bool {
	b, ok := v.Value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}
