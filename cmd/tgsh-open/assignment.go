package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	inventory "github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/appversion"
	"github.com/tgsh-app/tgsh-open/internal/archivefetch"
	"github.com/tgsh-app/tgsh-open/internal/assignment"
)

const assignmentHelp = `  tgsh-open assignment create|inspect|continue|cancel --dir DIR --db FILE --account LABEL --expect-owner ID --channel-id ID --from DATE --to DATE --timezone ZONE [--type photo|document] [--channel USERNAME] [--config FILE] [--proxy URL]

Create saves a new private assignment; inspect reads the local archive only.
Repeat the same independently supplied account, owner, channel ID, dates, timezone
and types on each invocation. Individual file lists are not supported.
Continue requires --channel and uses archive update,
which verifies the owner and channel before writing. Inspect is a local snapshot,
not proof of the current Telegram session. Cancellation is local. Results contain
private assignment and archive metadata; protect the output. A failed continuation
retains its update report and saved progress, including on FloodWait.
Continue and cancel hold an exclusive lock of the assignment directory from the
entry check through update, reconciliation and the final state write: a second
executor is refused with assignment blocked by competitor and changes nothing,
and a crashed holder releases the lock with its process. Legacy claims are never
taken over, even with an expired heartbeat. A renamed, replaced or copied
assignment directory is refused with assignment directory changed while locking.
Windows needs a local NTFS volume for that lock. Do not move or replace the
assignment directory while an executor holds its lock.`

type assignmentTypes []string

func (v *assignmentTypes) String() string     { return fmt.Sprint([]string(*v)) }
func (v *assignmentTypes) Set(s string) error { *v = append(*v, s); return nil }

var continueAssignment = assignment.Continue

type assignmentReport struct {
	Action string                     `json:"action"`
	Before *assignment.Result         `json:"before,omitempty"`
	Update *archivefetch.UpdateResult `json:"update,omitempty"`
	After  *assignment.Result         `json:"after,omitempty"`
	Reason string                     `json:"reason,omitempty"`
}

func runAssignment(ctx context.Context, args []string, out, diagnostics io.Writer) (int, error) {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, err := fmt.Fprintln(out, assignmentHelp)
		return finish(err)
	}
	action := args[0]
	if action != "create" && action != "inspect" && action != "continue" && action != "cancel" {
		return finish(errors.New("choose assignment create, inspect, continue or cancel"))
	}
	flags := flag.NewFlagSet("assignment "+action, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var dir, owner, peer string
	var opts archivefetch.Options
	var types assignmentTypes = []string{}
	flags.StringVar(&dir, "dir", "", "assignment directory")
	flags.StringVar(&opts.DB, "db", "", "archive database")
	flags.StringVar(&opts.Account, "account", "", "session account")
	flags.StringVar(&opts.Config, "config", "", "session config")
	flags.StringVar(&opts.Proxy, "proxy", os.Getenv("TG_PROXY"), "proxy")
	flags.StringVar(&opts.Channel, "channel", "", "channel username")
	flags.StringVar(&owner, "expect-owner", "", "expected owner")
	flags.StringVar(&peer, "channel-id", "", "expected channel ID")
	flags.StringVar(&opts.From, "from", "", "first date")
	flags.StringVar(&opts.To, "to", "", "last date")
	flags.StringVar(&opts.Timezone, "timezone", "", "timezone")
	flags.Var(&types, "type", "file type (repeatable)")
	timeout := flags.Duration("timeout", 5*time.Minute, "time budget")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, err = fmt.Fprintln(out, assignmentHelp)
			return finish(err)
		}
		return finish(err)
	}
	if flags.NArg() != 0 || dir == "" || opts.DB == "" || *timeout <= 0 {
		return finish(errors.New("assignment requires --dir, --db, flags only and positive timeout"))
	}
	ownerID, err := archiveID(owner, "--expect-owner")
	if err != nil {
		return finish(err)
	}
	peerID, err := archiveID(peer, "--channel-id")
	if err != nil {
		return finish(err)
	}
	goal := assignment.Goal{From: opts.From, To: opts.To, Timezone: opts.Timezone, Types: types, Files: []string{}}
	p, f := assignment.Digests(goal)
	session := assignment.Session{Owner: ownerID, Peer: peerID, Account: opts.Account, Build: appversion.Current(), ParametersDigest: p, FilesDigest: f}
	opts.ExpectedOwner = owner
	opts.ExpectedChannelID = peerID
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	report := assignmentReport{Action: action}
	if action == "create" {
		_, err = assignment.Create(dir, session, goal)
	} else {
		before := assignment.Inspect(ctx, dir, opts.DB, session, time.Now(), time.Minute)
		report.Before = &before
		switch action {
		case "inspect":
			if before.Status != "resumable" && before.Status != "completed" {
				err = fmt.Errorf("assignment %s: %s", before.Status, before.Reason)
			}
		case "cancel":
			err = assignment.Cancel(ctx, dir, session)
		case "continue":
			if opts.Channel == "" {
				err = errors.New("assignment continue requires --channel")
			} else {
				report.Update, err = continueAssignment(ctx, dir, session, opts, diagnostics)
			}
		}
	}
	if action != "inspect" {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		after := assignment.Inspect(clean, dir, opts.DB, session, time.Now(), time.Minute)
		report.After = &after
	}
	if err != nil {
		report.Reason = err.Error()
	}
	writeErr := inventory.WriteJSON(out, report)
	return finish(errors.Join(err, writeErr))
}
