package collector

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

const syntheticAccessHash = 817726348125

type folderEditRPC struct {
	mu          sync.Mutex
	filter      tg.DialogFilterClass
	writes      int
	filterReads int
	unread      int
	submit      func(*tg.DialogFilter) (replacement *tg.DialogFilter, err error)
}

func (rpc *folderEditRPC) Invoke(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
	switch req := in.(type) {
	case *tg.MessagesGetDialogFiltersRequest:
		rpc.mu.Lock()
		rpc.filterReads++
		raw := rpc.filter
		rpc.mu.Unlock()
		filters := []tg.DialogFilterClass{&tg.DialogFilterDefault{}}
		if raw != nil {
			filters = append(filters, raw)
		}
		*out.(*tg.MessagesDialogFilters) = tg.MessagesDialogFilters{Filters: filters}
	case *tg.MessagesGetPinnedDialogsRequest:
		*out.(*tg.MessagesPeerDialogs) = tg.MessagesPeerDialogs{}
	case *tg.MessagesGetDialogsRequest:
		page := &tg.MessagesDialogs{}
		if req.FolderID == 0 {
			dialog := &tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 8}, UnreadCount: rpc.unread}
			dialog.NotifySettings.SetMuteUntil(0)
			page.Dialogs = append(page.Dialogs, dialog)
			page.Chats = append(page.Chats, &tg.Channel{ID: 8, Broadcast: true, AccessHash: syntheticAccessHash})
			for _, id := range []int64{8, 32, 33, 34, 35} {
				page.Dialogs = append(page.Dialogs, &tg.Dialog{Peer: &tg.PeerChat{ChatID: id}})
				page.Chats = append(page.Chats, &tg.Chat{ID: id})
			}
		}
		out.(*tg.MessagesDialogsBox).Dialogs = page
	case *tg.MessagesUpdateDialogFilterRequest:
		filter, ok := req.Filter.(*tg.DialogFilter)
		if !ok || req.ID != 2 || req.ID != filter.ID || !req.Flags.Has(0) {
			return errors.New("invalid update request")
		}
		rpc.mu.Lock()
		rpc.writes++
		rpc.mu.Unlock()
		var err error
		if rpc.submit != nil {
			filter, err = rpc.submit(filter)
		}
		if filter != nil {
			rpc.mu.Lock()
			rpc.filter = filter
			rpc.mu.Unlock()
		}
		if err != nil {
			return err
		}
		out.(*tg.BoolBox).Bool = &tg.BoolTrue{}
	default:
		return errors.New("unexpected synthetic RPC")
	}
	return nil
}

func (rpc *folderEditRPC) run(ctx context.Context, _ bool, f func(context.Context, *tg.Client) error) error {
	return f(ctx, tg.NewClient(rpc))
}

func syntheticFolderEdit() *tg.DialogFilter {
	f := &tg.DialogFilter{ID: 2, Title: tg.TextWithEntities{
		Text: "Synthetic", Entities: []tg.MessageEntityClass{&tg.MessageEntityBold{Offset: 0, Length: 4}},
	}, Broadcasts: true, ExcludeRead: true, TitleNoanimate: true,
		PinnedPeers:  []tg.InputPeerClass{&tg.InputPeerChat{ChatID: 8}},
		IncludePeers: []tg.InputPeerClass{&tg.InputPeerChat{ChatID: 32}, &tg.InputPeerChat{ChatID: 33}},
		ExcludePeers: []tg.InputPeerClass{&tg.InputPeerChat{ChatID: 34}, &tg.InputPeerChat{ChatID: 35}},
	}
	f.SetColor(0)     // Preserve presence even for zero.
	f.SetEmoticon("") // Preserve presence even for the empty string.
	return f
}

func folderEditOptions(t *testing.T, action string) FolderEditOptions {
	t.Helper()
	return FolderEditOptions{
		Account: "synthetic", ExpectedOwner: "101", FolderID: 2, Action: action,
		Peer: dialogKey("channel", 8), PlanPath: filepath.Join(t.TempDir(), action),
	}
}

func runEditTest(t *testing.T, opts FolderEditOptions, run editRunner, want string) *FolderEditResult {
	t.Helper()
	result, err := editFolder(t.Context(), opts, run)
	if err != nil || result.Status != want {
		t.Fatalf("want %s, got %+v, %v", want, result, err)
	}
	return result
}

