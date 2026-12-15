package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/inventorydb"
)

func runDBOverview(ctx context.Context, args []string, out io.Writer) (int, error) {
	flags := flag.NewFlagSet("db overview", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("db", "", "local SQLite file")
	profile := flags.String("profile", "", "local profile label")
	mode := flags.String("output", "text", "text, count, compact or full")
	formatVersion := bindEvidenceFormatVersion(flags)
	var asOf string
	flags.Func("as-of", "inclusive RFC 3339 UTC cutoff ending in Z", func(value string) error {
		if asOf != "" || value == "" {
			return errors.New("--as-of requires exactly one non-empty timestamp")
		}
		asOf = value
		return nil
	})
	options := inventorydb.OverviewOptions{Limit: 20}
	flags.IntVar(&options.Limit, "limit", 20, "maximum dialog and folder detail rows (0..1000)")
	flags.StringVar(&options.Kind, "kind", "", "observed subtype, unknown or unavailable")
	flags.IntVar(&options.Folder, "folder", 0, "positive custom folder ID; members and unresolved keys")
	flags.StringVar(&options.Placement, "placement", "", "main, archive, conflict or unknown")
	flags.StringVar(&options.Problem, "problem", "", "problem group; see help")
	var peer inventory.Key
	flags.StringVar(&peer.PeerType, "peer-type", "", "user, chat or channel")
	flags.StringVar(&peer.PeerID, "peer-id", "", "exact positive decimal peer ID")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeHelp(out, flags.Name())
		}
		return finish(withHelp(flags.Name(), err))
	}
	if flags.NArg() != 0 {
		return finish(errors.New("db overview accepts flags only"))
	}
	var fullConflict, folderSet, limitSet, peerTypeSet, peerIDSet, versionSet bool
	flags.Visit(func(f *flag.Flag) {
		versionSet = versionSet || f.Name == "format-version"
		folderSet = folderSet || f.Name == "folder"
		limitSet = limitSet || f.Name == "limit"
		peerTypeSet = peerTypeSet || f.Name == "peer-type"
		peerIDSet = peerIDSet || f.Name == "peer-id"
		fullConflict = fullConflict || (f.Name != "db" && f.Name != "profile" && f.Name != "as-of" && f.Name != "output" && f.Name != "format-version")
	})
	if peerTypeSet || peerIDSet {
		options.Peer = &peer
	}
	if *mode != "text" && *mode != "count" && *mode != "compact" && *mode != "full" {
		return finish(errors.New("--output must be text, count, compact or full"))
	}
	if versionSet && *mode != "full" {
		return finish(errors.New("--format-version requires --output full"))
	}
	if (*mode == "full" && fullConflict) || (*mode == "count" && limitSet) {
		return finish(errors.New("full output forbids filters and --limit; count output forbids --limit"))
	}
	if folderSet && options.Folder <= 0 {
		return finish(errors.New("--folder must be a positive numeric ID"))
	}
	if err := options.Validate(); err != nil {
		return finish(err)
	}
	if *formatVersion == 2 {
		view, err := inventorydb.ReadOverviewV2(ctx, *path, *profile, asOf)
		if err != nil {
			return finish(err)
		}
		return finish(inventory.WriteJSON(out, view))
	}
	view, err := inventorydb.ReadOverview(ctx, *path, *profile, asOf)
	if err != nil {
		return finish(err)
	}
	if *mode == "full" {
		return finish(inventory.WriteJSON(out, view))
	}
	if *mode == "count" {
		options.Limit = 0
	}
	summary, err := inventorydb.SummarizeOverview(view, options)
	if err != nil {
		return finish(err)
	}
	if *mode != "text" {
		return finish(inventory.WriteJSON(out, summary))
	}
	return finish(writeOverviewText(out, summary))
}

