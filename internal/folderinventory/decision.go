package folderinventory

import "slices"

// DecisionRule is the portable subset of a rule needed by C1. Known must be
// false for an unsupported constructor or an ambiguous/unmapped reference.
// Unknown flags are rejected by the evaluator, never interpreted as no flags.
type DecisionRule struct {
	Known   bool     `json:"known"`
	Flags   []string `json:"flags"`
	Pinned  []string `json:"pinned"`
	Include []string `json:"include"`
	Exclude []string `json:"exclude"`
}

type Decision struct {
	Key     string   `json:"key"`
	Outcome string   `json:"outcome"`
	Reasons []string `json:"reasons"`
	// Missing names the exact state fields, separately from C1's reason groups.
	Missing []string `json:"missing"`
}

// Decide applies C1 to one key using only the supplied scoped observation. A
// nil fact means that the key was not in that list, never an empty state card.
func Decide(rule DecisionRule, scope, key string, fact *EvidenceFact) Decision {
	d := Decision{Key: key, Outcome: "unknown", Reasons: []string{}, Missing: []string{}}
	finish := func(outcome string, reasons ...string) Decision {
		d.Outcome = outcome
		d.Reasons = uniqueStrings(append(d.Reasons, reasons...))
		d.Missing = uniqueStrings(d.Missing)
		return d
	}
	flags := map[string]bool{}
	for _, flag := range rule.Flags {
		switch flag {
		case "contacts", "non_contacts", "groups", "broadcasts", "bots", "exclude_read", "exclude_muted", "exclude_archived":
			flags[flag] = true
		default:
			return finish("unknown", "unknown_rule")
		}
	}
	if !rule.Known {
		return finish("unknown", "unknown_rule")
	}
	pin, include, exclude := slices.Contains(rule.Pinned, key), slices.Contains(rule.Include, key), slices.Contains(rule.Exclude, key)
	if exclude {
		if pin || include {
			d.Reasons = append(d.Reasons, "conflict")
		}
		return finish("excluded", "exclude")
	}
	// Exclusion is a property of the known rule and needs no dialog list.
	// Inclusion and category decisions do require this observation's scope.
	if scope == "unavailable" {
		return finish("unknown", "scope_unavailable")
	}
	if fact == nil {
		if pin || include {
			return finish("unknown", "explicit_outside_scope")
		}
		// Used only for a standalone query, never added to an evidence result.
		return finish("unknown", "not_listed")
	}
	if fact.ListedAt == nil {
		return finish("unknown", "missing_time")
	}
	if pin || include {
		if pin {
			return finish("member", "pinned")
		}
		return finish("member", "include")
	}
	if !flags["contacts"] && !flags["non_contacts"] && !flags["groups"] && !flags["broadcasts"] && !flags["bots"] {
		return finish("not_matched", "category")
	}
	// Conflicting/not-retained fields cannot be evidence even if a caller
	// accidentally supplies a non-null value for them.
	f := *fact
	missing := func(field, reason string) {
		d.Missing = append(d.Missing, field)
		d.Reasons = append(d.Reasons, reason)
		if slices.Contains(f.Conflicts, field) {
			d.Reasons = append(d.Reasons, "conflict")
		}
		if slices.Contains(f.NotRetained, field) {
			d.Reasons = append(d.Reasons, "not_retained")
		}
	}
	unusable := func(field string) bool {
		return slices.Contains(f.Conflicts, field) || slices.Contains(f.NotRetained, field)
	}
	if unusable("category") {
		f.Category = nil
	}
	if unusable("archived") {
		f.Archived = nil
	}
	if unusable("muted") {
		f.Muted = nil
	}
	if unusable("unread_count") {
		f.UnreadCount = nil
	}
	if unusable("unread_mark") {
		f.UnreadMark = nil
	}
	if unusable("mention") {
		f.Mention = nil
	}
	categoryKnown, category := f.Category != nil, false
	if categoryKnown {
		switch *f.Category {
		case "contact":
			category = flags["contacts"]
		case "non_contact":
			category = flags["non_contacts"]
		case "group":
			category = flags["groups"]
		case "broadcast":
			category = flags["broadcasts"]
		case "bot":
			category = flags["bots"]
		case "direct":
			category = flags["contacts"] && flags["non_contacts"]
			categoryKnown = category || (!flags["contacts"] && !flags["non_contacts"])
		default:
			categoryKnown = false
		}
	}
	// A dated state is required even for a proven category miss.
	if f.ObservedAt == nil {
		return finish("unknown", "missing_time")
	}
	if categoryKnown && !category {
		return finish("not_matched", "category")
	}
	// A proven dynamic exclusion wins over missing inputs to other tests.
	exclusions := []string{}
	if flags["exclude_archived"] && yes(f.Archived) {
		exclusions = append(exclusions, "archived")
	}
	read := f.UnreadCount != nil && *f.UnreadCount == 0 && no(f.UnreadMark) && no(f.Mention)
	if flags["exclude_read"] && read {
		exclusions = append(exclusions, "read")
	}
	if flags["exclude_muted"] && yes(f.Muted) && (no(f.Mention) || yes(f.Archived)) {
		exclusions = append(exclusions, "muted")
	}
	if len(exclusions) != 0 {
		return finish("excluded", exclusions...)
	}
	if !categoryKnown {
		if f.Origin == "key_only" {
			d.Reasons = append(d.Reasons, "missing_card")
		}
		missing("category", "missing_category")
	}
	if flags["exclude_archived"] && f.Archived == nil {
		missing("archived", "missing_archived")
	}
	positive := []string{}
	if flags["exclude_read"] {
		if f.UnreadCount != nil && *f.UnreadCount > 0 {
			positive = append(positive, "count")
		}
		if yes(f.UnreadMark) {
			positive = append(positive, "mark")
		}
		if yes(f.Mention) {
			positive = append(positive, "mention")
		}
		if len(positive) == 0 {
			if f.UnreadCount == nil {
				missing("unread_count", "missing_read")
			}
			if f.UnreadMark == nil {
				missing("unread_mark", "missing_read")
			}
			if f.Mention == nil {
				missing("mention", "missing_read")
			}
		}
	}
	if flags["exclude_muted"] && !no(f.Muted) {
		if yes(f.Mention) && no(f.Archived) {
			positive = append(positive, "mention_exception")
		} else {
			// Each reported field can still change this decision. No archive
			// input is needed when a negative mention already defeats the exception.
			if f.Muted == nil {
				missing("muted", "missing_muted")
			}
			if !yes(f.Archived) && f.Mention == nil {
				missing("mention", "missing_mention")
			}
			if !no(f.Mention) && f.Archived == nil {
				missing("archived", "missing_archived")
			}
		}
	}
	if len(d.Reasons) != 0 {
		return finish("unknown")
	}
	if len(positive) != 0 {
		return finish("member", positive...)
	}
	return finish("member", "category")
}

func uniqueStrings(values []string) []string {
	slices.Sort(values)
	return slices.Compact(values)
}