func confirmEditTest(t *testing.T, opts FolderEditOptions, run editRunner, want string) *FolderEditResult {
	t.Helper()
	preview := runEditTest(t, opts, run, "preview")
	opts.Confirmation, opts.FromPlan, opts.AfterPlan = preview.Confirmation, "", ""
	return runEditTest(t, opts, run, want)
}

func TestFolderEditIncludeExcludeRestore(t *testing.T) {
	original := syntheticFolderEdit()
	rpc := &folderEditRPC{filter: original, unread: 2}
	include := folderEditOptions(t, "include")
	preview := runEditTest(t, include, rpc.run, "preview")
	if rpc.writes != 0 || preview.Before.Rule != "neither" || preview.Before.Membership != "present" ||
		preview.Before.Evidence != "category" || preview.Expected.Rule != "include" {
		t.Fatalf("unexpected include preview: %+v, before %+v", preview, preview.Before)
	}
	data, err := os.ReadFile(filepath.Join(include.PlanPath, folderEditPlanName))
	if err != nil || strings.Contains(string(data), "817726348125") {
		t.Fatalf("invalid private plan: %v", err)
	}
	include.Confirmation = preview.Confirmation
	confirmed := runEditTest(t, include, rpc.run, "confirmed")
	if confirmed.Observed.Rule != "include" || confirmed.Observed.Membership != "present" ||
		confirmed.Observed.Evidence != "include" || confirmed.Folder.Status != inventory.Complete {
		t.Fatalf("unexpected include result: %+v, observed %+v", confirmed, confirmed.Observed)
	}
	live := rpc.filter.(*tg.DialogFilter)
	if peer, ok := live.IncludePeers[2].(*tg.InputPeerChannel); !ok || peer.AccessHash != syntheticAccessHash {
		t.Fatal("include lacked a newly resolved access hash")
	}
	reads := rpc.filterReads
	runEditTest(t, include, rpc.run, "confirmed")
	if rpc.writes != 1 || rpc.filterReads <= reads {
		t.Fatal("repeat must read without another write")
	}

	exclude := folderEditOptions(t, "exclude")
	confirmed = confirmEditTest(t, exclude, rpc.run, "confirmed")
	if confirmed.Observed.Rule != "exclude" || confirmed.Observed.Membership != "absent" ||
		len(rpc.filter.(*tg.DialogFilter).IncludePeers) != len(original.IncludePeers) {
		t.Fatalf("unexpected exclusion: %+v", confirmed.Observed)
	}
	for _, member := range confirmed.Folder.Members {
		if member.Key == include.Peer {
			t.Fatal("excluded target still appears in the observed folder")
		}
	}
	restore := folderEditOptions(t, "restore")
	restore.FromPlan = include.PlanPath
	if result := runEditTest(t, restore, rpc.run, "conflict"); result.Reason != "folder_changed" {
		t.Fatalf("restore used a stale baseline: %+v", result)
	}
	restore.AfterPlan = exclude.PlanPath
	rpc.unread = 0 // The original dynamic rule now leaves the dialog out.
	stale := restore
	stale.PlanPath = filepath.Join(filepath.Dir(restore.PlanPath), "stale")
	stale.Confirmation = runEditTest(t, stale, rpc.run, "preview").Confirmation
	stale.FromPlan, stale.AfterPlan = "", ""
	expectedFilter := rpc.filter
	changed := *expectedFilter.(*tg.DialogFilter)
	changed.ExcludeMuted = true
	rpc.filter = &changed
	runEditTest(t, stale, rpc.run, "conflict")
	if rpc.writes != 2 {
		t.Fatal("stale restore attempted an update")
	}
	rpc.filter = expectedFilter
	confirmed = confirmEditTest(t, restore, rpc.run, "confirmed")
	if confirmed.Observed.Rule != "neither" || confirmed.Observed.Membership != "absent" || rpc.writes != 3 {
		t.Fatalf("unexpected restored membership: %+v, writes %d", confirmed.Observed, rpc.writes)
	}
	if !reflect.DeepEqual(rpc.filter, original) {
		t.Fatal("restore changed folder metadata, pins, flags or peer order")
	}
}

