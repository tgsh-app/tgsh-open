package folderinventory

import (
	"errors"
	"slices"
	"time"

	"github.com/tgsh-app/tgsh-open"
)

// EvidenceDocument is exactly folder-evidence-v2/schema.json. Storage Evidence
// and the public v1 Snapshot deliberately remain separate from this projection.
type EvidenceDocument struct {
	OwnerUserID string           `json:"owner_user_id"`
	Scope       string           `json:"scope"`
	ScopeAt     *string          `json:"scope_at"`
	Link        string           `json:"link"`
	Facts       []EvidenceFact   `json:"facts"`
	History     []HistoryFact    `json:"history"`
	Folders     []EvidenceResult `json:"folders"`
}

type EvidenceFact struct {
	Key         string         `json:"key"`
	ListedAt    *string        `json:"listed_at"`
	ObservedAt  *string        `json:"observed_at"`
	Origin      string         `json:"origin"`
	Overrides   []EvidenceTime `json:"overrides"`
	NotRetained []string       `json:"not_retained"`
	Category    *string        `json:"category"`
	Archived    *bool          `json:"archived"`
	Muted       *bool          `json:"muted"`
	UnreadCount *int           `json:"unread_count"`
	UnreadMark  *bool          `json:"unread_mark"`
	Mention     *bool          `json:"mention"`
	Conflicts   []string       `json:"conflicts"`
}

type EvidenceTime struct {
	Field  string  `json:"field"`
	Source string  `json:"source"`
	At     *string `json:"at"`
}

type HistoryFact struct {
	Key        string  `json:"key"`
	ObservedAt *string `json:"observed_at"`
}

type EvidenceResult struct {
	FolderID  int               `json:"folder_id"`
	RuleAt    *string           `json:"rule_at"`
	RuleKnown bool              `json:"rule_known"`
	Members   []string          `json:"members"`
	Unknown   []EvidenceUnknown `json:"unknown"`
	Complete  bool              `json:"complete"`
	Reasons   []string          `json:"reasons"`
}

type EvidenceUnknown struct {
	Key     string   `json:"key"`
	Reasons []string `json:"reasons"`
}

func evidenceTime(at time.Time) *string {
	if at.IsZero() {
		return nil
	}
	return new(at.UTC().Format(time.RFC3339Nano))
}

func typedKey(key inventory.Key) string { return key.PeerType + "/" + key.PeerID }

func decisionRule(f Folder) DecisionRule {
	r := DecisionRule{Known: supportedFolder(f) && f.Constructor == "", Flags: []string{}, Pinned: []string{}, Include: []string{}, Exclude: []string{}}
	// These reasons retain rule information which the boolean v1 flags cannot
	// represent. Never reinterpret an unsupported extension as an empty rule.
	for _, reason := range f.Reasons {
		switch reason {
		case "unsupported_filter", "unsupported_rule_peer", "duplicate_folder_id", "invalid_folder_id":
			r.Known = false
		}
	}
	for _, list := range []struct {
		refs []RulePeer
		out  *[]string
	}{
		{f.Rules.Pinned, &r.Pinned}, {f.Rules.Include, &r.Include}, {f.Rules.Exclude, &r.Exclude},
	} {
		for _, ref := range list.refs {
			if !ValidPeerKey(ref.Key) {
				r.Known = false
				continue
			}
			key := typedKey(ref.Key)
			if !slices.Contains(*list.out, key) {
				*list.out = append(*list.out, key)
			}
		}
	}
	for _, flag := range []struct {
		name string
		on   bool
	}{
		{"contacts", f.Rules.Contacts}, {"non_contacts", f.Rules.NonContacts}, {"groups", f.Rules.Groups},
		{"broadcasts", f.Rules.Broadcasts}, {"bots", f.Rules.Bots}, {"exclude_read", f.Rules.ExcludeRead},
		{"exclude_muted", f.Rules.ExcludeMuted}, {"exclude_archived", f.Rules.ExcludeArchived},
	} {
		if flag.on {
			r.Flags = append(r.Flags, flag.name)
		}
	}
	return r
}

