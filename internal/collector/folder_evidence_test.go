package collector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/gotd/td/telegram/message/peer"
	"github.com/gotd/td/telegram/query/dialogs"
	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
)

// Reproduce both losses before storage: different unread causes produce the
// same v1 result, and a scanned nonmember leaves no row in that result.
func TestFolderEvidenceLossInV1Projection(t *testing.T) {
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	project := func(count int, mark bool) []byte {
		t.Helper()
		wire := &tg.Dialog{Peer: &tg.PeerChat{ChatID: 7}, UnreadCount: count, UnreadMark: mark}
		row := inventory.Dialog{Key: dialogKey("chat", 7), Kind: "group"}
		facts := dialogFacts(dialogs.Elem{Dialog: wire, Entities: peer.EntitiesFromResult(&tg.MessagesDialogs{})}, row, new(false), at)
		discarded := folderinventory.Dialog{Member: folderinventory.Member{Key: dialogKey("user", 8)}, Category: folderinventory.NonContact}
		scan := &folderinventory.DialogScan{Main: folderinventory.ScanStatus{Status: inventory.Complete}, Archive: folderinventory.ScanStatus{Status: inventory.Complete}}
		snapshot := folderinventory.Evaluate([]folderinventory.Folder{{ID: 2, Kind: "ordinary", Rules: folderinventory.Rules{Groups: true, ExcludeRead: true}}}, scan,
			map[inventory.Key]folderinventory.Dialog{row.Key: facts, discarded.Key: discarded}, at)
		if len(snapshot.Folders[0].Members) != 1 || snapshot.Folders[0].Members[0].Key != row.Key {
			t.Fatalf("unexpected synthetic membership: %+v", snapshot)
		}
		payload, err := json.Marshal(snapshot)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(payload, []byte(`"peer_id":"8"`)) || bytes.Contains(payload, []byte(`"unread_count"`)) || bytes.Contains(payload, []byte(`"unread_mark"`)) {
			t.Fatalf("v1 projection unexpectedly retains scan inputs: %s", payload)
		}
		return payload
	}
	if !bytes.Equal(project(1, false), project(0, true)) {
		t.Fatal("synthetic count and manual mark should be indistinguishable in v1")
	}
}

func TestFolderEvidenceRawInputsAndCategoryProof(t *testing.T) {
	for _, scenario := range []struct {
		name     string
		wire     *tg.Dialog
		users    []tg.UserClass
		chats    []tg.ChatClass
		category *string
	}{
		{"contact", &tg.Dialog{Peer: &tg.PeerUser{UserID: 7}}, []tg.UserClass{&tg.User{ID: 7, Contact: true}}, nil, new("contact")},
		{"noncontact", &tg.Dialog{Peer: &tg.PeerUser{UserID: 7}}, []tg.UserClass{&tg.User{ID: 7}}, nil, new("non_contact")},
		{"bot", &tg.Dialog{Peer: &tg.PeerUser{UserID: 7}}, []tg.UserClass{&tg.User{ID: 7, Min: true, Bot: true}}, nil, new("bot")},
		{"min user", &tg.Dialog{Peer: &tg.PeerUser{UserID: 7}}, []tg.UserClass{&tg.User{ID: 7, Min: true}}, nil, nil},
		{"no user", &tg.Dialog{Peer: &tg.PeerUser{UserID: 7}}, nil, nil, nil},
		{"group", chat(7), nil, []tg.ChatClass{&tg.Chat{ID: 7}}, new("group")},
		{"forbidden group", chat(7), nil, []tg.ChatClass{&tg.ChatForbidden{ID: 7}}, new("group")},
		{"missing group metadata", chat(7), nil, nil, nil},
		{"supergroup", &tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 7}}, nil, []tg.ChatClass{&tg.Channel{ID: 7, Megagroup: true}}, new("group")},
		{"broadcast", &tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 7}}, nil, []tg.ChatClass{&tg.Channel{ID: 7, Broadcast: true}}, new("broadcast")},
		{"unknown channel", &tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 7}}, nil, nil, nil},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			page := &tg.MessagesDialogs{Users: scenario.users, Chats: scenario.chats}
			elem := dialogs.Elem{Dialog: scenario.wire, Entities: peer.EntitiesFromResult(page)}
			row, ok := mapDialog(elem, forbiddenChats(page.MapChats()), time.Unix(100, 0))
			if !ok {
				t.Fatal("synthetic dialog rejected")
			}
			fact := dialogFacts(elem, row, new(false), time.Unix(100, 0)).Facts
			if !reflect.DeepEqual(fact.Category, scenario.category) || fact.Muted != nil || fact.UnreadCount == nil || *fact.UnreadCount != 0 ||
				fact.UnreadMark == nil || *fact.UnreadMark || fact.Mention == nil || *fact.Mention {
				t.Fatalf("proof/absence/false/zero lost: %+v", fact)
			}
			scenario.wire.UnreadCount = -1
			scenario.wire.UnreadMentionsCount = -1
			scenario.wire.UnreadMark = true
			scenario.wire.NotifySettings.SetMuteUntil(0)
			row, _ = mapDialog(elem, nil, time.Unix(100, 0))
			fact = dialogFacts(elem, row, nil, time.Unix(100, 0)).Facts
			if fact.UnreadCount != nil || fact.Mention != nil || fact.Archived != nil || fact.UnreadMark == nil || !*fact.UnreadMark || fact.Muted == nil || *fact.Muted {
				t.Fatalf("raw mark or absence collapsed: %+v", fact)
			}
			// Store the mute state evaluated at collection, without an expiry that
			// could be re-evaluated at the time of a later offline read.
			scenario.wire.NotifySettings.SetMuteUntil(101)
			row, _ = mapDialog(elem, nil, time.Unix(100, 0))
			fact = dialogFacts(elem, row, new(true), time.Unix(100, 0)).Facts
			if fact.Muted == nil || !*fact.Muted {
				t.Fatal("observed mute not retained")
			}
		})
	}
}

