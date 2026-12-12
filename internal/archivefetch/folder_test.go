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

func TestFolderPlanUsesSavedOwnerAccountAndChannelCoverage(t *testing.T) {
	opts := newFolderTestOptions(t)
	opts.Plan, opts.To = true, "2026-01-04"
	opts.Timezone = "Asia/Novosibirsk"
	opts.clock = func() time.Time { return time.Date(2026, 1, 3, 16, 59, 0, 0, time.UTC) }
	channel := folderTestChannel(725, "sample_a")
	group := folderinventory.Member{Key: inventory.Key{PeerType: "chat", PeerID: channel.PeerID}, Kind: "group"}
	saveFolderTestSnapshot(t, opts, 1, true, channel, group)
	run := func(opts FolderOptions) *FolderUpdateResult {
		t.Helper()
		result, err := updateFolder(t.Context(), opts, func(Options, io.Writer) runSession {
			t.Fatal("offline plan reached the session factory")
			return nil
		}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if result.Mode != "plan" || result.OwnerVerified || result.Change != nil || result.Results[0].Update != nil {
			t.Fatalf("plan report = %+v", result)
		}
		return result
	}
	empty := run(opts)
	checkFolderStatuses(t, empty, "planned", "planned")
	checkFolderDays(t, empty.Results[0], "pending", "pending", "current_day", "future_day")
	checkFolderDays(t, empty.Results[1], "pending", "pending", "current_day", "future_day")
	if empty.Summary.Status != "partial" || empty.Summary.RemainingDays != 8 || !empty.Summary.SnapshotComplete ||
		empty.Summary.SupportedSources != 2 || empty.Summary.UnsupportedSources != 0 ||
		empty.Summary.CurrentDays != 2 || empty.Summary.FutureDays != 2 {
		t.Fatalf("empty plan summary = %+v", empty.Summary)
	}
	if _, err := os.Stat(opts.DB); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("plan touched missing archive: %v", err)
	}

	second := opts
	second.Profile, second.ExpectedOwner = "other-profile", "102"
	snapshot := folderinventory.Snapshot{ObservedAt: empty.Snapshot.ObservedAt.Add(time.Minute), Complete: false,
		Folders: []folderinventory.Folder{empty.Folder}}
	if _, err := inventorydb.SaveFolders(t.Context(), second.InventoryDB, second.Profile, second.ExpectedOwner, snapshot); err != nil {
		t.Fatal(err)
	}
	scope := opts.coverage(725, folderOwner)
	scope.To = scope.From
	seedEmptyFetch(t, opts.DB, scope)
	scope.From, scope.To = "2026-01-02", "2026-01-02"
	scope.Account = "other-account"
	seedEmptyFetch(t, opts.DB, scope)
	scope.Account, scope.OwnerID = opts.Account, 102
	seedEmptyFetch(t, opts.DB, scope)
	for _, path := range []string{opts.DB, opts.InventoryDB} {
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Errorf("plan changed database bytes: %v", err)
			}
		})
	}
	first := run(opts)
	checkFolderDays(t, first.Results[0], "confirmed", "pending", "current_day", "future_day")
	checkFolderDays(t, first.Results[1], "pending", "pending", "current_day", "future_day")
	other := run(second)
	checkFolderDays(t, other.Results[0], "pending", "confirmed", "current_day", "future_day")
	checkFolderDays(t, other.Results[1], "pending", "pending", "current_day", "future_day")
	if first.OwnerUserID != "101" || other.OwnerUserID != "102" ||
		first.Profile == other.Profile || first.Account != other.Account || first.Folder.ID != other.Folder.ID ||
		first.Summary.ConfirmedDays != 1 || other.Summary.ConfirmedDays != 1 ||
		!first.Summary.SnapshotComplete || other.Summary.SnapshotComplete ||
		!other.Snapshot.ObservedAt.Equal(snapshot.ObservedAt) {
		t.Fatalf("profile reports = %+v, %+v", first, other)
	}
}

