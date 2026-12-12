package archivefetch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

func TestPrivateFetchOwnerIsolationAndRepeat(t *testing.T) {
	ctx := t.Context()
	db := filepath.Join(t.TempDir(), "archive.sqlite")
	peer := &tg.PeerUser{UserID: channelID}
	window := archivedb.Window{From: "2026-01-01", To: "2026-01-01", Timezone: "UTC"}
	for _, owner := range []int64{101, 102} {
		account := fmt.Sprintf("sample-%d", owner)
		payload := fmt.Sprintf("fixture bytes for %d", owner)
		dialog, err := archivedb.NewDialogID(owner, peer.UserID)
		if err != nil {
			t.Fatal(err)
		}
		hash := owner + 1000
		var offsets []int
		var flipSender bool
		api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
			switch req := in.(type) {
			case *tg.MessagesGetPinnedDialogsRequest:
				if req.FolderID == 0 {
					page := out.(*tg.MessagesPeerDialogs)
					page.Dialogs = []tg.DialogClass{&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: peer.UserID}},
						&tg.Dialog{Peer: &tg.PeerChat{ChatID: peer.UserID}}}
				}
			case *tg.MessagesGetDialogsRequest:
				folder, present := req.GetFolderID()
				if !present || !req.ExcludePinned || req.OffsetID != 0 {
					t.Fatalf("unexpected dialog lookup: %v", req)
				}
				page := &tg.MessagesDialogs{Users: []tg.UserClass{&tg.User{ID: peer.UserID, AccessHash: hash}}}
				if folder == 1 {
					page.Dialogs = []tg.DialogClass{&tg.Dialog{Peer: peer}}
				}
				out.(*tg.MessagesDialogsBox).Dialogs = page
			case *tg.MessagesGetHistoryRequest:
				offsets = append(offsets, req.OffsetID)
				input, ok := req.Peer.(*tg.InputPeerUser)
				if !ok || input.UserID != peer.UserID || input.AccessHash != hash {
					t.Fatalf("history must use the selected session's user: %v", req.Peer)
				}
				page := &tg.MessagesMessagesSlice{Count: 5}
				switch req.OffsetID {
				case 0:
					if req.OffsetDate != sampleDayStart+86400 {
						t.Fatalf("unexpected end date: %d", req.OffsetDate)
					}
					outgoing := &tg.Message{ID: 43, Date: sampleDayStart + 10, PeerID: peer, Out: true,
						FromID: &tg.PeerUser{UserID: owner}, Message: account + " outgoing"}
					incoming := &tg.Message{ID: 42, Date: sampleDayStart, PeerID: peer, Message: account + " incoming",
						Media: &tg.MessageMediaDocument{Document: &tg.Document{ID: 91, AccessHash: hash, Size: int64(len(payload))}}}
					if flipSender {
						incoming.Out = true
					}
					page.Messages = []tg.MessageClass{&tg.Message{ID: 44, Date: sampleDayStart + 86400, PeerID: peer}, outgoing, incoming}
				case 42:
					if req.OffsetDate != 0 {
						t.Fatalf("date used alongside ID cursor: %v", req)
					}
					page.Messages = []tg.MessageClass{&tg.MessageService{ID: 41, Date: sampleDayStart, PeerID: peer},
						&tg.Message{ID: 40, Date: sampleDayStart - 1, PeerID: peer}}
				default:
					t.Fatalf("unexpected history page: %v", req)
				}
				out.(*tg.MessagesMessagesBox).Messages = page
			case *tg.UploadGetFileRequest:
				loc, ok := req.Location.(*tg.InputDocumentFileLocation)
				if !ok || loc.ID != 91 || loc.AccessHash != hash || req.Offset != 0 {
					t.Fatalf("unexpected download: %v", req)
				}
				out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: []byte(payload)}
			default:
				t.Fatalf("unexpected RPC %T", req)
			}
			return nil
		}))
		opts := Options{DB: db, Account: account, ExpectedOwner: strconv.FormatInt(owner, 10), PeerType: "user", PeerID: "725",
			From: window.From, To: window.To, Timezone: window.Timezone}
		run := fakeArchiveSession(api, owner)
		var original archivedb.View
		for i := range 2 {
			offsets = nil
			result, err := fetch(ctx, opts, run)
			if err != nil || result.DialogID != dialog || result.ChannelID != 0 || result.Source != "gotd" ||
				result.Messages != 2 || result.SkippedService != 1 || result.StoredFiles != 1 || !slices.Equal(offsets, []int{0, 42}) {
				t.Fatalf("fetch %s = %+v, %v; offsets %v", dialog, result, err, offsets)
			}
			view, err := archivedb.ShowDialog(ctx, db, dialog)
			if err != nil || view.DialogID != dialog || len(view.Messages) != 2 {
				t.Fatalf("view %s = %+v, %v", dialog, view, err)
			}
			if i == 0 {
				original = view
			} else if !reflect.DeepEqual(view, original) {
				t.Fatalf("repeat changed saved history for %s", dialog)
			}
		}
		flipSender = true
		if _, err := fetch(ctx, opts, run); err == nil || !strings.Contains(err.Error(), "conflicts with an earlier observation") {
			t.Fatalf("replayed message with a different sender: %v", err)
		}
		report, err := archivedb.Coverage(ctx, db, archivedb.CoverageOptions{DialogID: dialog, Window: window})
		if err != nil || len(report.Observations) != 2 || len(report.Interrupted) != 1 || report.Days[0].Status != "confirmed" {
			t.Fatalf("coverage %s = %+v, %v", dialog, report, err)
		}
		for _, o := range report.Observations {
			if o.DialogID != dialog || o.OwnerID != owner || o.Account != account || o.Outcome != "complete" {
				t.Fatalf("inconsistent attempt: %+v", o)
			}
		}
	}

	for _, owner := range []int64{101, 102} {
		dialog, err := archivedb.NewDialogID(owner, peer.UserID)
		if err != nil {
			t.Fatal(err)
		}
		thread, err := archivedb.ContextDialog(ctx, db, dialog, 42, 1, 1)
		if err != nil || thread.DialogID != dialog || thread.PostURL != "" || len(thread.Before) != 0 || len(thread.After) != 1 {
			t.Fatalf("context %s = %+v, %v", dialog, thread, err)
		}
		account := fmt.Sprintf("sample-%d", owner)
		for _, tc := range []struct {
			message archivedb.Message
			id      int64
			dir     string
			sender  int64
		}{
			{thread.Target, 42, "incoming", peer.UserID},
			{thread.After[0], 43, "outgoing", owner},
		} {
			m := tc.message
			want := archivedb.UserProvenance{OwnerID: owner, ParticipantID: peer.UserID, SenderID: tc.sender, Direction: tc.dir}
			if m.ID != tc.id || m.Text != account+" "+tc.dir || len(m.Observations) != 1 ||
				m.Observations[0].Source != "gotd" || m.Observations[0].Provenance == nil || *m.Observations[0].Provenance != want {
				t.Fatalf("message %s/%d = %+v", dialog, tc.id, m)
			}
		}
		hits, err := archivedb.Search(ctx, db, archivedb.SearchOptions{DialogID: dialog, Query: "incoming", Limit: 5})
		if err != nil || len(hits.Matches) != 1 || hits.Matches[0].DialogID != dialog ||
			!hits.Matches[0].Extractable || !reflect.DeepEqual(hits.Matches[0].Provenance, thread.Target.Observations[0].Provenance) {
			t.Fatalf("search %s = %+v, %v", dialog, hits, err)
		}
		var data bytes.Buffer
		if err := archivedb.ExtractDialog(ctx, db, dialog, 42, &data); err != nil || data.String() != fmt.Sprintf("fixture bytes for %d", owner) {
			t.Fatalf("extraction %s = %q, %v", dialog, &data, err)
		}
	}
	hits, err := archivedb.Search(ctx, db, archivedb.SearchOptions{Query: "incoming", Limit: 5})
	if err != nil || len(hits.Matches) != 0 {
		t.Fatalf("unscoped search returned private history: %+v, %v", hits, err)
	}
}