func writeOverviewText(out io.Writer, s inventorydb.OverviewSummary) error {
	var b bytes.Buffer
	count := func(value *int) string {
		if value == nil {
			return "unknown"
		}
		return fmt.Sprint(*value)
	}
	fmt.Fprintf(&b, "Account %s; as of %s; generated %s\n", s.OwnerUserID, s.AsOf, s.GeneratedAt)
	if s.Inventory == nil {
		fmt.Fprintln(&b, "Inventory: unavailable")
	} else {
		i := s.Inventory
		fmt.Fprintf(&b, "Inventory: selected %s (complete=%t, keys_available=%t); last attempt %s (complete=%t)\n",
			i.Selected.FinishedAt, i.Selected.Complete, i.KeysAvailable, i.LastAttempt.FinishedAt, i.LastAttempt.Complete)
		if i.LastComplete == nil {
			fmt.Fprintln(&b, "Last complete: unavailable; missing keys remain unknown")
		} else {
			fmt.Fprintf(&b, "Last complete: %s\n", i.LastComplete.FinishedAt)
		}
		for _, list := range []struct {
			name string
			scan inventorydb.InventoryAtScan
		}{{"Main", i.Selected.Placement.Main}, {"Archive", i.Selected.Placement.Archive}} {
			reason := ""
			if list.scan.Reason != nil {
				reason = "/" + *list.scan.Reason
			}
			fmt.Fprintf(&b, "%s scan: %s%s\n", list.name, list.scan.Status, reason)
		}
	}
	c := s.Counts
	fmt.Fprintf(&b, "Selected inventory keys: %s; main %s; archive %s; conflicts %s\n", count(c.InventoryUnique), count(c.Main), count(c.Archive), count(c.Conflicts))
	if s.Folders == nil {
		fmt.Fprintln(&b, "Folders: unavailable")
	} else {
		fmt.Fprintf(&b, "Folders: observed %s (complete=%t); mapped %d; unmapped %d; unique members %s; overlapping keys %s\n",
			s.Folders.ObservedAt, s.Folders.Complete, s.Folders.Count, s.Folders.UnmappedCount, count(c.FolderUnique), count(c.Overlapping))
	}
	fmt.Fprintf(&b, "Outside folders: %s; unclassifiable: %s. Outside explicit inclusions: %s; unclassifiable: %s\n",
		count(c.OutsideFolders), count(c.UnknownFolders), count(c.OutsideExplicit), count(c.UnknownExplicit))
	if c.Kinds == nil {
		fmt.Fprintln(&b, "Kinds: unavailable")
	} else {
		fmt.Fprintf(&b, "Kinds: dm=%d bot=%d group=%d broadcast=%d supergroup=%d unknown=%d; no evidence=%s\n",
			c.Kinds["dm"], c.Kinds["bot"], c.Kinds["group"], c.Kinds["broadcast"], c.Kinds["supergroup"], c.Kinds["unknown"], count(c.KindUnavailable))
	}
	fmt.Fprintf(&b, "Scope: %s\n", s.Scope)
	fmt.Fprintf(&b, "Filters: kind=%q folder=%d placement=%q problem=%q", s.Filters.Kind, s.Filters.Folder, s.Filters.Placement, s.Filters.Problem)
	if s.Filters.Peer != nil {
		fmt.Fprintf(&b, " peer=%s:%s", s.Filters.Peer.PeerType, s.Filters.Peer.PeerID)
	}
	fmt.Fprintf(&b, "; details %d/%d; folders %d/%d; truncated=%t; limit=%d\n", s.Returned, s.Matched, len(s.FolderCounts), s.FolderMatched, s.Truncated, s.Filters.Limit)
	for _, f := range s.FolderCounts {
		fmt.Fprintf(&b, "Folder %d (position %d): %s; members %d; unresolved %d; reasons %s\n", f.FolderID, f.Position, f.Status, f.Members, f.Unresolved, strings.Join(f.Reasons, ","))
	}
	for _, d := range s.Details {
		kind := "unavailable"
		if d.Kind != nil {
			kind = *d.Kind
		}
		fmt.Fprintf(&b, "%s:%s inventory=%s lists=%v kind=%s folders=%v unresolved_folders=%v outside_folders=%s outside_explicit=%s problems=%v\n",
			d.Key.PeerType, d.Key.PeerID, d.Inventory, d.Lists, kind, d.FolderIDs, d.UnresolvedFolderIDs, d.OutsideFolders, d.OutsideExplicit, d.Problems)
	}
	fmt.Fprintln(&b, "Inspect a key: add --peer-type TYPE --peer-id ID; inspect a folder: add --folder ID.")
	fmt.Fprintln(&b, "Reconciliation file: use --output full without filters or --limit. Observations may have different times.")
	_, err := out.Write(b.Bytes())
	return err
}