// ExportEvidence accepts only one owner's exact observation. Nil is a missing
// observation; nil snapshot.Evidence is legacy precision, never a later lookup.
// Legacy membership is preserved by the caller's v1 base, not turned into facts.
func ExportEvidence(owner string, snapshot *Snapshot) (EvidenceDocument, error) {
	doc := EvidenceDocument{OwnerUserID: owner, Scope: "unavailable", Link: "unknown", Facts: []EvidenceFact{}, History: []HistoryFact{}, Folders: []EvidenceResult{}}
	if !inventory.ValidID(owner) {
		return EvidenceDocument{}, errors.New("invalid evidence owner")
	}
	if snapshot == nil {
		return doc, nil
	}
	if snapshot.ObservedAt.IsZero() {
		return EvidenceDocument{}, errors.New("missing folder observation time")
	}
	if err := snapshot.Evidence.Validate(owner, *snapshot); err != nil {
		return EvidenceDocument{}, err
	}
	if e := snapshot.Evidence.Canonical(); e != nil {
		doc.Scope, doc.Link = e.Scope, e.Link
		if doc.Scope != "unavailable" {
			doc.ScopeAt = evidenceTime(e.ObservedAt)
		}
		for _, f := range e.Facts {
			row := EvidenceFact{Key: typedKey(f.Key), ListedAt: evidenceTime(f.ListedAt), ObservedAt: evidenceTime(f.ObservedAt),
				Origin: e.Origin, Overrides: []EvidenceTime{}, NotRetained: []string{}, Category: f.Category, Archived: f.Archived,
				Muted: f.Muted, UnreadCount: f.UnreadCount, UnreadMark: f.UnreadMark, Mention: f.Mention, Conflicts: append([]string{}, f.Conflicts...)}
			for _, override := range f.Overrides {
				row.Overrides = append(row.Overrides, EvidenceTime{Field: override.Field, Source: "scan", At: evidenceTime(override.At)})
			}
			doc.Facts = append(doc.Facts, row)
		}
	}
	ids := map[int]bool{}
	for _, folder := range snapshot.Folders {
		// An ambiguous rule cannot be silently removed from a v2 observation.
		if folder.ID <= 0 || ids[folder.ID] {
			return EvidenceDocument{}, errors.New("v2 requires unique positive folder IDs")
		}
		ids[folder.ID] = true
		result := evaluateEvidenceFolder(doc, *snapshot, folder)
		if snapshot.Evidence != nil {
			reported := []string{}
			for _, member := range folder.Members {
				if !ValidPeerKey(member.Key) {
					return EvidenceDocument{}, errors.New("invalid retained member key")
				}
				reported = append(reported, typedKey(member.Key))
			}
			for _, key := range result.Members {
				if !slices.Contains(reported, key) {
					return EvidenceDocument{}, errors.New("C1 member differs from retained folder result")
				}
			}
			for _, key := range reported {
				if slices.Contains(result.Members, key) {
					continue
				}
				unknown := false
				for _, entry := range result.Unknown {
					unknown = unknown || entry.Key == key
				}
				if !unknown {
					return EvidenceDocument{}, errors.New("retained folder member contradicts C1 evidence")
				}
			}
		}
		doc.Folders = append(doc.Folders, result)
	}
	return doc, nil
}

func evaluateEvidenceFolder(doc EvidenceDocument, snapshot Snapshot, folder Folder) EvidenceResult {
	rule := decisionRule(folder)
	result := EvidenceResult{FolderID: folder.ID, RuleKnown: rule.Known, Members: []string{}, Unknown: []EvidenceUnknown{}, Reasons: []string{}}
	add := func(reason string) { result.Reasons = append(result.Reasons, reason) }
	if snapshot.Evidence != nil {
		result.RuleAt = evidenceTime(snapshot.Evidence.RuleAt)
	}
	if result.RuleAt == nil {
		add("missing_time")
	}
	if !rule.Known {
		add("rule_unknown")
	}
	if doc.Scope == "unavailable" {
		add("scope_unavailable")
	}
	if doc.Scope == "partial" && folder.Rules.Dynamic() {
		add("scope_partial")
	}
	for _, refs := range [][]RulePeer{folder.Rules.Pinned, folder.Rules.Include, folder.Rules.Exclude} {
		for _, ref := range refs {
			if !ValidPeerKey(ref.Key) {
				add("unmapped_reference")
			}
		}
	}
	facts := map[string]*EvidenceFact{}
	keys := []string{}
	for i := range doc.Facts {
		facts[doc.Facts[i].Key] = &doc.Facts[i]
		keys = append(keys, doc.Facts[i].Key)
	}
	keys = append(keys, rule.Pinned...)
	keys = append(keys, rule.Include...)
	keys = append(keys, rule.Exclude...)
	if snapshot.Evidence == nil {
		add("not_retained")
		for _, member := range folder.Members {
			if ValidPeerKey(member.Key) {
				keys = append(keys, typedKey(member.Key))
			}
		}
	}
	keys = uniqueStrings(keys)
	for _, key := range keys {
		d := Decide(rule, doc.Scope, key, facts[key])
		if snapshot.Evidence == nil {
			d.Reasons = uniqueStrings(append(d.Reasons, "not_retained"))
		}
		if slices.Contains(d.Reasons, "conflict") {
			add("conflict")
		}
		switch d.Outcome {
		case "member":
			result.Members = append(result.Members, key)
		case "unknown":
			result.Unknown = append(result.Unknown, EvidenceUnknown{Key: key, Reasons: d.Reasons})
			if slices.Contains(d.Reasons, "explicit_outside_scope") {
				add("unresolved_reference")
			} else {
				add("undecided")
			}
			if slices.Contains(d.Reasons, "missing_time") {
				add("missing_time")
			}
		}
	}
	result.Reasons = uniqueStrings(result.Reasons)
	result.Complete = len(result.Reasons) == 0
	return result
}

