package collector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/tgsh-app/tgsh-open"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
)

type dialogRPC struct {
	getDialogs       func(context.Context, *tg.MessagesGetDialogsRequest) (tg.MessagesDialogsClass, error)
	getPinnedDialogs func(context.Context, *tg.MessagesGetPinnedDialogsRequest) (*tg.MessagesPeerDialogs, error)
}

func (f dialogRPC) Invoke(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
	switch req := input.(type) {
	case *tg.MessagesGetDialogsRequest:
		page, err := f.getDialogs(ctx, req)
		if err != nil {
			return err
		}
		output.(*tg.MessagesDialogsBox).Dialogs = page
	case *tg.MessagesGetPinnedDialogsRequest:
		if f.getPinnedDialogs != nil {
			page, err := f.getPinnedDialogs(ctx, req)
			if err != nil {
				return err
			}
			*output.(*tg.MessagesPeerDialogs) = *page
		}
	default:
		return fmt.Errorf("unexpected RPC %T", input)
	}
	return nil
}

func chat(id int64) *tg.Dialog {
	return &tg.Dialog{Peer: &tg.PeerChat{ChatID: id}, TopMessage: int(id)}
}

func TestFolderRPCAndCompletion(t *testing.T) {
	for _, folder := range []int{0, 1} {
		calls, pinnedCalls := 0, 0
		rpc := dialogRPC{getDialogs: func(_ context.Context, request *tg.MessagesGetDialogsRequest) (tg.MessagesDialogsClass, error) {
			calls++
			var wire bin.Buffer
			if err := request.Encode(&wire); err != nil {
				t.Fatal(err)
			}
			var received tg.MessagesGetDialogsRequest
			if err := received.Decode(&wire); err != nil {
				t.Fatal(err)
			}
			id, present := received.GetFolderID()
			if !present || id != folder || !received.GetExcludePinned() || received.Limit != 100 {
				t.Fatalf("page %d: wire folder=%d present=%v exclude_pinned=%v limit=%d", calls, id, present, received.GetExcludePinned(), received.Limit)
			}
			switch calls {
			case 1:
				first := chat(41)
				return &tg.MessagesDialogsSlice{
					Count: 2, Dialogs: []tg.DialogClass{first},
					Messages: []tg.MessageClass{&tg.Message{ID: first.TopMessage, Date: 100, PeerID: first.Peer}},
				}, nil
			case 2:
				peer, ok := received.OffsetPeer.(*tg.InputPeerChat)
				if received.OffsetID != 41 || received.OffsetDate != 100 || !ok || peer.ChatID != 41 {
					t.Fatalf("invalid next-page cursor: %+v", received)
				}
				return &tg.MessagesDialogs{Dialogs: []tg.DialogClass{chat(42)}}, nil
			default:
				t.Fatal("queried after final page")
				return nil, nil
			}
		}, getPinnedDialogs: func(_ context.Context, request *tg.MessagesGetPinnedDialogsRequest) (*tg.MessagesPeerDialogs, error) {
			pinnedCalls++
			var wire bin.Buffer
			if err := request.Encode(&wire); err != nil {
				t.Fatal(err)
			}
			var received tg.MessagesGetPinnedDialogsRequest
			if err := received.Decode(&wire); err != nil {
				t.Fatal(err)
			}
			if received.FolderID != folder {
				t.Fatalf("pinned wire folder=%d, want %d", received.FolderID, folder)
			}
			pinned := chat(40)
			pinned.Pinned = true
			pinned.SetFolderID(folder)
			return &tg.MessagesPeerDialogs{Dialogs: []tg.DialogClass{pinned}}, nil
		}}
		got := readFolder(context.Background(), tg.NewClient(rpc), folder, 3)
		if calls != 2 || pinnedCalls != 1 || got.folder.Count != "3" || got.folder.Status != inventory.Complete || got.err != nil {
			t.Fatalf("short page or exact cap misclassified: calls=%d pinned calls=%d result=%+v", calls, pinnedCalls, got)
		}
	}
}

func TestFolderOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		pages                  []tg.MessagesDialogsClass
		limit                  int
		wantStatus, wantReason string
		wantCount              json.Number
	}{
		{"empty", []tg.MessagesDialogsClass{&tg.MessagesDialogs{}}, 0, "complete", "", "0"},
		{"folder marker", []tg.MessagesDialogsClass{&tg.MessagesDialogs{Dialogs: []tg.DialogClass{&tg.DialogFolder{}}}}, 0, "complete", "", "0"},
		{"limit", []tg.MessagesDialogsClass{&tg.MessagesDialogs{Dialogs: []tg.DialogClass{chat(41), chat(42)}}}, 1, "partial", "limit", "1"},
		{"duplicate", []tg.MessagesDialogsClass{&tg.MessagesDialogs{Dialogs: []tg.DialogClass{chat(41), chat(41)}}}, 0, "partial", "inconsistent", "1"},
		{"unrepresentable", []tg.MessagesDialogsClass{&tg.MessagesDialogs{Dialogs: []tg.DialogClass{&tg.DialogCommunity{}, chat(41)}}}, 0, "partial", "inconsistent", "1"},
		{"error after row", []tg.MessagesDialogsClass{&tg.MessagesDialogsSlice{Count: 2, Dialogs: []tg.DialogClass{chat(41)}}}, 0, "partial", "read_error", "1"},
		{"cursor stall", []tg.MessagesDialogsClass{
			&tg.MessagesDialogsSlice{Count: 10, Dialogs: []tg.DialogClass{chat(41)}},
			&tg.MessagesDialogsSlice{Count: 10, Dialogs: []tg.DialogClass{chat(41)}},
		}, 0, "partial", "inconsistent", "1"},
		{"early empty slice", []tg.MessagesDialogsClass{
			&tg.MessagesDialogsSlice{Count: 2, Dialogs: []tg.DialogClass{chat(41)}},
			&tg.MessagesDialogsSlice{Count: 2},
		}, 0, "partial", "inconsistent", "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			failed := errors.New("synthetic read error")
			api := tg.NewClient(dialogRPC{getDialogs: func(_ context.Context, _ *tg.MessagesGetDialogsRequest) (tg.MessagesDialogsClass, error) {
				if calls == len(tc.pages) {
					return nil, failed
				}
				page := tc.pages[calls]
				calls++
				return page, nil
			}})
			got := readFolder(context.Background(), api, 0, tc.limit)
			if got.folder.Status != tc.wantStatus || got.folder.Reason != tc.wantReason || got.folder.Count != tc.wantCount {
				t.Fatalf("folder = %+v", got)
			}
			if tc.wantReason == "read_error" && !errors.Is(got.err, failed) {
				t.Fatalf("error = %v", got.err)
			}
		})
	}
}

func TestFolderEmptySliceCountIncludesPins(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		folderID, total        int
		wantStatus, wantReason string
	}{
		{"main complete", 0, 2, inventory.Complete, ""},
		{"archive complete", 1, 2, inventory.Complete, ""},
		{"archive still missing a dialog", 1, 3, inventory.Partial, inventory.Inconsistent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pinned := chat(41)
			pinned.Pinned = true
			pinned.SetFolderID(tc.folderID)
			calls := 0
			rpc := dialogRPC{
				getPinnedDialogs: func(context.Context, *tg.MessagesGetPinnedDialogsRequest) (*tg.MessagesPeerDialogs, error) {
					return &tg.MessagesPeerDialogs{Dialogs: []tg.DialogClass{pinned, &tg.DialogFolder{Peer: pinned.Peer}}}, nil
				},
				getDialogs: func(context.Context, *tg.MessagesGetDialogsRequest) (tg.MessagesDialogsClass, error) {
					calls++
					page := &tg.MessagesDialogsSlice{Count: tc.total}
					if calls == 1 {
						page.Dialogs = []tg.DialogClass{chat(42)}
					}
					return page, nil
				},
			}
			got := readFolder(context.Background(), tg.NewClient(rpc), tc.folderID, 0)
			if calls != 2 || got.err != nil || got.folder.Count != "2" || got.folder.Status != tc.wantStatus || got.folder.Reason != tc.wantReason {
				t.Fatalf("calls=%d folder=%+v err=%v", calls, got.folder, got.err)
			}
		})
	}
}

