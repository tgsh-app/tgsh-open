// Package outputview defines the opt-in, deterministic JSON output contract.
package outputview

import (
	"errors"
	"unicode"
)

const (
	DefaultLimit        = 50
	MaxLimit            = 500
	DefaultSnippetChars = 80
	MaxSnippetChars     = 1000
)

type Options struct {
	Mode         string
	Limit        int
	SnippetChars int
}

func (o Options) Validate() error {
	if o.Mode != "count" && o.Mode != "keys" && o.Mode != "compact" {
		return errors.New("--output must be count, keys or compact")
	}
	if o.Limit < 1 || o.Limit > MaxLimit {
		return errors.New("--limit must be between 1 and 500")
	}
	if o.SnippetChars < 1 || o.SnippetChars > MaxSnippetChars {
		return errors.New("--snippet-chars must be between 1 and 1000")
	}
	return nil
}

// Scope contains no paths, profile labels, account labels or search terms.
type Scope struct {
	Kind                  string `json:"kind"`
	OwnerUserID           string `json:"owner_user_id,omitempty"`
	Source                string `json:"source,omitempty"`
	FinishedAt            string `json:"finished_at,omitempty"`
	MainStatus            string `json:"main_status,omitempty"`
	ArchiveStatus         string `json:"archive_status,omitempty"`
	ChannelID             int64  `json:"channel_id,omitempty"`
	DialogID              string `json:"dialog_id,omitempty"`
	IndexStatus           string `json:"index_status,omitempty"`
	LatestAttemptComplete *bool  `json:"latest_attempt_complete,omitempty"`
}

type Result[T any] struct {
	Format       string `json:"format"`
	Version      int    `json:"version"`
	Mode         string `json:"mode"`
	Scope        Scope  `json:"scope"`
	SourceStatus string `json:"source_status"`
	Total        int    `json:"total"`
	Returned     int    `json:"returned"`
	HasMore      bool   `json:"has_more"`
	Items        []T    `json:"items"`
}

func New[T any](o Options, scope Scope, status string) Result[T] {
	return Result[T]{Format: "tgsh-open.output", Version: 1, Mode: o.Mode,
		Scope: scope, SourceStatus: status, Items: []T{}}
}

// Add counts every hit but constructs only the requested page. Count mode
// never calls project, so it cannot accidentally include content in a row.
func (r *Result[T]) Add(o Options, project func() T) {
	r.Total++
	if o.Mode != "count" && len(r.Items) < o.Limit {
		r.Items = append(r.Items, project())
		r.Returned++
	}
	r.HasMore = o.Mode != "count" && r.Total > r.Returned
}

type Fragment struct {
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
}

// Text collapses whitespace to one space and limits Unicode code points,
// including any ellipsis. It is not a grapheme or terminal-width limit.
func Text(s string, limit int) Fragment {
	// Retain at most limit+1 runes, even for a very large input field.
	runes := make([]rune, 0, limit+1)
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			space = len(runes) > 0
			continue
		}
		if space {
			runes = append(runes, ' ')
			space = false
		}
		if len(runes) <= limit {
			runes = append(runes, r)
		}
		if len(runes) > limit {
			return Fragment{Text: string(runes[:limit-1]) + "…", Truncated: true}
		}
	}
	return Fragment{Text: string(runes)}
}
