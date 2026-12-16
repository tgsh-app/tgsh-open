// Package archiveplan evaluates history and attachment evidence without executing a plan.
package archiveplan

import (
	"slices"
	"strings"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/archivecalendar"
)

const version = "archive-plan/1"

type Scope struct {
	Owner    string `json:"owner"`
	Account  string `json:"account"`
	PeerType string `json:"peer_type"`
	PeerID   string `json:"peer_id"`
	Feed     string `json:"feed"`
}

type Request struct {
	Scope    Scope     `json:"scope"`
	First    string    `json:"first"`
	Last     string    `json:"last"`
	Timezone string    `json:"timezone"`
	AsOf     time.Time `json:"as_of"`
	Types    []string  `json:"types"`
	Mode     string    `json:"mode"`
}

type Window struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

type Evidence struct {
	ID       string    `json:"id"`
	Method   string    `json:"method"`
	At       time.Time `json:"at"`
	Window   Window    `json:"window"`
	Quality  string    `json:"quality"`
	Imported bool      `json:"imported"`
}

type Action struct {
	Kind    string   `json:"kind"`
	Windows []Window `json:"windows"`
	Files   []string `json:"files"`
}

type Plan struct {
	Version  string `json:"version"`
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
	*Details
}

type Details struct {
	Source          string        `json:"source"`
	Request         Request       `json:"request"`
	History         string        `json:"history"`
	Covered         []Window      `json:"covered"`
	Gaps            []Window      `json:"gaps"`
	Evidence        []Evidence    `json:"evidence"`
	Files           []FileSummary `json:"files"`
	PriorEquivalent bool          `json:"prior_equivalent"`
	Reasons         []string      `json:"reasons"`
	Actions         []Action      `json:"actions"`
	More            bool          `json:"more"`
}

func Refuse(reason string) Plan {
	return Plan{Version: version, Decision: "refused", Reason: reason}
}

// Facts contains only evidence for the requested scope. Ownerless declarations
// have no observation time in the archive and can only prompt reconciliation.
type Facts struct {
	Catalogs           map[string]*Catalog
	Evidence           []Evidence
	Claims             []archivecalendar.Interval
	Unattributed       bool
	PriorEquivalent    bool
	ExecutionForbidden bool
}

func UTC(i archivecalendar.Interval) Window {
	return Window{Start: time.Unix(i.Start, 0).UTC(), End: time.Unix(i.End, 0).UTC()}
}

func (p Plan) note(reason string) {
	if !slices.Contains(p.Reasons, reason) {
		p.Reasons = append(p.Reasons, reason)
	}
}

// History evaluates one request against a single snapshot. Check preservation
// before deciding whether a previous operation can replace a history read.
func History(req Request, dates archivecalendar.Range, facts Facts) Plan {
	if !ValidTypes(req.Types) {
		return Refuse("invalid_input")
	}
	req.Types = append([]string{}, req.Types...)
	p := Plan{Version: version, Details: &Details{
		Source: "open", Request: req, History: "unknown", PriorEquivalent: facts.PriorEquivalent,
		Evidence: []Evidence{}, Files: []FileSummary{}, Reasons: []string{}, Actions: []Action{},
	}}
	files := p.checkFiles(facts.Catalogs)
	p = p.history(dates, facts)
	if p.Details != nil {
		p.applyFiles(files, facts.ExecutionForbidden)
	}
	return p
}

func (p Plan) history(dates archivecalendar.Range, facts Facts) Plan {
	req := p.Request
	bounds := dates.Bounds()
	var proof []archivecalendar.Interval
	check := slices.Clone(facts.Claims)
	if facts.Unattributed {
		p.note("unresolved")
	}
	if len(check) > 0 {
		p.note("unproven")
	}
	slices.SortFunc(facts.Evidence, func(a, b Evidence) int {
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	seen := make(map[string]bool, len(facts.Evidence))
	for _, e := range facts.Evidence {
		i := archivecalendar.Interval{Start: e.Window.Start.Unix(), End: e.Window.End.Unix()}
		if i.Start >= i.End || e.ID == "" || seen[e.ID] || e.At.IsZero() ||
			e.At.Year() < 1 || e.At.Year() > 9999 || e.Window.Start.Year() < 1 || e.Window.End.Year() > 9999 {
			return Refuse("unavailable_store")
		}
		seen[e.ID] = true
		if i.Start >= bounds.End || i.End <= bounds.Start || e.At.After(req.AsOf) {
			continue
		}
		switch e.Quality {
		case "proven", "empty":
			i.End = min(i.End, req.AsOf.Unix())
			if i.End <= i.Start {
				continue
			}
			proof = append(proof, i)
			e.Window = UTC(i)
		case "interrupted":
			p.note("incomplete_attempt")
		case "pending":
			p.note("unsettled")
			check = append(check, i)
		case "only_own":
			p.History = "partial"
			p.note("only_own")
			check = append(check, i)
		case "unknown":
			if e.Imported {
				p.note("unproven")
			} else {
				p.note("incomplete_attempt")
			}
			check = append(check, i)
		case "claimed":
			p.note("unproven")
			check = append(check, i)
		default:
			return Refuse("unavailable_store")
		}
		p.Evidence = append(p.Evidence, e)
	}
	covered, gaps := archivecalendar.Coverage(bounds, proof)
	p.Covered, p.Gaps = windows(covered), windows(gaps)
	closed := p.closedWindow(dates)
	switch {
	case len(covered) > 0 && len(gaps) == 0:
		p.History, p.Decision = "complete", "satisfied"
		return p
	case len(covered) > 0:
		p.History = "partial"
	case bounds.Start == bounds.End:
		p.Decision = "blocked"
		return p
	}
	p.note("not_covered")
	if req.Mode == "repeat" && p.PriorEquivalent {
		p.note("prior_equivalent")
		p.Decision = "reused"
		return p
	}
	if facts.ExecutionForbidden {
		p.Decision = "blocked"
		p.note("forbidden")
		return p
	}
	// Split only closed gaps. An unsettled attempt on one date must not
	// suppress a read of an unrelated gap.
	read := gaps
	var verify []archivecalendar.Interval
	if len(check) > 0 || closed != bounds {
		_, read = archivecalendar.Coverage(closed, append(slices.Clone(covered), check...))
		_, verify = archivecalendar.Coverage(closed, append(covered, read...))
	}
	p.Decision = "wait"
	if len(read) > 0 {
		p.Decision = "work"
		p.Actions = append(p.Actions, Action{Kind: "read", Windows: windows(read), Files: []string{}})
	}
	if len(verify) > 0 {
		if len(read) == 0 {
			p.Decision = "verify"
		}
		p.Actions = append(p.Actions, Action{Kind: "verify", Windows: windows(verify), Files: []string{}})
	}
	return p
}

func (p Plan) closedWindow(dates archivecalendar.Range) archivecalendar.Interval {
	closed := dates.Bounds()
	now := p.Request.AsOf.Unix()
	for d := dates.First; !d.After(dates.Last); d = d.AddDate(0, 0, 1) {
		day := dates.Day(d)
		switch {
		case day.Start == day.End:
			p.note("skipped_day")
		case day.End > now:
			closed.End = min(closed.End, day.Start)
			if day.Start > now {
				p.note("future")
			} else {
				p.note("incomplete_day")
			}
		}
	}
	return closed
}

func windows(intervals []archivecalendar.Interval) []Window {
	result := make([]Window, len(intervals))
	for i, w := range intervals {
		result[i] = UTC(w)
	}
	return result
}