func TestMapDialogTypesAndMissingMetadata(t *testing.T) {
	now := time.Now()
	bot := &tg.Dialog{Peer: &tg.PeerUser{UserID: 733}, UnreadCount: 4}
	bot.NotifySettings.SetMuteUntil(int(now.Unix()) + 3600)
	full := &tg.MessagesDialogs{
		Dialogs: []tg.DialogClass{
			bot, chat(733), &tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 11}},
			&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 12}}, chat(800),
		},
		Users: []tg.UserClass{&tg.User{ID: 733, Bot: true, FirstName: "Synthetic"}},
		Chats: []tg.ChatClass{
			&tg.ChatForbidden{ID: 733, Title: "Test group"},
			&tg.ChannelForbidden{ID: 11, Broadcast: true, Title: "Test broadcast"},
			&tg.Channel{ID: 12, Megagroup: true, Username: "example"},
		},
	}
	api := tg.NewClient(dialogRPC{getDialogs: func(context.Context, *tg.MessagesGetDialogsRequest) (tg.MessagesDialogsClass, error) {
		return full, nil
	}})
	got := readFolder(context.Background(), api, 0, 0)
	if got.folder.Status != inventory.Complete || got.folder.Count != "5" {
		t.Fatalf("folder = %+v", got)
	}
	d := got.folder.Dialogs
	if d[0].PeerType != "user" || d[0].Kind != "bot" || d[0].Title == nil || *d[0].Title != "Synthetic" ||
		d[0].Unread == nil || *d[0].Unread != "4" || d[0].Pinned == nil || *d[0].Pinned || d[0].Muted == nil || !*d[0].Muted ||
		d[1].PeerType != "chat" || d[1].PeerID != d[0].PeerID || d[1].Kind != "group" || d[1].Forbidden == nil || !*d[1].Forbidden ||
		d[2].Kind != "broadcast" || d[2].Forbidden == nil || !*d[2].Forbidden ||
		d[3].Kind != "supergroup" || d[3].Forbidden == nil || *d[3].Forbidden || d[3].Username == nil ||
		d[4].Kind != "unknown" || d[4].Forbidden != nil || d[4].Title != nil || d[4].Muted != nil {
		t.Fatalf("mapped dialogs = %+v", d)
	}
}

func TestFolderPinsAndSharedLimit(t *testing.T) {
	for _, tc := range []struct {
		name             string
		limit, wantCount int
		wantReason       string
	}{
		{name: "unlimited", wantCount: 3},
		{name: "exact total", limit: 3, wantCount: 3},
		{name: "overflow in regular page", limit: 2, wantCount: 2, wantReason: inventory.Limit},
		{name: "overflow in pinned list", limit: 1, wantCount: 1, wantReason: inventory.Limit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pinned := chat(41)
			pinned.Pinned = true
			pinned.SetFolderID(1)
			pinned.UnreadCount = 4
			pinned.NotifySettings.SetMuteUntil(int(time.Now().Add(time.Hour).Unix()))
			user := &tg.Dialog{Peer: &tg.PeerUser{UserID: 42}, Pinned: true}
			user.SetFolderID(1)
			rpc := dialogRPC{
				getPinnedDialogs: func(context.Context, *tg.MessagesGetPinnedDialogsRequest) (*tg.MessagesPeerDialogs, error) {
					return &tg.MessagesPeerDialogs{
						Dialogs: []tg.DialogClass{&tg.DialogFolder{Peer: pinned.Peer}, pinned, user},
						Chats:   []tg.ChatClass{&tg.ChatForbidden{ID: 41, Title: "Archived group"}},
						Users:   []tg.UserClass{&tg.User{ID: 42, FirstName: "Archived bot", Bot: true, Username: "example_bot"}},
					}, nil
				},
				getDialogs: func(context.Context, *tg.MessagesGetDialogsRequest) (tg.MessagesDialogsClass, error) {
					return &tg.MessagesDialogs{Dialogs: []tg.DialogClass{chat(43)}}, nil
				},
			}
			got := readFolder(context.Background(), tg.NewClient(rpc), 1, tc.limit)
			wantStatus := inventory.Complete
			if tc.wantReason != "" {
				wantStatus = inventory.Partial
			}
			rows := got.folder.Dialogs
			if got.err != nil || got.folder.Status != wantStatus || got.folder.Reason != tc.wantReason || len(rows) != tc.wantCount ||
				got.folder.Count.String() != fmt.Sprint(tc.wantCount) {
				t.Fatalf("folder=%+v err=%v", got.folder, got.err)
			}
			if row := rows[0]; row.Key != dialogKey("chat", 41) || row.Kind != "group" || row.Title == nil || *row.Title != "Archived group" ||
				row.Pinned == nil || !*row.Pinned || row.Forbidden == nil || !*row.Forbidden || row.Unread == nil || *row.Unread != "4" ||
				row.Muted == nil || !*row.Muted {
				t.Fatalf("pinned group=%+v", row)
			}
			if len(rows) >= 2 {
				if row := rows[1]; row.Key != dialogKey("user", 42) || row.Kind != "bot" || row.Pinned == nil || !*row.Pinned ||
					row.Username == nil || *row.Username != "example_bot" {
					t.Fatalf("pinned user=%+v", row)
				}
			}
			if len(rows) == 3 && (rows[2].Key != dialogKey("chat", 43) || rows[2].Pinned == nil || *rows[2].Pinned) {
				t.Fatalf("regular dialog=%+v", rows[2])
			}
		})
	}
}