// EvidenceExplanation is an explicitly selected v2 explanation. Evidence stays
// schema-shaped; details add the decision and exact missing fields for every
// listed candidate and explicit reference, or just the requested typed key.
type EvidenceExplanation struct {
	Format      string           `json:"format"`
	Version     int              `json:"version"`
	OwnerUserID string           `json:"owner_user_id"`
	ObservedAt  string           `json:"observed_at"`
	FolderID    int              `json:"folder_id"`
	Rules       DecisionRule     `json:"rules"`
	Evidence    EvidenceDocument `json:"evidence"`
	Details     []EvidenceDetail `json:"details"`
}

type EvidenceDetail struct {
	Decision
	Listing        string        `json:"listing"`
	ReportedMember bool          `json:"reported_member"`
	NotRetained    []string      `json:"not_retained"`
	Fact           *EvidenceFact `json:"fact"`
}

func ExplainEvidence(owner string, snapshot Snapshot, folderID int, peer *inventory.Key) (EvidenceExplanation, error) {
	// Reuse the established selector checks without altering its v1 projection.
	old, err := Explain(snapshot, folderID, peer)
	if err != nil {
		return EvidenceExplanation{}, err
	}
	doc, err := ExportEvidence(owner, &snapshot)
	if err != nil {
		return EvidenceExplanation{}, err
	}
	folder := old.Folder
	rule := decisionRule(folder)
	keys := []string{}
	facts := map[string]*EvidenceFact{}
	for i := range doc.Facts {
		facts[doc.Facts[i].Key] = &doc.Facts[i]
		keys = append(keys, doc.Facts[i].Key)
	}
	keys = append(keys, rule.Pinned...)
	keys = append(keys, rule.Include...)
	keys = append(keys, rule.Exclude...)
	for _, m := range folder.Members {
		if ValidPeerKey(m.Key) {
			keys = append(keys, typedKey(m.Key))
		}
	}
	keys = uniqueStrings(keys)
	if peer != nil {
		keys = []string{typedKey(*peer)}
	}
	explanation := EvidenceExplanation{Format: "folder-explanation", Version: 2, OwnerUserID: owner,
		ObservedAt: snapshot.ObservedAt.UTC().Format(time.RFC3339Nano), FolderID: folderID, Rules: rule, Evidence: doc, Details: []EvidenceDetail{}}
	for _, key := range keys {
		fact := facts[key]
		detail := EvidenceDetail{Decision: Decide(rule, doc.Scope, key, fact), Fact: fact, Listing: "absent", NotRetained: []string{}}
		if doc.Scope == "partial" {
			detail.Listing = "unobserved"
		}
		if doc.Scope == "unavailable" {
			detail.Listing = "unavailable"
		}
		if fact != nil {
			detail.Listing = "present"
			detail.NotRetained = append([]string{}, fact.NotRetained...)
		}
		if snapshot.Evidence == nil {
			detail.Listing = "not_retained"
			detail.Reasons = uniqueStrings(append(detail.Reasons, "not_retained"))
			detail.NotRetained = []string{"archived", "category", "mention", "muted", "unread_count", "unread_mark"}
		}
		for _, member := range folder.Members {
			if typedKey(member.Key) == key {
				detail.ReportedMember = true
			}
		}
		explanation.Details = append(explanation.Details, detail)
	}
	return explanation, nil
}
