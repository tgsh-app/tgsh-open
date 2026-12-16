package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/archiveplan"
)

func runArchivePlan(ctx context.Context, args []string, out io.Writer) (int, error) {
	flags := flag.NewFlagSet("archive plan", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var opts archivedb.PlanOptions
	var path, peerType, asOf string
	output := "json"
	opts.Mode = "strict"
	ambiguous := false
	bind := func(name string, dst *string) {
		seen := false
		flags.Func(name, "", func(value string) error {
			if seen {
				ambiguous = true
			}
			seen = true
			*dst = value
			return nil
		})
	}
	id := func(name string, dst *int64) {
		flags.Func(name, "positive decimal ID", func(value string) error {
			if *dst != 0 {
				ambiguous = true
			}
			n, err := archiveID(value, "--"+name)
			*dst = n
			return err
		})
	}
	bind("db", &path)
	bind("account", &opts.Account)
	bind("peer-type", &peerType)
	id("peer-id", &opts.ChannelID)
	id("owner", &opts.OwnerID)
	id("expect-owner", &opts.ExpectedOwner)
	bind("from", &opts.From)
	bind("to", &opts.To)
	bind("timezone", &opts.Timezone)
	bind("as-of", &asOf)
	bind("mode", &opts.Mode)
	flags.Func("types", "comma-separated attachment types", func(value string) error {
		ambiguous = ambiguous || opts.Types != nil
		opts.Types = strings.Split(value, ",")
		return nil
	})
	bind("output", &output)
	var policySet bool
	flags.BoolFunc("execution-forbidden", "suppress proposed actions", func(v string) error {
		ambiguous = ambiguous || policySet
		policySet = true
		forbidden, err := strconv.ParseBool(v)
		opts.ExecutionForbidden = forbidden
		return err
	})
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return writeHelp(out, flags.Name())
	}
	plan := archiveplan.Refuse("invalid_input")
	if ambiguous {
		plan = archiveplan.Refuse("unresolved")
	} else if err == nil && flags.NArg() == 0 && peerType == "channel" && (output == "json" || output == "text") && strings.HasSuffix(asOf, "Z") {
		if opts.AsOf, err = time.Parse(time.RFC3339Nano, asOf); err == nil {
			plan = archivedb.PlanHistory(ctx, path, opts)
		}
	}
	if output == "text" {
		_, err = io.WriteString(out, planText(plan))
	} else {
		err = inventory.WriteJSON(out, plan)
	}
	if err == nil && plan.Decision == "refused" {
		return 1, nil
	}
	return finish(err)
}

func planText(plan archiveplan.Plan) string {
	if plan.Decision == "refused" {
		return "refused " + plan.Reason + "\n"
	}
	var b strings.Builder
	r := plan.Request
	fmt.Fprintf(&b, "channel %s  account %q  owner %s  %s to %s (%s)  as of %s\n",
		r.Scope.PeerID, r.Scope.Account, r.Scope.Owner, r.First, r.Last, r.Timezone, r.AsOf.Format(time.RFC3339Nano))
	fmt.Fprintf(&b, "history %s  decision %s  prior_equivalent %t\n", plan.History, plan.Decision, plan.PriorEquivalent)
	if len(plan.Reasons) > 0 {
		fmt.Fprintln(&b, "reasons", strings.Join(plan.Reasons, ", "))
	}
	for _, f := range plan.Files {
		fmt.Fprintf(&b, "%s  expected_known %t  verified %d  missing %d  damaged %d  unavailable %d  unverified %d\n",
			f.Type, f.ExpectedKnown, f.Verified, f.Missing, f.Damaged, f.Unavailable, f.Unverified)
	}
	if slices.Contains(r.Types, "video") {
		fmt.Fprintln(&b, "Video is unsupported. Only photos and documents can be checked or backfilled.")
	} else if slices.Contains(plan.Reasons, "unsupported") {
		fmt.Fprintln(&b, "The archive records an unsupported media variant. Backfill cannot retrieve it.")
	}
	if slices.Contains(plan.Reasons, "incomplete_catalog") {
		fmt.Fprintln(&b, "The archive does not prove a complete list of requested attachments.")
	}
	if slices.Contains(plan.Reasons, "unresolved") {
		if len(plan.Files) == 0 {
			fmt.Fprintln(&b, "Ownerless records cannot confirm this history.")
		} else {
			fmt.Fprintln(&b, "Check ownership and backfill eligibility. Backfill cannot repair stored blobs.")
		}
	}
	if slices.Contains(plan.Reasons, "unproven") {
		fmt.Fprintln(&b, "Import completeness was declared without independent proof.")
	}
	if slices.Contains(plan.Reasons, "incomplete_attempt") {
		fmt.Fprintln(&b, "An incomplete attempt cannot confirm coverage.")
	}
	write := func(kind string, windows []archiveplan.Window) {
		for _, w := range windows {
			fmt.Fprintf(&b, "%s [%s, %s)\n", kind, w.Start.Format(time.RFC3339), w.End.Format(time.RFC3339))
		}
	}
	write("covered", plan.Covered)
	write("gap", plan.Gaps)
	for _, a := range plan.Actions {
		write(a.Kind, a.Windows)
		for _, ref := range a.Files {
			fmt.Fprintln(&b, a.Kind, "file", ref)
		}
	}
	return b.String()
}