func TestFolderPinContradictions(t *testing.T) {
	wrongFolder := chat(41)
	wrongFolder.Pinned = true
	wrongFolder.SetFolderID(1)
	pinned := chat(41)
	pinned.Pinned = true
	for _, tc := range []struct {
		name             string
		pinned, ordinary []tg.DialogClass
	}{
		{name: "pinned in both responses", pinned: []tg.DialogClass{pinned}, ordinary: []tg.DialogClass{chat(41)}},
		{name: "duplicated pinned", pinned: []tg.DialogClass{pinned, pinned}},
		{name: "explicit wrong folder", pinned: []tg.DialogClass{wrongFolder}},
		{name: "unpinned in pinned response", pinned: []tg.DialogClass{chat(41)}},
		{name: "pinned in regular response", ordinary: []tg.DialogClass{pinned}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rpc := dialogRPC{
				getPinnedDialogs: func(context.Context, *tg.MessagesGetPinnedDialogsRequest) (*tg.MessagesPeerDialogs, error) {
					return &tg.MessagesPeerDialogs{Dialogs: tc.pinned}, nil
				},
				getDialogs: func(context.Context, *tg.MessagesGetDialogsRequest) (tg.MessagesDialogsClass, error) {
					return &tg.MessagesDialogs{Dialogs: tc.ordinary}, nil
				},
			}
			got := readFolder(context.Background(), tg.NewClient(rpc), 0, 0)
			if got.err != nil || got.folder.Status != inventory.Partial || got.folder.Reason != inventory.Inconsistent || got.folder.Count != "1" {
				t.Fatalf("folder=%+v err=%v", got.folder, got.err)
			}
		})
	}
}

func TestFolderRPCFailures(t *testing.T) {
	pinnedErr := errors.New("synthetic pinned read failure")
	regularErr := errors.New("synthetic regular read failure")
	for _, tc := range []struct {
		name                  string
		pinnedErr, regularErr error
		wantFirstID           int64
		limit, wantCount      int
	}{
		{name: "keep regular rows after pinned failure", pinnedErr: pinnedErr, wantFirstID: 42, wantCount: 2},
		{name: "keep pinned rows after regular failure", regularErr: regularErr, wantFirstID: 41, wantCount: 1},
		{name: "keep both errors", pinnedErr: pinnedErr, regularErr: regularErr},
		{name: "limit with pinned failure", pinnedErr: pinnedErr, limit: 1, wantFirstID: 42, wantCount: 1},
		{name: "pinned timeout", pinnedErr: context.DeadlineExceeded, wantFirstID: 42, wantCount: 2},
		{name: "regular timeout", regularErr: context.DeadlineExceeded, wantFirstID: 41, wantCount: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pinned := chat(41)
			pinned.Pinned = true
			rpc := dialogRPC{
				getPinnedDialogs: func(context.Context, *tg.MessagesGetPinnedDialogsRequest) (*tg.MessagesPeerDialogs, error) {
					return &tg.MessagesPeerDialogs{Dialogs: []tg.DialogClass{pinned}}, tc.pinnedErr
				},
				getDialogs: func(context.Context, *tg.MessagesGetDialogsRequest) (tg.MessagesDialogsClass, error) {
					return &tg.MessagesDialogs{Dialogs: []tg.DialogClass{chat(42), chat(43)}}, tc.regularErr
				},
			}
			got := readFolder(context.Background(), tg.NewClient(rpc), 0, tc.limit)
			if got.folder.Status != inventory.Partial || got.folder.Reason != inventory.ReadError ||
				tc.pinnedErr != nil && !errors.Is(got.err, tc.pinnedErr) || tc.regularErr != nil && !errors.Is(got.err, tc.regularErr) {
				t.Fatalf("folder=%+v err=%v", got.folder, got.err)
			}
			rows := got.folder.Dialogs
			if len(rows) != tc.wantCount || len(rows) > 0 && rows[0].Key != dialogKey("chat", tc.wantFirstID) {
				t.Fatalf("rows=%+v", rows)
			}
		})
	}
}

type fakeConnection struct {
	api     *tg.Client
	owner   *tg.User
	selfErr error
}