func TestPrivateFetchEmptyUnavailableAndInconsistent(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome string
		wantErr string
		denied  bool
		history int
	}{
		{name: "empty", outcome: "empty", history: 1},
		{name: "absent", outcome: "absent", wantErr: "is absent from", denied: true},
		{name: "access denied", outcome: "access_denied", wantErr: "FROZEN_PARTICIPANT_MISSING", denied: true, history: 2},
		{name: "wrong owner", wantErr: "owner does not match"},
		{name: "wrong peer", outcome: "failed", wantErr: "inconsistent message order or identity", history: 2},
		{name: "wrong sender", outcome: "failed", wantErr: "inconsistent sender", history: 2},
		{name: "wrong sender type", outcome: "failed", wantErr: "inconsistent sender", history: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const owner = int64(101)
			db := filepath.Join(t.TempDir(), "archive.sqlite")
			opts := Options{DB: db, Account: "sample", ExpectedOwner: "101", PeerType: "user", PeerID: "725",
				From: "2026-01-01", To: "2026-01-01", Timezone: "UTC"}
			peer := &tg.PeerUser{UserID: channelID}
			historyCalls := 0
			api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
				if tc.name == "wrong owner" {
					t.Fatalf("RPC before verifying owner: %T", in)
				}
				switch req := in.(type) {
				case *tg.MessagesGetPinnedDialogsRequest:
					if tc.name != "absent" {
						page := out.(*tg.MessagesPeerDialogs)
						page.Dialogs = []tg.DialogClass{&tg.Dialog{Peer: peer}}
						page.Users = []tg.UserClass{&tg.User{ID: peer.UserID, AccessHash: 21}}
					}
				case *tg.MessagesGetDialogsRequest:
					out.(*tg.MessagesDialogsBox).Dialogs = &tg.MessagesDialogs{
						Dialogs: []tg.DialogClass{&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: peer.UserID}}},
						Users:   []tg.UserClass{&tg.User{ID: peer.UserID, AccessHash: 21}},
					}
				case *tg.MessagesGetHistoryRequest:
					historyCalls++
					box := out.(*tg.MessagesMessagesBox)
					page := &tg.MessagesMessages{}
					box.Messages = page
					if tc.name == "empty" {
						return nil
					}
					if req.OffsetID == 0 {
						page.Messages = []tg.MessageClass{&tg.Message{ID: 42, Date: sampleDayStart, PeerID: peer, Message: "staged"}}
						return nil
					}
					msg := &tg.Message{ID: 41, Date: sampleDayStart, PeerID: peer}
					switch tc.name {
					case "access denied":
						return tgerr.New(400, "FROZEN_PARTICIPANT_MISSING")
					case "wrong peer":
						msg.PeerID = &tg.PeerChat{ChatID: peer.UserID}
					case "wrong sender":
						msg.FromID = &tg.PeerUser{UserID: owner}
					case "wrong sender type":
						msg.FromID = &tg.PeerChannel{ChannelID: peer.UserID}
					default:
						t.Fatalf("unexpected history read: %v", req)
					}
					page.Messages = []tg.MessageClass{msg}
				default:
					t.Fatalf("unexpected RPC %T", req)
				}
				return nil
			}))
			verifiedOwner := owner
			if tc.name == "wrong owner" {
				verifiedOwner++
			}
			result, err := fetch(t.Context(), opts, fakeArchiveSession(api, verifiedOwner))
			if (err != nil) != (tc.wantErr != "") || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) ||
				errors.Is(err, ErrAccessDenied) != tc.denied || historyCalls != tc.history {
				t.Fatalf("fetch = %+v, %v; history calls=%d", result, err, historyCalls)
			}
			if tc.name == "wrong owner" {
				if _, statErr := os.Stat(db); !errors.Is(err, gotdconfig.ErrOwnerMismatch) || !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("owner mismatch touched archive: %v, %v", err, statErr)
				}
				return
			}
			scope := opts.coverage(0, owner)
			scope.DialogID = "user:101:725"
			report, err := archivedb.Coverage(t.Context(), db, scope)
			if err != nil || len(report.Days) != 1 {
				t.Fatalf("coverage = %+v, %v", report, err)
			}
			attempts := report.Observations
			if tc.outcome == "failed" {
				attempts = report.Interrupted
			}
			empty := tc.outcome == "empty"
			if len(attempts) != 1 || attempts[0].Outcome != tc.outcome || (report.Days[0].Status == "confirmed") != empty {
				t.Fatalf("coverage = %+v, want %s", report, tc.outcome)
			}
			view, err := archivedb.ShowDialog(t.Context(), db, scope.DialogID)
			if empty {
				if err != nil || result.Messages != 0 || result.DialogID != scope.DialogID || len(view.Messages) != 0 {
					t.Fatalf("empty fetch showed %+v, %v", view, err)
				}
			} else if err == nil {
				t.Fatalf("unsuccessful fetch published history: %+v", view)
			}
		})
	}
}

