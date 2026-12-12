package archivefetch

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
	"github.com/tgsh-app/tgsh-open/internal/inventorydb"
)

const (
	folderOwner = 101
	daySeconds  = 86400
)

func TestFolderUpdateRepeatsAndTracksComposition(t *testing.T) {
	opts := newFolderTestOptions(t)
	a, b := folderTestChannel(725, "sample_a"), folderTestChannel(726, "sample_b")
	saveFolderTestSnapshot(t, opts, 1, true, a, b)
	before, err := os.ReadFile(opts.InventoryDB)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(opts.InventoryDB, 0400); err != nil {
		t.Fatal(err)
	}
	var calls []folderHistoryCall
	session := folderTestSession(t, folderPeers(a, b), func(req *tg.MessagesGetHistoryRequest) ([]tg.MessageClass, error) {
		if req.OffsetID != 0 {
			return nil, nil
		}
		call := historyCall(req)
		calls = append(calls, call)
		if call == (folderHistoryCall{726, 1}) {
			return []tg.MessageClass{folderTestPost(req, call)}, nil
		}
		return nil, nil
	})
	run := func() *FolderUpdateResult {
		t.Helper()
		result, err := updateFolder(t.Context(), opts, session, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := run()
	checkFolderStatuses(t, first, "updated", "updated")
	if !first.OwnerVerified || first.OwnerUserID != "101" || first.Account != opts.Account || first.Profile != opts.Profile ||
		!first.Complete() || first.Folder.ID != opts.FolderID || len(first.Folder.Members) != 2 || first.Change.Previous != nil {
		t.Fatalf("first report = %+v", first)
	}
	checkFolderCalls(t, calls, folderHistoryCall{725, 1}, folderHistoryCall{726, 1})
	opts.To = "2026-01-02"
	scope := opts.coverage(726, folderOwner)
	scope.From = scope.To
	seedEmptyFetch(t, opts.DB, scope)
	calls = nil
	next := run()
	checkFolderStatuses(t, next, "updated", "up_to_date")
	checkUpdateWindows(t, next.Results[0].Update, []string{opts.To}, []string{opts.To}, nil)
	checkUpdateWindows(t, next.Results[1].Update, nil, nil, nil)
	checkFolderCalls(t, calls, folderHistoryCall{725, 2})
	calls = nil
	checkFolderStatuses(t, run(), "up_to_date", "up_to_date")
	checkFolderCalls(t, calls)
	after, err := os.ReadFile(opts.InventoryDB)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("folder update changed inventory bytes: %v", err)
	}
	if err := os.Chmod(opts.InventoryDB, 0600); err != nil {
		t.Fatal(err)
	}
	group := folderinventory.Member{Key: inventory.Key{PeerType: "chat", PeerID: b.PeerID}, Kind: "group"}
	saveFolderTestSnapshot(t, opts, 2, false, a, group)
	partial := run()
	checkFolderStatuses(t, partial, "up_to_date", "unsupported")
	if partial.Complete() || len(partial.Change.Removed) != 0 || !partial.Change.Previous.Complete ||
		!slices.Equal(partial.Change.NewlyObserved, []inventory.Key{group.Key}) ||
		!slices.Equal(partial.Change.NotObserved, []inventory.Key{b.Key}) {
		t.Fatalf("partial change = %+v", partial.Change)
	}
	saveFolderTestSnapshot(t, opts, 3, true, a, group)
	complete := run()
	if !complete.Complete() || complete.Change.Previous.Complete || len(complete.Change.NotObserved) != 0 ||
		!slices.Equal(complete.Change.Removed, []inventory.Key{b.Key}) {
		t.Fatalf("complete change = %+v", complete.Change)
	}
	report, err := archivedb.Coverage(t.Context(), opts.DB, opts.coverage(726, folderOwner))
	if err != nil || len(report.Days) != 2 || report.Days[0].Status != "confirmed" || report.Days[1].Status != "confirmed" {
		t.Fatalf("omitted channel coverage = %+v, %v", report, err)
	}
	view, err := archivedb.Show(t.Context(), opts.DB, 726)
	if err != nil || len(view.Messages) != 1 || view.Messages[0].Text != "synthetic post" {
		t.Fatalf("omitted channel archive = %+v, %v", view, err)
	}
	latestInventory := opts.InventoryDB
	opts.InventoryDB = filepath.Join(t.TempDir(), "older-inventory.sqlite")
	saveFolderTestSnapshot(t, opts, 1, true, a, b)
	older := run()
	if !older.Change.OlderSnapshot || len(older.Change.NewlyObserved) != 0 || len(older.Change.Removed) != 0 {
		t.Fatalf("older snapshot change = %+v", older.Change)
	}
	opts.InventoryDB = latestInventory
	repeat := run()
	if repeat.Change.OlderSnapshot || !repeat.Change.Previous.ObservedAt.Equal(complete.Snapshot.ObservedAt) ||
		len(repeat.Change.Removed) != 0 {
		t.Fatalf("older snapshot changed the baseline: %+v", repeat.Change)
	}
	checkFolderCalls(t, calls)
}

func TestFolderUpdateLeavesOpenAndFutureDaysRemaining(t *testing.T) {
	const today, tomorrow = "2026-01-03", "2026-01-04"
	opts := newFolderTestOptions(t)
	opts.From, opts.To = today, tomorrow
	now := time.Date(2026, 1, 3, 12, 0, 0, 0, time.UTC)
	opts.clock = func() time.Time { return now }
	channel := folderTestChannel(725, "sample")
	saveFolderTestSnapshot(t, opts, 1, true, channel)
	var historyEnds []int
	session := folderTestSession(t, folderPeers(channel), func(req *tg.MessagesGetHistoryRequest) ([]tg.MessageClass, error) {
		historyEnds = append(historyEnds, req.OffsetDate)
		return nil, nil
	})
	result, err := updateFolder(t.Context(), opts, session, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	checkFolderStatuses(t, result, "incomplete")
	checkUpdateWindows(t, result.Results[0].Update, []string{today}, nil, []string{today, tomorrow})
	if result.Complete() || result.Results[0].Reason != "open_days" {
		t.Fatalf("folder report = %+v", result)
	}
	firstEnd := int(now.Unix()) + 1
	now = time.Date(2026, 1, 4, 0, 0, 0, 0, time.UTC)
	opts.To = today
	result, err = updateFolder(t.Context(), opts, session, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	checkFolderStatuses(t, result, "updated")
	checkUpdateWindows(t, result.Results[0].Update, []string{today}, []string{today}, nil)
	if !result.Complete() || !slices.Equal(historyEnds, []int{firstEnd, int(now.Unix())}) {
		t.Fatalf("folder report = %+v, history ends = %v", result, historyEnds)
	}
}

func TestFolderUpdateKeepsDayWithUnsupportedMediaRemaining(t *testing.T) {
	opts := newFolderTestOptions(t)
	a, b := folderTestChannel(725, "sample_a"), folderTestChannel(726, "sample_b")
	saveFolderTestSnapshot(t, opts, 1, true, a, b)
	for _, id := range []int64{725, 726} {
		seedEmptyFetch(t, opts.DB, opts.coverage(id, folderOwner))
	}
	opts.To = "2026-01-02"
	var calls []folderHistoryCall
	session := folderTestSession(t, folderPeers(a, b), func(req *tg.MessagesGetHistoryRequest) ([]tg.MessageClass, error) {
		if req.OffsetID != 0 {
			return nil, nil
		}
		call := historyCall(req)
		calls = append(calls, call)
		if call.Channel == 725 {
			msg := folderTestPost(req, call)
			msg.Media = &tg.MessageMediaContact{}
			return []tg.MessageClass{msg}, nil
		}
		return nil, nil
	})
	result, err := updateFolder(t.Context(), opts, session, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	checkFolderStatuses(t, result, "incomplete", "updated")
	if result.Complete() || !result.Snapshot.Complete || result.Results[0].Reason != "unavailable_attachments" ||
		result.Results[0].Error != "" {
		t.Fatalf("folder report = %+v", result)
	}
	day := []string{opts.To}
	checkUpdateWindows(t, result.Results[0].Update, day, nil, day)
	checkUpdateWindows(t, result.Results[1].Update, day, day, nil)
	checkFolderCalls(t, calls, folderHistoryCall{725, 2}, folderHistoryCall{726, 2})

	report, err := archivedb.Coverage(t.Context(), opts.DB, opts.coverage(725, folderOwner))
	if err != nil || len(report.Days) != 2 || report.Days[0].Status != "confirmed" || report.Days[1].Status != "need_check" ||
		len(report.Interrupted) != 0 || len(report.Unfinished) != 0 ||
		!slices.ContainsFunc(report.Observations, func(o archivedb.CoverageObservation) bool {
			return o.From == opts.To && o.Outcome == "saved"
		}) {
		t.Fatalf("coverage after incomplete folder update = %+v, %v", report, err)
	}
	view, err := archivedb.Show(t.Context(), opts.DB, 725)
	if err != nil || len(view.Messages) != 1 || view.Messages[0].Attachment == nil ||
		view.Messages[0].Attachment.Status != "unsupported" || view.Messages[0].Attachment.UnsupportedType != "messageMediaContact" {
		t.Fatalf("archive after incomplete folder update = %+v, %v", view, err)
	}
}

func TestFolderUpdateInterruptedAndResumed(t *testing.T) {
	opts := newFolderTestOptions(t)
	opts.To = "2026-01-02"
	a, b, c := folderTestChannel(725, "sample_a"), folderTestChannel(726, "sample_b"), folderTestChannel(727, "sample_c")
	saveFolderTestSnapshot(t, opts, 1, true, a, b, c)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	interrupt := true
	var calls []folderHistoryCall
	session := folderTestSession(t, folderPeers(a, b, c), func(req *tg.MessagesGetHistoryRequest) ([]tg.MessageClass, error) {
		if req.OffsetID != 0 {
			return nil, nil
		}
		call := historyCall(req)
		calls = append(calls, call)
		if interrupt && call == (folderHistoryCall{726, 2}) {
			cancel()
			return nil, context.Canceled
		}
		return []tg.MessageClass{folderTestPost(req, call)}, nil
	})
	result, err := updateFolder(ctx, opts, session, io.Discard)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("update error = %v", err)
	}
	checkFolderStatuses(t, result, "updated", "error", "skipped")
	if result.Results[1].Reason != "interrupted" {
		t.Fatalf("interrupted source = %+v", result.Results[1])
	}
	checkUpdateWindows(t, result.Results[1].Update, []string{opts.From, opts.To}, []string{opts.From}, []string{opts.To})
	checkFolderCalls(t, calls, folderHistoryCall{725, 1}, folderHistoryCall{725, 2},
		folderHistoryCall{726, 1}, folderHistoryCall{726, 2})
	for channel, count := range map[int64]int{725: 2, 726: 1} {
		view, err := archivedb.Show(t.Context(), opts.DB, channel)
		if err != nil || len(view.Messages) != count {
			t.Fatalf("archive channel %d after interruption = %+v, %v", channel, view, err)
		}
	}
	coverage, err := archivedb.Coverage(t.Context(), opts.DB, opts.coverage(726, folderOwner))
	if err != nil || len(coverage.Interrupted) != 1 || coverage.Interrupted[0].Outcome != "cancelled" {
		t.Fatalf("coverage after cancellation = %+v, %v", coverage, err)
	}
	interrupt = false
	calls = nil
	result, err = updateFolder(t.Context(), opts, session, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	checkFolderStatuses(t, result, "up_to_date", "updated", "updated")
	checkFolderCalls(t, calls, folderHistoryCall{726, 2}, folderHistoryCall{727, 1}, folderHistoryCall{727, 2})
}

func TestFolderUpdateMixedFailureAndStaleUsername(t *testing.T) {
	opts := newFolderTestOptions(t)
	a, b := folderTestChannel(725, "sample_stale"), folderTestChannel(726, "sample_broken")
	c, d := folderTestChannel(727, "sample_ok"), folderTestChannel(728, "sample_wrong_type")
	withoutName := folderTestChannel(729, "unused")
	withoutName.Username = nil
	group := folderinventory.Member{Key: inventory.Key{PeerType: "chat", PeerID: "725"}, Kind: "group"}
	saveFolderTestSnapshot(t, opts, 1, true, a, b, group, c, d, withoutName)
	peers := folderPeers(a, b, c, d)
	peers[*a.Username] = &tg.PeerChannel{ChannelID: 999}
	peers[*d.Username] = &tg.PeerUser{UserID: 728}
	rpcErr := errors.New("synthetic history error")
	var calls []folderHistoryCall
	session := folderTestSession(t, peers, func(req *tg.MessagesGetHistoryRequest) ([]tg.MessageClass, error) {
		call := historyCall(req)
		calls = append(calls, call)
		if call.Channel == 726 {
			return nil, rpcErr
		}
		return nil, nil
	})
	result, err := updateFolder(t.Context(), opts, session, io.Discard)
	if !errors.Is(err, rpcErr) {
		t.Fatalf("update error = %v", err)
	}
	checkFolderStatuses(t, result, "error", "error", "unsupported", "updated", "error", "unsupported")
	wantReasons := []string{"identity_mismatch", "update_failed", "unsupported_source_type", "", "resolution_failed", "no_saved_public_username"}
	wantAvailability := []string{"unverified", "verified_public", "unverified", "verified_public", "unverified", "unverified"}
	for i, source := range result.Results {
		if source.Reason != wantReasons[i] || source.Availability != wantAvailability[i] {
			t.Fatalf("source %d = %+v", i, source)
		}
	}
	checkUpdateWindows(t, result.Results[1].Update, []string{opts.From}, nil, []string{opts.From})
	checkFolderCalls(t, calls, folderHistoryCall{726, 1}, folderHistoryCall{727, 1})
}

func TestFolderUpdateRejectsWrongOwnerAndSharedDatabase(t *testing.T) {
	opts := newFolderTestOptions(t)
	saveFolderTestSnapshot(t, opts, 1, true, folderTestChannel(725, "sample_a"))
	wrongOwner := func(options Options, _ io.Writer) runSession {
		if options.ExpectedOwner != "101" {
			t.Fatalf("expected owner sent to session = %q", options.ExpectedOwner)
		}
		return func(ctx context.Context, read func(context.Context, *tg.Client, int64) error) error {
			return read(ctx, nil, 102)
		}
	}
	result, err := updateFolder(t.Context(), opts, wrongOwner, io.Discard)
	if !errors.Is(err, gotdconfig.ErrOwnerMismatch) || result == nil || result.OwnerVerified || result.Change != nil {
		t.Fatalf("owner mismatch = %+v, %v", result, err)
	}
	checkFolderStatuses(t, result, "skipped")
	if _, err := os.Stat(opts.DB); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("owner mismatch archive stat = %v", err)
	}
	noSession := func(Options, io.Writer) runSession {
		t.Fatal("invalid options reached the session")
		return nil
	}
	opts.ExpectedOwner = "102"
	if result, err := updateFolder(t.Context(), opts, noSession, io.Discard); err == nil || result == nil || result.OwnerVerified {
		t.Fatalf("--expect-owner conflict = %+v, %v", result, err)
	}
	opts.ExpectedOwner = ""
	if err := os.Link(opts.InventoryDB, opts.DB); err != nil {
		t.Fatal(err)
	}
	if result, err := updateFolder(t.Context(), opts, noSession, io.Discard); err == nil || result != nil {
		t.Fatalf("shared file = %+v, %v", result, err)
	}
}

func TestFolderUpdateStopsOnFloodBudget(t *testing.T) {
	opts := newFolderTestOptions(t)
	a, b := folderTestChannel(725, "sample_a"), folderTestChannel(726, "sample_b")
	saveFolderTestSnapshot(t, opts, 1, true, a, b)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	// The folder must also stop if the wait is returned while resolving a username.
	session := func(_ Options, diagnostics io.Writer) runSession {
		api := tg.NewClient(floodWait(diagnostics, floodMargin).Handle(telegram.InvokeFunc(
			func(_ context.Context, in bin.Encoder, _ bin.Decoder) error {
				req, ok := in.(*tg.ContactsResolveUsernameRequest)
				if !ok || req.Username != *a.Username {
					t.Fatalf("unexpected RPC after flood wait: %T, %+v", in, in)
				}
				return tgerr.New(420, "FLOOD_WAIT_60")
			},
		)))
		return func(ctx context.Context, read func(context.Context, *tg.Client, int64) error) error {
			return read(ctx, api, folderOwner)
		}
	}
	result, err := updateFolder(ctx, opts, session, io.Discard)
	var stopped floodWaitStopped
	if !errors.As(err, &stopped) || ctx.Err() != nil {
		t.Fatalf("flood wait error = %v, context error = %v", err, ctx.Err())
	}
	checkFolderStatuses(t, result, "error", "skipped")
	if result.Results[0].Reason != "flood_wait" {
		t.Fatalf("flooded source = %+v", result.Results[0])
	}
}

func newFolderTestOptions(t *testing.T) FolderOptions {
	dir := t.TempDir()
	return FolderOptions{
		Options: Options{DB: filepath.Join(dir, "archive.sqlite"), Account: "sample",
			From: "2026-01-01", To: "2026-01-01", Timezone: "UTC"},
		InventoryDB: filepath.Join(dir, "inventory.sqlite"), Profile: "test-profile", FolderID: 4,
	}
}

func saveFolderTestSnapshot(t *testing.T, opts FolderOptions, minute int, complete bool, members ...folderinventory.Member) {
	t.Helper()
	folder := folderinventory.Folder{ID: opts.FolderID, Title: "Test folder", Kind: "ordinary", Status: inventory.Complete, Members: members}
	if !complete {
		folder.Status, folder.Reasons = inventory.Partial, []string{"incomplete_dialog_scan"}
	}
	snapshot := folderinventory.Snapshot{
		ObservedAt: time.Date(2026, 1, 3, 0, minute, 0, 0, time.UTC), Complete: complete,
		Folders: []folderinventory.Folder{folder},
	}
	if _, err := inventorydb.SaveFolders(t.Context(), opts.InventoryDB, opts.Profile, strconv.Itoa(folderOwner), snapshot); err != nil {
		t.Fatal(err)
	}
}

func folderTestChannel(id int64, username string) folderinventory.Member {
	return folderinventory.Member{
		Key:  inventory.Key{PeerType: "channel", PeerID: strconv.FormatInt(id, 10)},
		Kind: "broadcast", Username: &username, Evidence: "include",
	}
}

func folderPeers(members ...folderinventory.Member) map[string]tg.PeerClass {
	peers := make(map[string]tg.PeerClass, len(members))
	for _, member := range members {
		id, _ := strconv.ParseInt(member.PeerID, 10, 64)
		peers[*member.Username] = &tg.PeerChannel{ChannelID: id}
	}
	return peers
}

func folderTestSession(t *testing.T, peers map[string]tg.PeerClass,
	history func(*tg.MessagesGetHistoryRequest) ([]tg.MessageClass, error)) func(Options, io.Writer) runSession {
	return func(opts Options, _ io.Writer) runSession {
		t.Helper()
		if opts.ExpectedOwner != "101" {
			t.Fatalf("expected owner sent to session = %q", opts.ExpectedOwner)
		}
		api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
			switch req := in.(type) {
			case *tg.ContactsResolveUsernameRequest:
				peer, found := peers[req.Username]
				if !found {
					t.Fatalf("unexpected username %q", req.Username)
				}
				result := tg.ContactsResolvedPeer{Peer: peer}
				if channel, ok := peer.(*tg.PeerChannel); ok {
					result.Chats = []tg.ChatClass{&tg.Channel{
						ID: channel.ChannelID, Username: req.Username, Broadcast: true, AccessHash: 1,
					}}
				}
				*out.(*tg.ContactsResolvedPeer) = result
			case *tg.MessagesGetHistoryRequest:
				rows, err := history(req)
				if err != nil {
					return err
				}
				out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{Messages: rows}
			default:
				t.Fatalf("unexpected RPC %T", req)
			}
			return nil
		}))
		return func(ctx context.Context, read func(context.Context, *tg.Client, int64) error) error {
			return read(ctx, api, folderOwner)
		}
	}
}

type folderHistoryCall struct {
	Channel int64
	Day     int
}

func historyCall(req *tg.MessagesGetHistoryRequest) folderHistoryCall {
	return folderHistoryCall{req.Peer.(*tg.InputPeerChannel).ChannelID, (req.OffsetDate - sampleDayStart) / daySeconds}
}

func folderTestPost(req *tg.MessagesGetHistoryRequest, call folderHistoryCall) *tg.Message {
	return &tg.Message{ID: call.Day, Date: req.OffsetDate - 1, Message: "synthetic post",
		PeerID: &tg.PeerChannel{ChannelID: call.Channel}}
}

func checkFolderCalls(t *testing.T, got []folderHistoryCall, want ...folderHistoryCall) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("history calls = %v, want %v", got, want)
	}
}

func checkFolderStatuses(t *testing.T, result *FolderUpdateResult, want ...string) {
	t.Helper()
	if result == nil || len(result.Results) != len(want) {
		t.Fatalf("folder result = %+v, want statuses %v", result, want)
	}
	for i, source := range result.Results {
		if source.Status != want[i] {
			t.Fatalf("result %d = %+v, want %s", i, source, want[i])
		}
	}
}