func TestFolderUpdateWhollyUnsupportedKeepsLegacySuccess(t *testing.T) {
	opts := newFolderTestOptions(t)
	user := folderinventory.Member{Key: inventory.Key{PeerType: "user", PeerID: "725"}, Kind: "dm"}
	channel := folderTestChannel(725, "unused")
	channel.Kind, channel.Username = "unknown", nil
	saveFolderTestSnapshot(t, opts, 1, true, user, channel)
	result, err := updateFolder(t.Context(), opts, folderTestSession(t, nil,
		func(*tg.MessagesGetHistoryRequest) ([]tg.MessageClass, error) {
			t.Fatal("unsupported source reached history")
			return nil, nil
		}), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	checkFolderStatuses(t, result, "unsupported", "unsupported")
	if !result.Complete() || result.Summary.Status != "no_supported_sources" ||
		result.Summary.UnsupportedSources != 2 || result.Summary.CoveredSources != 0 || !result.OwnerVerified {
		t.Fatalf("unsupported folder report = %+v", result)
	}
}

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
		!first.Complete() || first.Summary.Status != "complete" || first.Summary.CoveredSources != 2 ||
		first.Folder.ID != opts.FolderID || len(first.Folder.Members) != 2 || first.Change.Previous != nil {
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
	user := folderinventory.Member{Key: inventory.Key{PeerType: "user", PeerID: b.PeerID}, Kind: "dm"}
	saveFolderTestSnapshot(t, opts, 2, false, a, user)
	partial := run()
	checkFolderStatuses(t, partial, "up_to_date", "unsupported")
	if partial.Complete() || len(partial.Change.Removed) != 0 || !partial.Change.Previous.Complete ||
		!slices.Equal(partial.Change.NewlyObserved, []inventory.Key{user.Key}) ||
		!slices.Equal(partial.Change.NotObserved, []inventory.Key{b.Key}) {
		t.Fatalf("partial change = %+v", partial.Change)
	}
	saveFolderTestSnapshot(t, opts, 3, true, a, user)
	complete := run()
	if !complete.Complete() || complete.Summary.Status != "partial" || complete.Summary.UnsupportedSources != 1 ||
		complete.Change.Previous.Complete || len(complete.Change.NotObserved) != 0 ||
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
	checkFolderDays(t, result.Results[0], "current_day", "future_day")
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
	checkFolderDays(t, result.Results[0], "confirmed")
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
			unsupported := folderTestPost(req, call)
			unsupported.Media = &tg.MessageMediaContact{}
			missing := folderTestPost(req, call)
			missing.ID = unsupported.ID + 1
			missing.Media = &tg.MessageMediaPhoto{Photo: &tg.PhotoEmpty{ID: 99}}
			return []tg.MessageClass{missing, unsupported}, nil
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
	checkFolderDays(t, result.Results[0], "confirmed", "pending")
	if files := result.Results[0].Coverage.Days[1]; files.MissingFiles != 1 || files.UnsupportedFiles != 1 ||
		result.Summary.Status != "partial" || result.Summary.RemainingDays != 1 ||
		result.Summary.MissingFiles != 1 || result.Summary.UnsupportedFiles != 1 {
		t.Fatalf("file gap = %+v, summary = %+v", files, result.Summary)
	}
	checkFolderCalls(t, calls, folderHistoryCall{725, 2}, folderHistoryCall{726, 2})

	report, err := archivedb.Coverage(t.Context(), opts.DB, opts.coverage(725, folderOwner))
	if err != nil || len(report.Days) != 2 || report.Days[0].Status != "confirmed" || report.Days[1].Status != "need_check" ||
		len(report.Interrupted) != 0 || len(report.Unfinished) != 0 ||
		!slices.ContainsFunc(report.Observations, func(o archivedb.CoverageObservation) bool {
			return o.From == opts.To && o.Outcome == "saved"
		}) {
		t.Fatalf("coverage after incomplete folder update = %+v, %v", report, err)
	}
	calls = nil
	repeat, err := updateFolder(t.Context(), opts, session, io.Discard)
	if err != nil || repeat.Results[0].Reason != "unavailable_attachments" {
		t.Fatalf("retry report = %+v, %v", repeat, err)
	}
	checkFolderCalls(t, calls, folderHistoryCall{725, 2})
	view, err := archivedb.Show(t.Context(), opts.DB, 725)
	if err != nil || len(view.Messages) != 2 || view.Messages[0].Attachment == nil ||
		view.Messages[0].Attachment.Status != "unsupported" || view.Messages[0].Attachment.UnsupportedType != "messageMediaContact" ||
		view.Messages[1].Attachment == nil || view.Messages[1].Attachment.Status != "missing" ||
		len(view.Messages[0].Observations) != 1 || len(view.Messages[1].Observations) != 1 {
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
	if result.Results[1].Reason != "interrupted" || result.Summary.Status != "interrupted" {
		t.Fatalf("interrupted source = %+v", result.Results[1])
	}
	checkUpdateWindows(t, result.Results[1].Update, []string{opts.From, opts.To}, []string{opts.From}, []string{opts.To})
	checkFolderDays(t, result.Results[1], "confirmed", "pending")
	checkFolderDays(t, result.Results[2], "pending", "pending")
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
	unknown := folderTestChannel(729, "unused")
	unknown.Kind, unknown.Username = "unknown", nil
	user := folderinventory.Member{Key: inventory.Key{PeerType: "user", PeerID: "725"}, Kind: "dm"}
	saveFolderTestSnapshot(t, opts, 1, true, a, b, user, c, d, unknown)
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
	if result.Summary.Status != "failed" || result.Summary.CoveredSources != 1 ||
		result.Summary.RemainingDays != 3 || result.Summary.UnsupportedSources != 2 {
		t.Fatalf("failure report = %+v", result)
	}
	wantReasons := []string{"identity_mismatch", "update_failed", "unsupported_source_type", "", "resolution_failed", "unsupported_source_type"}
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
	if !errors.Is(err, gotdconfig.ErrOwnerMismatch) || result == nil || result.OwnerVerified || result.Change != nil ||
		result.Summary.Status != "failed" || result.Summary.UnknownSources != 1 {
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
	for _, plan := range []bool{false, true} {
		opts.Plan = plan
		if result, err := updateFolder(t.Context(), opts, noSession, io.Discard); err == nil || result == nil ||
			result.OwnerVerified || result.Summary.Status != "failed" {
			t.Fatalf("--expect-owner conflict with plan=%t: %+v, %v", plan, result, err)
		}
	}
	opts.ExpectedOwner, opts.Plan = "", false
	if err := os.Link(opts.InventoryDB, opts.DB); err != nil {
		t.Fatal(err)
	}
	if result, err := updateFolder(t.Context(), opts, noSession, io.Discard); err == nil || result != nil {
		t.Fatalf("shared file = %+v, %v", result, err)
	}
}

func TestFolderUpdateStopsOnFloodWaitWithoutRetry(t *testing.T) {
	opts := newFolderTestOptions(t)
	a, b := folderTestChannel(725, "sample_a"), folderTestChannel(726, "sample_b")
	saveFolderTestSnapshot(t, opts, 1, true, a, b)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	// Even a wait within the budget stops before the next RPC.
	calls := 0
	session := func(_ Options, diagnostics io.Writer) runSession {
		api := tg.NewClient(stopOnFloodWait(diagnostics).Handle(telegram.InvokeFunc(
			func(_ context.Context, in bin.Encoder, _ bin.Decoder) error {
				calls++
				req, ok := in.(*tg.ContactsResolveUsernameRequest)
				if calls != 1 || !ok || req.Username != *a.Username {
					t.Fatalf("unexpected RPC after flood wait: %T, %+v", in, in)
				}
				return tgerr.New(420, "FLOOD_WAIT_1")
			},
		)))
		return func(ctx context.Context, read func(context.Context, *tg.Client, int64) error) error {
			return read(ctx, api, folderOwner)
		}
	}
	result, err := updateFolder(ctx, opts, session, io.Discard)
	var stopped floodWaitStopped
	if !errors.As(err, &stopped) || ctx.Err() != nil || calls != 1 {
		t.Fatalf("flood wait error = %v, context error = %v", err, ctx.Err())
	}
	checkFolderStatuses(t, result, "error", "skipped")
	if result.Results[0].Reason != "flood_wait" || result.Summary.Status != "flood_wait" ||
		result.Summary.RemainingDays != 2 {
		t.Fatalf("flooded source = %+v", result.Results[0])
	}
}

func TestFolderUpdateBySavedPeerIDs(t *testing.T) {
	opts := newFolderTestOptions(t)
	group := folderinventory.Member{Key: inventory.Key{PeerType: "chat", PeerID: "725"}, Kind: "group"}
	private := folderTestChannel(725, "unused")
	private.Username = nil
	super := folderTestChannel(726, "sample_group")
	super.Kind = "supergroup"
	user := folderinventory.Member{Key: inventory.Key{PeerType: "user", PeerID: "727"}, Kind: "dm"}
	denied := folderTestChannel(727, "unused")
	denied.Username = nil
	saveFolderTestSnapshot(t, opts, 1, true, group, private, super, user, denied)

	var history []int64
	detectAccess := true
	api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		switch req := in.(type) {
		case *tg.MessagesGetPinnedDialogsRequest:
		case *tg.MessagesGetDialogsRequest:
			page := &tg.MessagesDialogs{}
			if req.FolderID == 1 {
				page.Dialogs = []tg.DialogClass{
					&tg.Dialog{Peer: &tg.PeerChat{ChatID: 725}},
					&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 725}},
					&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 726}},
					&tg.Dialog{Peer: &tg.PeerUser{UserID: 727}},
					&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 727}},
					&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 728}},
				}
				var last tg.ChatClass = &tg.Channel{ID: 727, Broadcast: true, AccessHash: 47}
				if detectAccess {
					last = &tg.ChannelForbidden{ID: 727, Broadcast: true}
				}
				page.Chats = []tg.ChatClass{&tg.Chat{ID: 725}, &tg.Channel{ID: 725, Broadcast: true, AccessHash: 45},
					&tg.Channel{ID: 726, Megagroup: true, AccessHash: 46}, last, &tg.Channel{ID: 728, Broadcast: true, AccessHash: 48}}
			}
			out.(*tg.MessagesDialogsBox).Dialogs = page
		case *tg.MessagesGetHistoryRequest:
			switch peer := req.Peer.(type) {
			case *tg.InputPeerChat:
				history = append(history, -peer.ChatID)
			case *tg.InputPeerChannel:
				if peer.AccessHash != peer.ChannelID-680 {
					t.Fatalf("wrong channel entity: %v", peer)
				}
				history = append(history, peer.ChannelID)
			default:
				t.Fatalf("unexpected history peer %T", req.Peer)
			}
			out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessages{}
		default:
			t.Fatalf("unexpected RPC %T", req)
		}
		return nil
	}))
	session := func(Options, io.Writer) runSession { return fakeArchiveSession(api, folderOwner) }
	result, err := updateFolder(t.Context(), opts, session, io.Discard)
	if !errors.Is(err, ErrAccessDenied) || !slices.Equal(history, []int64{-725, 725, 726}) {
		t.Fatalf("folder update error = %v, history = %v", err, history)
	}
	checkFolderStatuses(t, result, "updated", "updated", "updated", "unsupported", "error")
	for _, source := range result.Results[:3] {
		checkFolderDays(t, source, "confirmed")
		if source.Availability != "verified_dialog" {
			t.Fatalf("source = %+v", source)
		}
	}
	source := result.Results[4]
	checkFolderDays(t, source, "pending")
	if source.Availability != "unavailable" || source.Reason != "access_denied" || source.Update != nil ||
		result.Summary.RemainingDays != 1 || result.Summary.ConfirmedDays != 3 || result.Summary.UnsupportedSources != 1 {
		t.Fatalf("inaccessible source = %+v, summary = %+v", source, result.Summary)
	}

	history, detectAccess = nil, false
	result, err = updateFolder(t.Context(), opts, session, io.Discard)
	if err != nil || !slices.Equal(history, []int64{727}) {
		t.Fatalf("folder resume error = %v, history = %v", err, history)
	}
	checkFolderStatuses(t, result, "up_to_date", "up_to_date", "up_to_date", "unsupported", "updated")
	if !result.Complete() || result.Summary.Status != "partial" || result.Summary.ConfirmedDays != 4 {
		t.Fatalf("folder resume summary = %+v", result.Summary)
	}
}