func TestFolderEvidenceCollectRetainsAllScanKeys(t *testing.T) {
	for _, scenario := range []string{"complete", "partial", "folder id conflict", "empty", "unavailable"} {
		t.Run(scenario, func(t *testing.T) {
			filters := []tg.DialogFilterClass{&tg.DialogFilter{ID: 2, Groups: true, IncludePeers: []tg.InputPeerClass{&tg.InputPeerChat{ChatID: 7}}}}
			if scenario == "unavailable" {
				filters = nil
			}
			rpc := dialogRPC{filters: &tg.MessagesDialogFilters{Filters: filters},
				getDialogs: func(_ context.Context, req *tg.MessagesGetDialogsRequest) (tg.MessagesDialogsClass, error) {
					if scenario == "unavailable" {
						t.Fatal("unneeded scan")
					}
					if req.FolderID == 1 {
						if scenario == "partial" {
							return nil, errors.New("synthetic archive failure")
						}
						return &tg.MessagesDialogs{}, nil
					}
					if scenario == "empty" {
						return &tg.MessagesDialogs{}, nil
					}
					basic := chat(7)
					if scenario == "folder id conflict" {
						basic.SetFolderID(1) // response contradicts the main-list request
					}
					return &tg.MessagesDialogs{
						Dialogs: []tg.DialogClass{basic, &tg.Dialog{Peer: &tg.PeerUser{UserID: 7}, UnreadMark: true}, &tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 7}}},
						Users:   []tg.UserClass{&tg.User{ID: 7}}, Chats: []tg.ChatClass{&tg.Chat{ID: 7}},
					}, nil
				}}
			conn := fakeConnection{api: tg.NewClient(rpc), owner: &tg.User{ID: 101}}
			_, snapshot, err := observeFolders(t.Context(), conn, "101", io.Discard)
			if err != nil || snapshot == nil || snapshot.Evidence == nil {
				t.Fatalf("observation: %+v, %v", snapshot, err)
			}
			e := snapshot.Evidence
			wantScope, wantFacts := scenario, 3
			if scenario == "empty" {
				wantScope = "complete"
			}
			if scenario == "folder id conflict" {
				wantScope = "partial"
			}
			if scenario == "empty" || scenario == "unavailable" {
				wantFacts = 0
			}
			if e.Scope != wantScope || len(e.Facts) != wantFacts || e.Validate("101", *snapshot) != nil {
				t.Fatalf("scan retention: %+v", e)
			}
			if scenario == "folder id conflict" && (e.Facts[1].Archived != nil || !slices.Contains(e.Facts[1].Conflicts, "archived")) {
				t.Fatalf("contradictory folder ID established placement: %+v", e.Facts[1])
			}
			if scenario == "complete" || scenario == "partial" {
				if len(snapshot.Folders[0].Members) != 1 || snapshot.Folders[0].Members[0].PeerType != "chat" {
					t.Fatal("synthetic nonmembers unexpectedly joined the folder")
				}
				if e.Facts[2].PeerType != "user" || e.Facts[2].UnreadMark == nil || !*e.Facts[2].UnreadMark || *e.Facts[2].UnreadCount != 0 {
					t.Fatalf("manual mark/count not retained for a nonmember: %+v", e.Facts)
				}
			}
		})
	}
}

func TestFolderEvidenceCollectConflictingPages(t *testing.T) {
	rpc := dialogRPC{filters: &tg.MessagesDialogFilters{Filters: []tg.DialogFilterClass{&tg.DialogFilter{ID: 2, Groups: true}}},
		getPinnedDialogs: func(_ context.Context, req *tg.MessagesGetPinnedDialogsRequest) (*tg.MessagesPeerDialogs, error) {
			if req.FolderID != 0 {
				return &tg.MessagesPeerDialogs{}, nil
			}
			d := chat(7)
			d.Pinned, d.UnreadCount = true, 1
			return &tg.MessagesPeerDialogs{Dialogs: []tg.DialogClass{d}, Chats: []tg.ChatClass{&tg.Chat{ID: 7}}}, nil
		},
		getDialogs: func(_ context.Context, req *tg.MessagesGetDialogsRequest) (tg.MessagesDialogsClass, error) {
			d := chat(7)
			d.UnreadCount = 2 - req.FolderID // third sighting repeats the first value
			return &tg.MessagesDialogs{Dialogs: []tg.DialogClass{d}, Chats: []tg.ChatClass{&tg.Chat{ID: 7}}}, nil
		}}
	conn := fakeConnection{api: tg.NewClient(rpc), owner: &tg.User{ID: 101}}
	_, snapshot, err := observeFolders(t.Context(), conn, "101", io.Discard)
	if err != nil || snapshot == nil || snapshot.Evidence == nil || len(snapshot.Evidence.Facts) != 1 {
		t.Fatalf("observation: %+v, %v", snapshot, err)
	}
	fact := snapshot.Evidence.Facts[0]
	if snapshot.Evidence.Scope != "partial" || fact.Archived != nil || fact.UnreadCount != nil ||
		!slices.Contains(fact.Conflicts, "archived") || !slices.Contains(fact.Conflicts, "unread_count") {
		t.Fatalf("page conflict overwritten by another page: %+v", fact)
	}
	if err := snapshot.Evidence.Validate("101", *snapshot); err != nil {
		t.Fatal(err)
	}
}
