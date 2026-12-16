package archivefetch

import (
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/archiveplan"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

// ExecuteOptions separates the caller's goal from the selected local session.
// A serialized plan or caller-selected cutoff is never execution authority.
type ExecuteOptions struct {
	DB, Config, Proxy, Account, ExpectedOwner, Channel string
	Request                                            archiveplan.Request
	Online, ExecutionForbidden                         bool
}

type Execution struct {
	Before archiveplan.Plan `json:"before"`
	Steps  []ExecutionStep  `json:"steps"`
	After  archiveplan.Plan `json:"after"`
	Stop   string           `json:"stop,omitempty"`
}

type ExecutionStep struct {
	Kind   string `json:"kind"`
	Day    string `json:"day,omitempty"`
	File   string `json:"file,omitempty"`
	Status string `json:"status"`
}

func Execute(ctx context.Context, opts ExecuteOptions, diagnostics io.Writer) (*Execution, error) {
	return execute(ctx, opts, time.Now, func(o Options, files bool) runSession {
		if files {
			return liveSession(o, diagnostics)
		}
		return archiveSession(o, stopOnFloodWait(diagnostics))
	})
}

type execution struct {
	opts   Options
	goal   archivedb.PlanOptions
	dates  archivecalendar.Range
	file   os.FileInfo
	report *Execution
	// These sets can only shrink. Nothing discovered by a live read
	// (including a new missing attachment) grants another action.
	days  map[string]archivecalendar.Interval
	files map[string]archivedb.FileTarget
}

func execute(ctx context.Context, opts ExecuteOptions, now func() time.Time, session func(Options, bool) runSession) (*Execution, error) {
	r := opts.Request
	username := strings.TrimPrefix(opts.Channel, "@")
	dates, err := archivecalendar.Parse(r.First, r.Last, r.Timezone)
	if !opts.Online || !gotdconfig.ValidUserLabel(opts.Account) || opts.Account != r.Scope.Account ||
		!inventory.ValidID(opts.ExpectedOwner) || opts.ExpectedOwner != r.Scope.Owner ||
		r.Scope.Feed != "main" || r.Scope.PeerType != "channel" || !inventory.ValidID(r.Scope.PeerID) ||
		len(r.Types) == 0 || !archiveplan.ValidTypes(r.Types) || slices.Contains(r.Types, "video") ||
		!r.AsOf.IsZero() || err != nil || !dates.UniqueMidnights() ||
		opts.Channel != "" && !usernamePattern.MatchString(username) {
		return nil, errors.New("invalid or unauthorized archive execution request")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	owner, _ := strconv.ParseInt(opts.ExpectedOwner, 10, 64)
	id, _ := strconv.ParseInt(r.Scope.PeerID, 10, 64)
	live := Options{DB: opts.DB, Account: opts.Account, Config: opts.Config, Proxy: opts.Proxy, ExpectedOwner: opts.ExpectedOwner,
		Channel: username, From: r.First, To: r.Last, Timezone: r.Timezone, clock: now}
	e := execution{opts: live, dates: dates, goal: archivedb.PlanOptions{
		CoverageOptions: live.coverage(id, owner), ExpectedOwner: owner, Mode: r.Mode, Types: slices.Clone(r.Types),
		ExecutionForbidden: opts.ExecutionForbidden,
	}, report: &Execution{Steps: []ExecutionStep{}}}
	e.file, err = os.Stat(opts.DB)
	if err != nil || !e.file.Mode().IsRegular() {
		return nil, errors.New("archive unavailable")
	}
	if err := e.refresh(ctx); err != nil {
		return nil, err
	}
	e.report.Before = e.report.After
	if len(e.days)+len(e.files) == 0 {
		return e.result(nil)
	}
	for _, files := range []bool{false, true} {
		if !e.pending(files) {
			continue
		}
		if err = e.refresh(ctx); err != nil {
			break
		}
		if !e.pending(files) {
			continue
		}
		if err = e.checkWritable(); err != nil {
			break
		}
		if err = e.run(ctx, session(live, files), files); err != nil {
			break
		}
	}
	// Report committed work even after a timeout or a late session error.
	if ctx.Err() != nil {
		final, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return e.result(errors.Join(err, ctx.Err(), e.refresh(final)))
	}
	return e.result(errors.Join(err, e.refresh(ctx)))
}

func (e *execution) checkWritable() error {
	f, err := os.OpenFile(e.opts.DB, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(info, e.file) {
		return errors.New("archive changed")
	}
	return nil
}

func (e *execution) result(err error) (*Execution, error) {
	switch {
	case errors.Is(err, gotdconfig.ErrOwnerMismatch):
		e.report.Stop = "wrong_owner"
	case errors.Is(err, errHistoryPeerMismatch), errors.Is(err, ErrAccessDenied):
		e.report.Stop = "peer_unavailable"
	case errors.Is(err, archivedb.ErrAttachmentConflict):
		e.report.Stop = "file_conflict"
	case errors.Is(err, context.Canceled):
		e.report.Stop = "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		e.report.Stop = "timeout"
	case err != nil:
		e.report.Stop = "failed"
	case e.report.After.Decision == "work":
		e.report.Stop = "no_authorized_step"
	case e.report.After.Decision != "satisfied":
		e.report.Stop = e.report.After.Decision
	}
	return e.report, err
}

func (e *execution) pending(files bool) bool {
	if files {
		return len(e.files) > 0
	}
	return len(e.days) > 0
}

func (e *execution) refresh(ctx context.Context) error {
	info, err := os.Stat(e.opts.DB)
	now := e.opts.now().UTC()
	if err != nil || !os.SameFile(info, e.file) || now.Before(e.goal.AsOf) {
		e.report.After = archiveplan.Refuse("unavailable_store")
		return errors.New("archive or clock changed")
	}
	e.goal.AsOf = now
	p, routes := archivedb.PlanWithTargets(ctx, e.opts.DB, e.goal)
	e.report.After = p
	if p.Details == nil || p.More {
		return errors.New("cannot establish current archive plan")
	}
	days := p.ReadDays(e.dates)
	files := make(map[string]archivedb.FileTarget)
	if p.Decision == "work" && e.opts.Channel != "" {
		for _, action := range p.Actions {
			if action.Kind != "fetch" {
				continue
			}
			for _, ref := range action.Files {
				if target, ok := routes[ref]; ok && strings.EqualFold(target.Username, e.opts.Channel) {
					files[ref] = target
				}
			}
		}
	}
	if e.days == nil {
		e.days, e.files = days, files
	} else {
		maps.DeleteFunc(e.days, func(day string, bounds archivecalendar.Interval) bool { return days[day] != bounds })
		maps.DeleteFunc(e.files, func(ref string, target archivedb.FileTarget) bool { return files[ref] != target })
	}
	return ctx.Err()
}

func checkBroadcast(chats []tg.ChatClass, id int64) error {
	found := false
	for _, chat := range chats {
		switch c := chat.(type) {
		case *tg.ChannelForbidden:
			if c != nil && c.ID == id {
				return ErrAccessDenied
			}
		case *tg.Channel:
			if c == nil || c.ID != id {
				continue
			}
			if found || c.Min || !c.Broadcast || c.Megagroup || c.AccessHash == 0 {
				return errHistoryPeerMismatch
			}
			found = true
		}
	}
	if !found {
		return errHistoryPeerMismatch
	}
	return nil
}

func (e *execution) run(commandCtx context.Context, run runSession, files bool) error {
	var called bool
	var callbackErr error
	runErr := run(commandCtx, func(ctx context.Context, api *tg.Client, owner int64) (err error) {
		if called {
			return errors.New("duplicate archive session callback")
		}
		called = true
		defer func() { callbackErr = err }()
		if owner != e.goal.OwnerID {
			return gotdconfig.ErrOwnerMismatch
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		var peer tg.InputPeerClass
		name := e.opts.Channel
		if name != "" {
			peer, err = resolvePublic(ctx, api, name, e.goal.ChannelID)
		} else {
			target := dialogPeer{"channel", e.goal.ChannelID}
			name = target.String()
			peer, err = resolveDialogKind(ctx, api, target, owner, true)
		}
		if err != nil {
			return err
		}
		channel, ok := peer.(*tg.InputPeerChannel)
		if !ok || channel == nil || channel.ChannelID != e.goal.ChannelID {
			return errHistoryPeerMismatch
		}
		if files {
			return e.fetchFiles(ctx, api, channel)
		}
		if err := e.refresh(ctx); err != nil {
			return err
		}
		return e.updateDays(ctx, commandCtx, api, channel, name)
	})
	if !called && runErr == nil {
		return errors.New("archive session ended before verification")
	}
	if callbackErr != nil && !errors.Is(runErr, callbackErr) {
		return errors.Join(callbackErr, runErr)
	}
	return runErr
}

func (e *execution) updateDays(ctx, commandCtx context.Context, api *tg.Client, peer *tg.InputPeerChannel, name string) error {
	for _, day := range slices.Sorted(maps.Keys(e.days)) {
		scope := e.goal.CoverageOptions
		scope.From, scope.To = day, day
		coverage, err := archivedb.UpdateCoverage(ctx, e.opts.DB, scope)
		if err != nil {
			return err
		}
		update := planUpdate(scope, coverage.Days, e.opts.now())
		if len(update.Planned) == 0 {
			continue
		}
		bounds := e.days[day]
		if len(update.Planned) != 1 || update.Planned[0] != scope.Window || len(coverage.Days) != 1 ||
			coverage.Days[0].Interval != bounds || update.CoverageOptions != scope {
			return archivedb.ErrDayChanged
		}
		grant := archivedb.DayRead{File: e.file, Bounds: bounds, Types: e.goal.Types}
		published, closed, err := updateWindow(ctx, commandCtx, api, peer, e.opts.DB, scope, name, e.opts.now, &grant)
		if errors.Is(err, archivedb.ErrDayChanged) {
			continue
		}
		step := ExecutionStep{Kind: "read", Day: day, Status: "completed"}
		if err != nil {
			step.Status = "failed"
		} else if !closed || published.HasUnavailableFiles() {
			step.Status = "partial"
		}
		e.report.Steps = append(e.report.Steps, step)
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (e *execution) fetchFiles(ctx context.Context, api *tg.Client, peer *tg.InputPeerChannel) error {
	for _, ref := range slices.Sorted(maps.Keys(e.files)) {
		if err := e.refresh(ctx); err != nil {
			return err
		}
		target, ok := e.files[ref]
		if !ok {
			continue
		}
		file, err := backfillFile(ctx, api, peer, e.opts, target.Message, e.goal.OwnerID, &target)
		e.report.Steps = append(e.report.Steps, ExecutionStep{Kind: "fetch", File: ref, Status: file.Status})
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}