func TestFolderEditRestoreExactPosition(t *testing.T) {
	original := syntheticFolderEdit()
	original.IncludePeers = []tg.InputPeerClass{
		&tg.InputPeerChat{ChatID: 32}, &tg.InputPeerChannel{ChannelID: 8, AccessHash: 1}, &tg.InputPeerChat{ChatID: 33},
	}
	rpc := &folderEditRPC{filter: original}
	exclude := folderEditOptions(t, "exclude")
	confirmEditTest(t, exclude, rpc.run, "confirmed")
	restore := folderEditOptions(t, "restore")
	restore.FromPlan = exclude.PlanPath
	confirmEditTest(t, restore, rpc.run, "confirmed")
	got := rpc.filter.(*tg.DialogFilter).IncludePeers
	restored, ok := got[1].(*tg.InputPeerChannel)
	if !ok || restored.ChannelID != 8 || restored.AccessHash != syntheticAccessHash ||
		!reflect.DeepEqual(got[0], original.IncludePeers[0]) || !reflect.DeepEqual(got[2], original.IncludePeers[2]) {
		t.Fatal("restore failed to reinsert the peer at its original position with a fresh hash")
	}
	confirmEditTest(t, folderEditOptions(t, "include"), rpc.run, "already_current")
	if rpc.writes != 2 {
		t.Fatalf("no-op attempted a write: %d", rpc.writes)
	}
}

func TestFolderEditPreflightConflicts(t *testing.T) {
	for _, change := range []struct {
		name string
		live func(*tg.DialogFilter) tg.DialogFilterClass
	}{
		{"missing", func(*tg.DialogFilter) tg.DialogFilterClass { return nil }},
		{"shared", func(*tg.DialogFilter) tg.DialogFilterClass { return &tg.DialogFilterChatlist{ID: 2} }},
		{"title entity", func(f *tg.DialogFilter) tg.DialogFilterClass { f.Title.Entities = nil; return f }},
		{"optional color", func(f *tg.DialogFilter) tg.DialogFilterClass { f.Flags.Unset(27); return f }},
		{"peer order", func(f *tg.DialogFilter) tg.DialogFilterClass {
			f.IncludePeers = []tg.InputPeerClass{f.IncludePeers[1], f.IncludePeers[0]}
			return f
		}},
		{"target rule", func(f *tg.DialogFilter) tg.DialogFilterClass {
			f.IncludePeers = append(f.IncludePeers, &tg.InputPeerChannel{ChannelID: 8})
			return f
		}},
	} {
		t.Run(change.name, func(t *testing.T) {
			rpc := &folderEditRPC{filter: syntheticFolderEdit()}
			opts := folderEditOptions(t, "include")
			opts.Confirmation = runEditTest(t, opts, rpc.run, "preview").Confirmation
			rpc.filter = change.live(syntheticFolderEdit())
			runEditTest(t, opts, rpc.run, "conflict")
			runEditTest(t, opts, rpc.run, "conflict")
			if rpc.writes != 0 {
				t.Fatal("stale confirmation attempted a write")
			}
		})
	}
}

func TestFolderEditLostReplyAndFreshVerification(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		store, drift bool
		err          error
	}{
		{"lost after application", "confirmed", true, false, errors.New("synthetic transport error")},
		{"lost before application", "uncertain", false, false, errors.New("synthetic transport error")},
		{"acknowledged but missing", "conflict", false, false, nil},
		{"unrelated post-write change", "conflict", true, true, nil},
		{"flood wait", "refused", false, false, tgerr.New(420, "FLOOD_WAIT_60")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rpc := &folderEditRPC{filter: syntheticFolderEdit(), submit: func(candidate *tg.DialogFilter) (*tg.DialogFilter, error) {
				if tc.drift {
					candidate.ExcludeArchived = true
				}
				if tc.store {
					return candidate, tc.err
				}
				return nil, tc.err
			}}
			opts := folderEditOptions(t, "include")
			opts.Confirmation = runEditTest(t, opts, rpc.run, "preview").Confirmation
			first := runEditTest(t, opts, rpc.run, tc.status)
			runEditTest(t, opts, rpc.run, tc.status)
			if first.Status == "refused" && (first.Reason != "flood_wait" || first.RetryAfter != 60) {
				t.Fatalf("unexpected refusal: %+v", first)
			}
			if rpc.writes != 1 || strings.Contains(first.Reason, "synthetic") {
				t.Fatalf("unsafe write count or diagnostic: %d, %+v", rpc.writes, first)
			}
		})
	}
}

