package folderinventory

import (
	"cmp"
	"errors"
	"slices"
	"time"

	"github.com/tgsh-app/tgsh-open"
)

// Evidence is a private storage extension, not the folder-evidence-v2 exchange
// document. All facts come from this one scan; their source, origin and capture
// window are shared. ObservedAt dates completion of the scan, not an atomic
// server state. RuleAt dates the rules response within that capture window.
type Evidence struct {
	Version     int       `json:"version"`
	OwnerUserID string    `json:"owner_user_id"`
	Source      string    `json:"source"`
	Origin      string    `json:"origin"`
	Link        string    `json:"link"`
	StartedAt   time.Time `json:"started_at"`
	RuleAt      time.Time `json:"rule_at"`
	ObservedAt  time.Time `json:"observed_at"`
	Scope       string    `json:"scope"`
	Facts       []Fact    `json:"facts"`
}

// Fact has exactly one typed scan key. Nil differs from observed false or zero.
// No card, display text, access identifier or message is retained here.
type Fact struct {
	inventory.Key
	ListedAt    time.Time  `json:"listed_at"`
	ObservedAt  time.Time  `json:"observed_at"`
	Category    *string    `json:"category"`
	Archived    *bool      `json:"archived"`
	Muted       *bool      `json:"muted"`
	UnreadCount *int       `json:"unread_count"`
	UnreadMark  *bool      `json:"unread_mark"`
	Mention     *bool      `json:"mention"`
	Conflicts   []string   `json:"conflicts"`
	Overrides   []FactTime `json:"overrides,omitempty"`
}

// FactTime dates a field supplied by another page of the same scan. Its source
// remains the parent scan. O1 does not merge cards, inventories or settings RPCs.
type FactTime struct {
	Field string    `json:"field"`
	At    time.Time `json:"at"`
}

// RetainEvidence is called only by the collector that owns this scan. Equal
// timestamps or a membership result alone must never create evidence.
func RetainEvidence(owner string, started, ruleAt time.Time, snapshot Snapshot, dialogs map[inventory.Key]Dialog) *Evidence {
	e := &Evidence{Version: 1, OwnerUserID: owner, Source: "gotd", Origin: "scan", Link: "same_scan",
		StartedAt: started.UTC(), RuleAt: ruleAt.UTC(), ObservedAt: snapshot.ObservedAt.UTC(),
		Scope: evidenceScope(snapshot.DialogScan), Facts: make([]Fact, 0, len(dialogs))}
	for key, dialog := range dialogs {
		fact := dialog.Facts
		fact.Key = key
		if fact.Conflicts == nil {
			fact.Conflicts = []string{}
		}
		e.Facts = append(e.Facts, fact)
	}
	return e.Canonical()
}

func evidenceScope(scan *DialogScan) string {
	if scan == nil {
		return "unavailable"
	}
	if scan.Main.Status == inventory.Complete && scan.Archive.Status == inventory.Complete {
		return "complete"
	}
	return "partial"
}

// Canonical copies the slices so equivalent map/page orders replay identically
// without sorting a caller's snapshot, conflicts or field times in place.
func (e *Evidence) Canonical() *Evidence {
	if e == nil {
		return nil
	}
	copy := *e
	copy.Facts = slices.Clone(e.Facts)
	for i := range copy.Facts {
		copy.Facts[i].Conflicts = slices.Clone(copy.Facts[i].Conflicts)
		slices.Sort(copy.Facts[i].Conflicts)
		copy.Facts[i].Overrides = slices.Clone(copy.Facts[i].Overrides)
		slices.SortFunc(copy.Facts[i].Overrides, func(a, b FactTime) int { return cmp.Compare(a.Field, b.Field) })
	}
	slices.SortFunc(copy.Facts, func(a, b Fact) int {
		return cmp.Or(cmp.Compare(a.PeerType, b.PeerType), cmp.Compare(len(a.PeerID), len(b.PeerID)), cmp.Compare(a.PeerID, b.PeerID))
	})
	return &copy
}

// MergeFacts keeps known observations when another page has no value. A pair
// of observed, unequal values becomes a sticky conflict even after more pages.
// These fields do not participate in the existing v1 rule calculation.
func MergeFacts(a, b Fact) Fact {
	if b.ObservedAt.Before(a.ObservedAt) {
		a, b = b, a
	}
	if b.ListedAt.Before(a.ListedAt) {
		a.ListedAt = b.ListedAt
	}
	a.Conflicts = slices.Clone(a.Conflicts)
	a.Overrides = slices.Clone(a.Overrides)
	a.Category = mergeFactValue("category", a.Category, b.Category, &a, b)
	a.Archived = mergeFactValue("archived", a.Archived, b.Archived, &a, b)
	a.Muted = mergeFactValue("muted", a.Muted, b.Muted, &a, b)
	a.UnreadCount = mergeFactValue("unread_count", a.UnreadCount, b.UnreadCount, &a, b)
	a.UnreadMark = mergeFactValue("unread_mark", a.UnreadMark, b.UnreadMark, &a, b)
	a.Mention = mergeFactValue("mention", a.Mention, b.Mention, &a, b)
	slices.Sort(a.Conflicts)
	slices.SortFunc(a.Overrides, func(a, b FactTime) int { return cmp.Compare(a.Field, b.Field) })
	return a
}

