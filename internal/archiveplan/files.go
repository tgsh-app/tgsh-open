package archiveplan

import "slices"

type FileSummary struct {
	Type          string `json:"type"`
	ExpectedKnown bool   `json:"expected_known"`
	Verified      int    `json:"verified"`
	Missing       int    `json:"missing"`
	Damaged       int    `json:"damaged"`
	Unavailable   int    `json:"unavailable"`
	Unverified    int    `json:"unverified"`
}

// Catalog keys are opaque references to individual scoped observation items.
// A nil or incomplete catalog supplies no proof of the total, even at zero.
type Catalog struct {
	ExpectedKnown bool
	Items         map[string]FileCheck
}

type FileCheck struct {
	State     string
	Fetchable bool
	NoRoute   bool // Confirmed loss of stored bytes that backfill cannot repair.
}

func ValidTypes(types []string) bool {
	for i, kind := range types {
		if (kind != "photo" && kind != "document" && kind != "video") || slices.Contains(types[:i], kind) {
			return false
		}
	}
	return true
}

type fileWork struct {
	fetch, verify []string
	incomplete    bool
	unavailable   bool
	unsupported   bool
	unresolved    bool
	noRoute       bool
}

func (work *fileWork) count(f *FileSummary, ref string, item FileCheck) {
	switch item.State {
	case "verified":
		f.Verified++
		return
	case "unsupported":
		f.Unverified++
		work.unsupported = true
		return
	case "unavailable":
		f.Unavailable++
		work.unavailable = true
		return
	case "missing", "damaged":
		if item.State == "missing" {
			f.Missing++
		} else {
			f.Damaged++
		}
		if item.Fetchable && ref != "" {
			work.fetch = append(work.fetch, ref)
			return
		}
		work.unresolved = true
		if item.NoRoute {
			work.noRoute = true
			return
		}
	default:
		f.Unverified++
	}
	if ref != "" {
		work.verify = append(work.verify, ref)
	}
}

func (p Plan) checkFiles(catalogs map[string]*Catalog) fileWork {
	var work fileWork
	for _, kind := range p.Request.Types {
		f := FileSummary{Type: kind}
		if kind == "video" {
			work.unsupported = true
		} else if c := catalogs[kind]; c != nil {
			f.ExpectedKnown = c.ExpectedKnown
			for ref, item := range c.Items {
				work.count(&f, ref, item)
			}
		}
		if !f.ExpectedKnown || f.Missing+f.Damaged+f.Unavailable+f.Unverified > 0 {
			p.PriorEquivalent = false
			work.incomplete = true
		}
		p.Files = append(p.Files, f)
	}
	return work
}

func (p *Plan) applyFiles(work fileWork, forbidden bool) {
	if !work.incomplete {
		return
	}
	for _, f := range p.Files {
		if f.Type != "video" && !f.ExpectedKnown {
			p.note("incomplete_catalog")
		}
		if f.Missing > 0 {
			p.note("missing")
		}
		if f.Damaged > 0 {
			p.note("damaged")
		}
		if f.Unverified > 0 {
			p.note("unchecked")
		}
	}
	if work.unavailable {
		p.note("unavailable")
	}
	if work.unsupported {
		p.note("unsupported")
	}
	if work.unresolved {
		p.note("unresolved")
	}
	if forbidden {
		p.note("forbidden")
		p.Decision = "blocked"
		return
	}
	if p.Decision == "wait" || p.Decision == "blocked" {
		return
	}
	if p.Decision == "satisfied" {
		p.Decision = "verify"
		if work.unsupported || work.unavailable || work.noRoute {
			p.Decision = "blocked"
		}
	}
	if len(work.fetch) > 0 {
		slices.Sort(work.fetch)
		p.Actions = append(p.Actions, Action{Kind: "fetch", Windows: []Window{}, Files: work.fetch})
		p.Decision = "work"
	}
	if len(work.verify) > 0 {
		slices.Sort(work.verify)
		p.Actions = append(p.Actions, Action{Kind: "verify", Windows: []Window{}, Files: work.verify})
		if p.Decision != "work" {
			p.Decision = "verify"
		}
	}
}
