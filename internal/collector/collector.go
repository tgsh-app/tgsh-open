// Package collector collects an observation via an existing gotd/cli session.
package collector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"

	"github.com/gotd/td/telegram/message/peer"
	"github.com/gotd/td/telegram/query/dialogs"
	"github.com/gotd/td/tg"
)

type Options struct {
	Account       string
	Config        string
	Proxy         string
	ExpectedOwner string
	Limit         int
}

func Collect(ctx context.Context, opts Options, diagnostics io.Writer) (*inventory.Observation, error) {
	if err := gotdconfig.ValidateExpectedOwner(opts.ExpectedOwner); err != nil {
		return nil, SafeError(err, ArgumentsFailure)
	}
	if opts.Limit < 0 {
		return nil, SafeError(errors.New("invalid limit"), ArgumentsFailure)
	}
	client, err := gotdconfig.NewClient(ctx, opts.Config, opts.Account, opts.Proxy)
	if err != nil {
		return nil, SafeError(err, StartupFailure)
	}
	return observe(ctx, client, opts, diagnostics)
}

type connection interface {
	Run(context.Context, func(context.Context) error) error
	Self(context.Context) (*tg.User, error)
	API() *tg.Client
}

func observe(ctx context.Context, client connection, opts Options, diagnostics io.Writer) (*inventory.Observation, error) {
	var observation *inventory.Observation
	err := client.Run(ctx, func(ctx context.Context) error {
		started := time.Now().UTC()
		owner, err := gotdconfig.ConfirmOwner(ctx, client, opts.ExpectedOwner)
		if err != nil {
			return SafeError(err, IdentityFailure)
		}

		main := readFolder(ctx, client.API(), 0, opts.Limit)
		archive := readFolder(ctx, client.API(), 1, opts.Limit)
		if markPlacementConflicts(&main, &archive) {
			fmt.Fprintln(diagnostics, "inconsistent: a dialog key appears in both folders; collect again to confirm placement.")
		}
		finished := time.Now().UTC()
		if finished.Before(started) {
			return SafeError(errors.New("clock changed"), ClockFailure)
		}
		observation = &inventory.Observation{
			Format: "inventory", Source: "gotd", Version: "1",
			OwnerUserID: owner, StartedAt: started.Format(time.RFC3339Nano),
			FinishedAt: finished.Format(time.RFC3339Nano),
			Folders:    inventory.Folders{Main: main.folder, Archive: archive.folder},
		}
		for _, result := range []struct {
			name string
			folderResult
		}{{"main", main}, {"archive", archive}} {
			if result.folder.Status == inventory.Partial {
				writeFolderDiagnostic(diagnostics, result.name, result.folderResult)
			}
		}
		return nil
	})
	if observation != nil {
		if err != nil {
			fmt.Fprintf(diagnostics, "connection ended after observation: %s\n", SafeError(err, ConnectionFailure))
		}
		return observation, nil
	}
	if err != nil {
		return nil, SafeError(err, ConnectionFailure)
	}
	if ctx.Err() != nil {
		return nil, SafeError(ctx.Err(), ConnectionFailure)
	}
	return nil, SafeError(io.ErrUnexpectedEOF, ConnectionFailure)
}

type folderResult struct {
	folder inventory.Folder
	err    error
	seen   map[inventory.Key]struct{}
}

func readFolder(ctx context.Context, api *tg.Client, folderID, limit int) folderResult {
	return readFolderWithFacts(ctx, api, folderID, limit, nil)
}