func TestFolderEditConcurrentConfirmation(t *testing.T) {
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	rpc := &folderEditRPC{filter: syntheticFolderEdit(), submit: func(candidate *tg.DialogFilter) (*tg.DialogFilter, error) {
		close(entered)
		<-release
		return candidate, nil
	}}
	opts := folderEditOptions(t, "include")
	opts.Confirmation = runEditTest(t, opts, rpc.run, "preview").Confirmation
	var first *FolderEditResult
	var err error
	go func() {
		defer close(done)
		first, err = editFolder(t.Context(), opts, rpc.run)
	}()
	defer func() {
		close(release)
		<-done
		if err != nil || first == nil || first.Status != "confirmed" {
			t.Errorf("first confirmation failed: %+v, %v", first, err)
		}
	}()
	select {
	case <-entered:
	case <-done:
		t.Fatalf("first confirmation never reached the update: %+v, %v", first, err)
	}
	runEditTest(t, opts, rpc.run, "uncertain")
	rpc.mu.Lock()
	writes := rpc.writes
	rpc.mu.Unlock()
	if writes != 1 {
		t.Fatalf("parallel confirmation attempted an additional write: %d", writes)
	}
}

func TestFolderEditPreviewRefusals(t *testing.T) {
	t.Run("pinned", func(t *testing.T) {
		rpc := &folderEditRPC{filter: syntheticFolderEdit()}
		opts := folderEditOptions(t, "exclude")
		opts.Peer.PeerType = "chat" // Same decimal ID as the unpinned channel.
		result := runEditTest(t, opts, rpc.run, "refused")
		if result.Reason != "target_pinned" || result.Before.Membership != "present" || !result.Before.Pinned || rpc.writes != 0 {
			t.Fatalf("unexpected pinned result: %+v", result)
		}
	})
	t.Run("owner mismatch", func(t *testing.T) {
		result := runEditTest(t, folderEditOptions(t, "include"),
			func(context.Context, bool, func(context.Context, *tg.Client) error) error {
				return gotdconfig.ErrOwnerMismatch
			}, "refused")
		if result.Reason != "owner_mismatch" {
			t.Fatalf("unexpected owner check: %+v", result)
		}
	})
	t.Run("plan in checkout", func(t *testing.T) {
		opts := folderEditOptions(t, "include")
		if err := os.WriteFile(filepath.Join(filepath.Dir(opts.PlanPath), ".git"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		_, err := editFolder(t.Context(), opts, func(context.Context, bool, func(context.Context, *tg.Client) error) error {
			t.Fatal("connected for a plan in a checkout")
			return nil
		})
		if err == nil {
			t.Fatal("plan in checkout was accepted")
		}
	})
}

func TestFolderEditFilterFingerprint(t *testing.T) {
	first := syntheticFolderEdit()
	fromMessage := func(hash int64, msg int) tg.InputPeerClass {
		return &tg.InputPeerUserFromMessage{
			UserID: 36, MsgID: msg, Peer: &tg.InputPeerChannel{ChannelID: 8, AccessHash: hash},
		}
	}
	first.PinnedPeers = append(first.PinnedPeers, fromMessage(1, 7))
	second := *first
	second.PinnedPeers = []tg.InputPeerClass{first.PinnedPeers[0], fromMessage(2, 7)}
	target := dialogKey("channel", 8)
	want, err := snapshotEditFilter(first, target, "101")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := snapshotEditFilter(&second, target, "101"); err != nil || got != want || got.Pinned {
		t.Fatalf("nested access hash or peer reference affected target state: %+v, %v", got, err)
	}
	second.PinnedPeers[1] = fromMessage(2, 9)
	if got, err := snapshotEditFilter(&second, target, "101"); err != nil || got == want {
		t.Fatalf("changed pin reference was missed: %+v, %v", got, err)
	}
}

func TestFolderEditSingleEncoding(t *testing.T) {
	var sent bin.Encoder
	invoker := singleFolderEditEncoding().Handle(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, _ bin.Decoder) error {
		sent = in
		return in.Encode(new(bin.Buffer))
	}))
	req := &tg.MessagesUpdateDialogFilterRequest{ID: 2}
	req.SetFilter(syntheticFolderEdit())
	if err := invoker.Invoke(t.Context(), req, nil); err != nil {
		t.Fatal(err)
	}
	if err := sent.Encode(new(bin.Buffer)); !errors.Is(err, errFolderEditReplay) {
		t.Fatalf("transport replay was not blocked: %v", err)
	}
	if err := invoker.Invoke(t.Context(), req, nil); !errors.Is(err, errFolderEditReplay) {
		t.Fatalf("second invocation was not blocked: %v", err)
	}
	if err := invoker.Invoke(t.Context(), &tg.MessagesGetDialogFiltersRequest{}, nil); err != nil {
		t.Fatalf("read was blocked: %v", err)
	}
}