func TestPrivateFetchSavedMessages(t *testing.T) {
	const owner = int64(101)
	api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		req, ok := in.(*tg.MessagesGetHistoryRequest)
		if !ok {
			t.Fatalf("unexpected RPC %T", in)
		}
		if _, ok := req.Peer.(*tg.InputPeerSelf); !ok {
			t.Fatalf("wanted InputPeerSelf, got %T", req.Peer)
		}
		page := &tg.MessagesMessages{}
		if req.OffsetID == 0 {
			page.Messages = []tg.MessageClass{&tg.Message{ID: 42, Date: sampleDayStart,
				PeerID: &tg.PeerUser{UserID: owner}, SavedPeerID: &tg.PeerChannel{ChannelID: 725}}}
		}
		out.(*tg.MessagesMessagesBox).Messages = page
		return nil
	}))
	opts := Options{DB: filepath.Join(t.TempDir(), "archive.sqlite"), Account: "sample", ExpectedOwner: "101",
		PeerType: "user", PeerID: "101", From: "2026-01-01", To: "2026-01-01", Timezone: "UTC"}
	result, err := fetch(t.Context(), opts, fakeArchiveSession(api, owner))
	if err != nil || result.DialogID != "user:101:101" || result.Messages != 1 {
		t.Fatalf("Saved Messages fetch = %+v, %v", result, err)
	}
	view, err := archivedb.ShowDialog(t.Context(), opts.DB, result.DialogID)
	if err != nil || len(view.Messages) != 1 || len(view.Messages[0].Observations) != 1 {
		t.Fatalf("Saved Messages view = %+v, %v", view, err)
	}
	want := archivedb.UserProvenance{OwnerID: owner, ParticipantID: owner, SenderID: owner, Direction: "outgoing"}
	if got := view.Messages[0].Observations[0].Provenance; got == nil || *got != want {
		t.Fatalf("Saved Messages provenance = %+v, want %+v", got, want)
	}
}