func TestFolderDoesNotReuseAnotherOwnersBasicGroup(t *testing.T) {
	opts := newFolderTestOptions(t)
	group := folderinventory.Member{Key: inventory.Key{PeerType: "chat", PeerID: "725"}, Kind: "group"}
	channel := folderTestChannel(725, "sample_a")
	saveFolderTestSnapshot(t, opts, 1, true, group, channel)
	seedEmptyFetch(t, opts.DB, opts.coverage(-725, 102))
	seedEmptyFetch(t, opts.DB, opts.coverage(725, folderOwner))
	opts.Plan = true
	result, err := updateFolder(t.Context(), opts, func(Options, io.Writer) runSession {
		t.Fatal("offline plan reached the session")
		return nil
	}, io.Discard)
	if !errors.Is(err, archivedb.ErrBasicChatOwnerConflict) {
		t.Fatalf("plan error = %v", err)
	}
	checkFolderStatuses(t, result, "error", "planned")
	checkFolderDays(t, result.Results[1], "confirmed")

	opts.Plan = false
	result, err = updateFolder(t.Context(), opts, folderTestSession(t, folderPeers(channel),
		func(*tg.MessagesGetHistoryRequest) ([]tg.MessageClass, error) {
			t.Fatal("covered channel or conflicting basic group reached history")
			return nil, nil
		}), io.Discard)
	if !errors.Is(err, archivedb.ErrBasicChatOwnerConflict) {
		t.Fatalf("update error = %v", err)
	}
	checkFolderStatuses(t, result, "error", "up_to_date")
	if result.Results[0].Reason != "basic_chat_owner_conflict" || result.Results[0].Coverage.Status != "unknown" {
		t.Fatalf("conflicting group = %+v", result.Results[0])
	}
}

func newFolderTestOptions(t *testing.T) FolderOptions {
	dir := t.TempDir()
	return FolderOptions{
		Options: Options{DB: filepath.Join(dir, "archive.sqlite"), Account: "sample",
			From: "2026-01-01", To: "2026-01-01", Timezone: "UTC",
			clock: func() time.Time { return time.Date(2026, 1, 3, 12, 0, 0, 0, time.UTC) }},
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

func checkFolderDays(t *testing.T, source FolderSourceResult, want ...string) {
	t.Helper()
	var got []string
	for _, day := range source.Coverage.Days {
		got = append(got, day.Status)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("coverage days = %+v, want %v", source.Coverage.Days, want)
	}
}