func readFolderWithFacts(ctx context.Context, api *tg.Client, folderID, limit int,
	observe func(dialogs.Elem, inventory.Dialog, *bool, time.Time),
) folderResult {
	result := folderResult{folder: inventory.Folder{
		Status: inventory.Partial, Reason: inventory.NotStarted, Count: "0", Dialogs: []inventory.Dialog{},
	}}
	if ctx.Err() != nil {
		return result
	}

	result.seen = make(map[inventory.Key]struct{})
	inconsistent, limited := false, false
	add := func(elem dialogs.Elem, forbidden map[inventory.Key]tg.ChatClass, pinned bool) (overflow bool) {
		if _, isFolder := elem.Dialog.(*tg.DialogFolder); isFolder {
			return false
		}
		if community, isCommunity := elem.Dialog.(*tg.DialogCommunity); observe != nil && isCommunity {
			// Communities are explicit-only. This layer has no community InputPeer,
			// and a community ID cannot be compared to a channel ID.
			key := dialogKey("community", community.CommunityID)
			if _, duplicate := result.seen[key]; duplicate || !inventory.ValidID(key.PeerID) || community.Pinned != pinned {
				inconsistent = true
			}
			result.seen[key] = struct{}{}
			return false
		}
		observedAt := time.Now().UTC()
		row, valid := mapDialog(elem, forbidden, observedAt)
		if !valid {
			inconsistent = true
			return false
		}
		dialog := elem.Dialog.(*tg.Dialog)
		var archived *bool
		if id, present := dialog.GetFolderID(); present && id != folderID {
			inconsistent = true
		} else if observe != nil {
			// Both RPCs scope the response to an explicit physical folder.
			archived = new(folderID == 1)
		}
		if dialog.Pinned != pinned {
			inconsistent = true
		}
		if observe != nil {
			observe(elem, row, archived, observedAt)
		}
		if _, duplicate := result.seen[row.Key]; duplicate {
			inconsistent = true
			return false
		}
		// Placement checks also use keys observed beyond the output limit.
		result.seen[row.Key] = struct{}{}
		if limit > 0 && len(result.folder.Dialogs) == limit {
			limited = true
			return true
		}
		result.folder.Dialogs = append(result.folder.Dialogs, row)
		return false
	}

	pinned, err := api.MessagesGetPinnedDialogs(ctx, folderID)
	if err != nil {
		result.err = fmt.Errorf("messages.getPinnedDialogs: %w", err)
	} else {
		entities := peer.EntitiesFromResult(pinned)
		forbidden := forbiddenChats(pinned.MapChats())
		for _, dialog := range pinned.Dialogs {
			add(dialogs.Elem{Dialog: dialog, Entities: entities}, forbidden, true)
		}
	}

	query := &folderQuery{api: api, folderID: folderID}
	iter := dialogs.NewIterator(query, 100)
	yielded := 0
	for ctx.Err() == nil && iter.Next(ctx) {
		yielded++
		if add(iter.Value(), query.forbidden, false) {
			break
		}
	}
	if err := iter.Err(); err != nil {
		result.err = errors.Join(result.err, fmt.Errorf("messages.getDialogs: %w", err))
	}
	if err := ctx.Err(); err != nil && !errors.Is(result.err, err) {
		result.err = errors.Join(result.err, err)
	}
	result.folder.Count = json.Number(strconv.Itoa(len(result.folder.Dialogs)))
	switch {
	case result.err != nil:
		result.folder.Reason = inventory.ReadError
	case limited:
		result.folder.Reason = inventory.Limit
	case inconsistent || query.emptySliceCount > len(result.seen) || yielded != query.received:
		// gotd can silently discard a page if the offset stops advancing.
		result.folder.Reason = inventory.Inconsistent
	default:
		result.folder.Status = inventory.Complete
		result.folder.Reason = ""
	}
	return result
}

type folderQuery struct {
	api             *tg.Client
	folderID        int
	received        int
	emptySliceCount int
	forbidden       map[inventory.Key]tg.ChatClass
}

func (q *folderQuery) Query(ctx context.Context, req dialogs.Request) (tg.MessagesDialogsClass, error) {
	r := &tg.MessagesGetDialogsRequest{
		OffsetDate: req.OffsetDate, OffsetID: req.OffsetID, OffsetPeer: req.OffsetPeer, Limit: req.Limit,
	}
	r.SetFolderID(q.folderID) // Folder 0 must be present on the wire.
	r.SetExcludePinned(true)
	page, err := q.api.MessagesGetDialogs(ctx, r)
	if err != nil {
		return nil, err
	}
	if data, ok := page.(interface {
		MapDialogs() tg.DialogClassArray
		MapChats() tg.ChatClassArray
	}); ok {
		q.received += len(data.MapDialogs())
		q.forbidden = forbiddenChats(data.MapChats())
	}
	if slice, ok := page.(*tg.MessagesDialogsSlice); ok && len(slice.Dialogs) == 0 {
		// Count can include pins even with exclude_pinned set. Compare it with the folder's unique keys.
		q.emptySliceCount = slice.Count
	}
	return page, nil
}

func markPlacementConflicts(main, archive *folderResult) bool {
	for key := range archive.seen {
		if _, exists := main.seen[key]; !exists {
			continue
		}
		for _, folder := range []*inventory.Folder{&main.folder, &archive.folder} {
			if folder.Status == inventory.Complete {
				folder.Status, folder.Reason = inventory.Partial, inventory.Inconsistent
			}
		}
		return true
	}
	return false
}