func mergeFactValue[T comparable](field string, a, b *T, result *Fact, incoming Fact) *T {
	conflict := slices.Contains(result.Conflicts, field) || slices.Contains(incoming.Conflicts, field) || (a != nil && b != nil && *a != *b)
	if conflict {
		if !slices.Contains(result.Conflicts, field) {
			result.Conflicts = append(result.Conflicts, field)
		}
		result.Overrides = slices.DeleteFunc(result.Overrides, func(t FactTime) bool { return t.Field == field })
		return nil
	}
	if a != nil {
		return a
	}
	if b != nil {
		at := incoming.ObservedAt
		for _, override := range incoming.Overrides {
			if override.Field == field {
				at = override.At
			}
		}
		if !at.Equal(result.ObservedAt) {
			result.Overrides = append(result.Overrides, FactTime{Field: field, At: at})
		}
	}
	return b
}

// Validate binds evidence to one stored observation and rejects malformed or
// future facts. Legacy nil evidence is deliberately left unavailable.
func (e *Evidence) Validate(owner string, snapshot Snapshot) error {
	if e == nil {
		return nil
	}
	invalid := errors.New("invalid folder evidence for the selected observation")
	if e.Version != 1 || e.Source != "gotd" || e.Origin != "scan" || e.Link != "same_scan" ||
		!inventory.ValidID(e.OwnerUserID) || e.OwnerUserID != owner ||
		e.StartedAt.IsZero() || e.RuleAt.IsZero() || e.ObservedAt.IsZero() ||
		e.RuleAt.Before(e.StartedAt) || e.ObservedAt.Before(e.RuleAt) || !e.ObservedAt.Equal(snapshot.ObservedAt) ||
		e.Scope != evidenceScope(snapshot.DialogScan) || e.Facts == nil || (e.Scope == "unavailable" && len(e.Facts) != 0) {
		return invalid
	}
	if snapshot.DialogScan != nil {
		for _, status := range []ScanStatus{snapshot.DialogScan.Main, snapshot.DialogScan.Archive} {
			if status.Status != inventory.Complete && status.Status != inventory.Partial {
				return invalid
			}
		}
	}
	keys := make(map[inventory.Key]bool, len(e.Facts))
	withinScan := func(at time.Time) bool {
		return !at.IsZero() && !at.Before(e.StartedAt) && !at.After(e.ObservedAt)
	}
	for _, fact := range e.Facts {
		if !ValidPeerKey(fact.Key) || keys[fact.Key] || fact.Conflicts == nil || (fact.UnreadCount != nil && *fact.UnreadCount < 0) ||
			!withinScan(fact.ListedAt) || !withinScan(fact.ObservedAt) || fact.ObservedAt.Before(fact.ListedAt) {
			return invalid
		}
		keys[fact.Key] = true
		if fact.Category != nil {
			switch *fact.Category {
			case "contact", "non_contact", "direct", "bot":
				if fact.PeerType != "user" {
					return invalid
				}
			case "group":
				if fact.PeerType != "chat" && fact.PeerType != "channel" {
					return invalid
				}
			case "broadcast":
				if fact.PeerType != "channel" {
					return invalid
				}
			default:
				return invalid
			}
		}
		fields := map[string]bool{"category": fact.Category == nil, "archived": fact.Archived == nil, "muted": fact.Muted == nil,
			"unread_count": fact.UnreadCount == nil, "unread_mark": fact.UnreadMark == nil, "mention": fact.Mention == nil}
		seen := map[string]bool{}
		for _, conflict := range fact.Conflicts {
			if !fields[conflict] || seen[conflict] {
				return invalid
			}
			seen[conflict] = true
		}
		for _, override := range fact.Overrides {
			missing, knownField := fields[override.Field]
			if !knownField || missing || seen[override.Field] || !withinScan(override.At) || override.At.Before(fact.ListedAt) {
				return invalid
			}
			seen[override.Field] = true
		}
	}
	for _, folder := range snapshot.Folders {
		for _, member := range folder.Members {
			if !keys[member.Key] {
				return invalid
			}
		}
	}
	return nil
}
