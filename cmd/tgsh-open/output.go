package main

import (
	"errors"
	"flag"
	"strings"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/outputview"
)

type outputFlags struct {
	outputview.Options
	flags       *flag.FlagSet
	legacyLimit bool
}

func bindOutputFlags(flags *flag.FlagSet, limit *int) *outputFlags {
	o := &outputFlags{flags: flags, legacyLimit: limit != nil}
	flags.StringVar(&o.Mode, "output", "", "count, keys or compact JSON (opt-in)")
	flags.IntVar(&o.SnippetChars, "snippet-chars", outputview.DefaultSnippetChars, "compact fragment length in Unicode code points")
	if limit == nil {
		flags.IntVar(&o.Limit, "limit", outputview.DefaultLimit, "maximum number of output rows")
	}
	return o
}

func (o *outputFlags) validate(limit int) error {
	var outputSet, limitSet, snippetSet bool
	o.flags.Visit(func(f *flag.Flag) {
		outputSet = outputSet || f.Name == "output"
		limitSet = limitSet || f.Name == "limit"
		snippetSet = snippetSet || f.Name == "snippet-chars"
	})
	if o.Mode == "" {
		if outputSet || snippetSet || (limitSet && !o.legacyLimit) {
			return errors.New("output options require --output count, keys or compact")
		}
		return nil
	}
	if o.legacyLimit {
		o.Limit = limit
	}
	if (o.Mode == "count" && limitSet) || (o.Mode != "compact" && snippetSet) {
		return errors.New("--limit applies to keys/compact; --snippet-chars applies to compact")
	}
	return o.Options.Validate()
}

// Select before parsing: parser and database errors can contain user input,
// paths, schema values or source text. Reduced-output failures are deliberately
// fixed, including malformed requests and writer failures. Default errors stay
// unchanged. This guard applies only to commands supporting --output.
func outputRequested(args []string) bool {
	start := 1
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "list", "search":
	case "archive":
		if len(args) < 2 || (args[1] != "search" && args[1] != "search-pdf") {
			return false
		}
		start = 2
	case "db":
		if len(args) < 2 || args[1] != "show" {
			return false
		}
		start = 2
	default:
		return false
	}
	parseFailed := false
	for i := start; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "-") {
			if !parseFailed {
				break // flag.Parse stops at the first positional argument.
			}
			continue
		}
		name := strings.TrimPrefix(arg, "-")
		name = strings.TrimPrefix(name, "-")
		if name == "output" || strings.HasPrefix(name, "output=") {
			return true
		}
		flagName, _, hasValue := strings.Cut(name, "=")
		switch flagName {
		case "db", "profile", "query", "channel", "dialog", "from", "to", "timezone", "kind", "limit", "snippet-chars", "title", "id":
			if !hasValue {
				i++ // A value resembling --output is still a value.
			}
		case "help", "h":
			return false
		default:
			parseFailed = true // Also redact an option after a malformed flag.
		}
	}
	return false
}

type inventoryOutputRow struct {
	inventory.Key
	Folder string               `json:"folder"`
	Title  *outputview.Fragment `json:"title,omitempty"`
}

func inventoryOutput(rows []inventory.LocatedDialog, opts outputview.Options, scope outputview.Scope, status string) outputview.Result[inventoryOutputRow] {
	r := outputview.New[inventoryOutputRow](opts, scope, status)
	for _, row := range rows {
		r.Add(opts, func() inventoryOutputRow {
			item := inventoryOutputRow{Key: row.Key, Folder: row.Folder}
			if opts.Mode == "compact" && row.Title != nil {
				text := outputview.Text(*row.Title, opts.SnippetChars)
				item.Title = &text
			}
			return item
		})
	}
	return r
}

func inventoryScope(s inventory.Summary, source string) (outputview.Scope, string) {
	status := "partial"
	if s.Complete {
		status = "complete"
	}
	return outputview.Scope{Kind: "inventory", OwnerUserID: s.OwnerUserID, Source: source,
		FinishedAt: s.FinishedAt, MainStatus: s.Main.Status, ArchiveStatus: s.Archive.Status}, status
}

// Persisted database summaries are JSON too. Check identifier and metadata
// shapes before returning them through a content-free projection, even if a
// local database was damaged or edited outside the importer.
func validateInventoryOutput(s inventory.Summary, owner string, rows []inventory.LocatedDialog) error {
	_, timeErr := time.Parse(time.RFC3339Nano, s.FinishedAt)
	validStatus := func(status string) bool { return status == inventory.Complete || status == inventory.Partial }
	if !inventory.ValidID(owner) || s.OwnerUserID != owner || timeErr != nil || !strings.HasSuffix(s.FinishedAt, "Z") || !validStatus(s.Main.Status) || !validStatus(s.Archive.Status) {
		return errors.New("invalid inventory output scope")
	}
	for _, row := range rows {
		if !inventory.ValidID(row.PeerID) || (row.PeerType != "user" && row.PeerType != "chat" && row.PeerType != "channel") || (row.Folder != "main" && row.Folder != "archive") {
			return errors.New("invalid inventory output key")
		}
	}
	return nil
}