func (f fakeConnection) Run(ctx context.Context, cb func(context.Context) error) error {
	return cb(ctx)
}
func (f fakeConnection) Self(context.Context) (*tg.User, error) { return f.owner, f.selfErr }
func (f fakeConnection) API() *tg.Client                        { return f.api }

func TestObserveIdentityAndFolderFailures(t *testing.T) {
	for _, scenario := range []string{
		"self error", "wrong owner", "archive error", "main error", "canceled", "canceled while reading pins",
		"placement conflict", "placement conflict over limit",
	} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			failed := errors.New("synthetic read error")
			calls, pinnedCalls := 0, 0
			fake := fakeConnection{owner: &tg.User{ID: 42}}
			if scenario == "self error" {
				fake.selfErr = failed
			}
			fake.api = tg.NewClient(dialogRPC{getDialogs: func(_ context.Context, req *tg.MessagesGetDialogsRequest) (tg.MessagesDialogsClass, error) {
				calls++
				if scenario == "archive error" && req.FolderID == 1 || scenario == "main error" && req.FolderID == 0 {
					return nil, failed
				}
				if scenario == "canceled" {
					cancel()
				}
				if scenario == "placement conflict" || scenario == "placement conflict over limit" {
					if req.FolderID == 1 {
						return &tg.MessagesDialogs{}, nil
					}
					if scenario == "placement conflict over limit" {
						return &tg.MessagesDialogs{Dialogs: []tg.DialogClass{chat(734), chat(733)}}, nil
					}
				}
				return &tg.MessagesDialogs{Dialogs: []tg.DialogClass{chat(733)}}, nil
			}, getPinnedDialogs: func(_ context.Context, req *tg.MessagesGetPinnedDialogsRequest) (*tg.MessagesPeerDialogs, error) {
				pinnedCalls++
				if scenario == "canceled while reading pins" {
					cancel()
					return nil, ctx.Err()
				}
				if req.FolderID == 1 && (scenario == "placement conflict" || scenario == "placement conflict over limit") {
					pinned := chat(733)
					pinned.Pinned = true
					pinned.SetFolderID(1)
					return &tg.MessagesPeerDialogs{Dialogs: []tg.DialogClass{pinned}}, nil
				}
				return &tg.MessagesPeerDialogs{}, nil
			}})
			opts := Options{ExpectedOwner: "42"}
			if scenario == "wrong owner" {
				opts.ExpectedOwner = "43"
			}
			if scenario == "placement conflict over limit" {
				opts.Limit = 1
			}
			o, err := observe(ctx, fake, opts, io.Discard)
			if scenario == "self error" || scenario == "wrong owner" {
				if err == nil || o != nil || calls != 0 || pinnedCalls != 0 {
					t.Fatalf("read dialogs without confirmed identity: %v %v, regular calls=%d pinned calls=%d", o, err, calls, pinnedCalls)
				}
				return
			}
			if err != nil || o == nil || o.OwnerUserID != "42" {
				t.Fatalf("observation = %v %v", o, err)
			}
			main, archive := o.Folders.Main, o.Folders.Archive
			switch scenario {
			case "archive error":
				if main.Status != inventory.Complete || archive.Reason != inventory.ReadError || calls != 2 {
					t.Fatalf("main=%+v archive=%+v", main, archive)
				}
			case "main error":
				if main.Reason != inventory.ReadError || archive.Status != inventory.Complete || calls != 2 {
					t.Fatalf("main=%+v archive=%+v", main, archive)
				}
			case "canceled":
				if main.Reason != inventory.ReadError || archive.Reason != inventory.NotStarted || calls != 1 {
					t.Fatalf("main=%+v archive=%+v", main, archive)
				}
			case "canceled while reading pins":
				if main.Reason != inventory.ReadError || archive.Reason != inventory.NotStarted || calls != 0 || pinnedCalls != 1 {
					t.Fatalf("main=%+v archive=%+v, regular calls=%d pinned calls=%d", main, archive, calls, pinnedCalls)
				}
			case "placement conflict":
				if main.Reason != inventory.Inconsistent || archive.Reason != inventory.Inconsistent ||
					len(main.Dialogs) != 1 || len(archive.Dialogs) != 1 || len(o.Summary().PlacementConflicts) != 1 {
					t.Fatalf("main=%+v archive=%+v", main, archive)
				}
			case "placement conflict over limit":
				if main.Reason != inventory.Limit || archive.Reason != inventory.Inconsistent || main.Count != "1" || archive.Count != "1" {
					t.Fatalf("main=%+v archive=%+v", main, archive)
				}
			}
		})
	}
}
