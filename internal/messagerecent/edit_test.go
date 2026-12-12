package messagerecent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

const (
	editTestID      = 42
	editTestOld     = "Before\nточно"
	editTestNew     = "After\nточно"
	editTestInput   = `{"expected_old_text":"Before\nточно","replacement_text":"After\nточно"}`
	editTestHash    = 90807060
	editTestPrivate = "synthetic private setting"
)

func testEditOptions(t *testing.T, peerID string) EditOptions {
	t.Helper()
	return EditOptions{
		Account: "sample", ExpectedOwner: "101", PeerType: "user", PeerID: peerID, MessageID: "42",
		PlanPath: filepath.Join(t.TempDir(), "edit-plan"), Config: editTestPrivate, Proxy: editTestPrivate,
	}
}

func callEdit(t *testing.T, opts EditOptions, input io.Reader, connect sendConnection, status, reason string) *EditResult {
	t.Helper()
	result, err := edit(t.Context(), opts, input, connect)
	if err != nil || result == nil || result.Status != status || result.Reason != reason || result.MessageID != editTestID {
		t.Fatalf("want %s/%s for ID %d, result=%+v err=%v", status, reason, editTestID, result, err)
	}
	return result
}

func previewForEdit(t *testing.T, opts *EditOptions, connect sendConnection) *EditResult {
	t.Helper()
	result := callEdit(t, *opts, strings.NewReader(editTestInput), connect, "preview", "")
	opts.Confirmation = result.Confirmation
	return result
}

func checkEditRead(req *tg.MessagesGetMessagesRequest) error {
	if len(req.ID) == 1 {
		if id, ok := req.ID[0].(*tg.InputMessageID); ok && id.ID == editTestID {
			return nil
		}
	}
	return errors.New("edit read did not request the exact message ID")
}

func editRow(peer int64, text string) tg.Message {
	return tg.Message{ID: editTestID, PeerID: &tg.PeerUser{UserID: peer}, Out: peer != 101, Message: text}
}

type editFixture struct {
	t            *testing.T
	peer         int64
	rows         map[int]tg.Message
	reads, edits int
	editErr      error
	apply        bool
}

func newEditFixture(t *testing.T, peer int64) *editFixture {
	t.Helper()
	other := editRow(peer, editTestNew) // A matching replacement at a different ID is irrelevant.
	other.ID++
	return &editFixture{t: t, peer: peer, apply: true, rows: map[int]tg.Message{
		editTestID: editRow(peer, editTestOld), other.ID: other,
	}}
}

func (f *editFixture) connection(opts *EditOptions, owner int64) sendConnection {
	return testSendConnection(owner, func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		switch req := in.(type) {
		case *tg.MessagesGetPinnedDialogsRequest:
			if f.peer == 101 || req.FolderID != 0 {
				f.t.Fatalf("unexpected dialog lookup: %+v", req)
			}
			page := out.(*tg.MessagesPeerDialogs)
			page.Dialogs = []tg.DialogClass{&tg.Dialog{Peer: &tg.PeerUser{UserID: f.peer}}}
			page.Users = []tg.UserClass{&tg.User{ID: f.peer, AccessHash: editTestHash}}
		case *tg.MessagesGetMessagesRequest:
			if err := checkEditRead(req); err != nil {
				f.t.Fatal(err)
			}
			f.reads++
			var row tg.MessageClass = &tg.MessageEmpty{ID: editTestID}
			if message, ok := f.rows[editTestID]; ok {
				row = &message
			}
			out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessages{Messages: []tg.MessageClass{row}}
		case *tg.MessagesEditMessageRequest:
			message, hasMessage := req.GetMessage()
			if req.ID != editTestID || !hasMessage || message != editTestNew || !req.NoWebpage ||
				req.Media != nil || req.ReplyMarkup != nil || len(req.Entities) != 0 || req.ScheduleDate != 0 {
				f.t.Fatalf("unexpected edit request: %+v", req)
			}
			switch p := req.Peer.(type) {
			case *tg.InputPeerSelf:
				if f.peer != 101 {
					f.t.Fatal("unexpected Saved Messages peer")
				}
			case *tg.InputPeerUser:
				if p.UserID != f.peer || p.AccessHash != editTestHash || f.peer == 101 {
					f.t.Fatalf("unexpected user peer: %+v", p)
				}
			default:
				f.t.Fatalf("unexpected peer: %T", p)
			}
			data, err := os.ReadFile(filepath.Join(opts.PlanPath, sendIntentFile))
			if err != nil || !strings.Contains(string(data), opts.Confirmation) {
				f.t.Fatalf("edit invoked without its recorded intent: %v", err)
			}
			f.edits++
			if f.apply {
				row := f.rows[req.ID]
				row.Message = message
				f.rows[req.ID] = row
			}
			out.(*tg.UpdatesBox).Updates = &tg.UpdatesTooLong{}
			return f.editErr
		default:
			f.t.Fatalf("unexpected RPC: %T", in)
		}
		return nil
	})
}

func TestEditConfirmsSameIDAndReadsOnReplay(t *testing.T) {
	for _, tc := range []struct {
		name string
		peer int64
		flag string
		err  error
	}{
		{"private", 202, "202", nil},
		{"saved after lost response", 101, "101", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := testEditOptions(t, tc.flag)
			f := newEditFixture(t, tc.peer)
			f.editErr = tc.err
			other := f.rows[editTestID+1]
			connect := f.connection(&opts, 101)
			preview := previewForEdit(t, &opts, connect)
			if preview.SavedMessages != (tc.peer == 101) || preview.OwnerUserID != "101" || f.reads != 1 || f.edits != 0 {
				t.Fatalf("bad preview: %+v reads=%d edits=%d", preview, f.reads, f.edits)
			}
			root, err := planfile.Open(opts.PlanPath)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			var plan editPlan
			if digest, err := planfile.Read(root, sendPlanFile, &plan); err != nil || digest != opts.Confirmation ||
				plan.ExpectedOld != editTestOld || plan.Replacement != editTestNew || plan.Peer.ID != tc.peer {
				t.Fatalf("invalid stored plan: %+v err=%v", plan, err)
			}
			confirm := callEdit(t, opts, nil, connect, "confirmed", "")
			callEdit(t, opts, nil, connect, "confirmed", "")
			if f.reads != 4 || f.edits != 1 || f.rows[editTestID].ID != editTestID || f.rows[editTestID].Message != editTestNew ||
				f.rows[editTestID+1].Message != other.Message || f.rows[editTestID+1].ID != other.ID || len(f.rows) != 2 {
				t.Fatalf("reads=%d edits=%d rows=%+v", f.reads, f.edits, f.rows)
			}
			for _, result := range []*EditResult{preview, confirm} {
				data, err := json.Marshal(result)
				if err != nil || strings.Contains(string(data), "точно") || strings.Contains(string(data), editTestPrivate) ||
					strings.Contains(string(data), "90807060") {
					t.Fatalf("unexpected command output: %s (%v)", data, err)
				}
			}
			for _, name := range []string{sendPlanFile, sendIntentFile} {
				info, err := root.Stat(name)
				if err != nil || info.Mode().Perm()&0077 != 0 {
					t.Fatalf("record %s is not private: %v (%v)", name, info, err)
				}
			}
			f.rows[editTestID] = editRow(tc.peer, "Later edit")
			callEdit(t, opts, nil, connect, "uncertain", "replacement_not_observed")
			if f.edits != 1 {
				t.Fatal("replay overwrote a later edit")
			}
		})
	}
}

func TestEditRejectsTargetChangesBeforeWriting(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		change       func(*tg.Message)
	}{
		{"stale", "stale_text", func(m *tg.Message) { m.Message = "Changed after preview" }},
		{"wrong ID", "unexpected_message_response", func(m *tg.Message) { m.ID++ }},
		{"wrong peer", "message_peer_mismatch", func(m *tg.Message) { m.PeerID = &tg.PeerChat{ChatID: 202} }},
		{"wrong author", "message_author_mismatch", func(m *tg.Message) { m.FromID = &tg.PeerUser{UserID: 202} }},
		{"incoming", "message_author_mismatch", func(m *tg.Message) { m.Out = false }},
		{"media", "unsupported_message", func(m *tg.Message) { m.Media = &tg.MessageMediaPhoto{} }},
		{"forward", "unsupported_message", func(m *tg.Message) { m.SetFwdFrom(tg.MessageFwdHeader{}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := testEditOptions(t, "202")
			f := newEditFixture(t, 202)
			connect := f.connection(&opts, 101)
			previewForEdit(t, &opts, connect)
			row := f.rows[editTestID]
			tc.change(&row)
			f.rows[editTestID] = row
			callEdit(t, opts, nil, connect, "refused", tc.reason)
			if _, err := os.Stat(filepath.Join(opts.PlanPath, sendIntentFile)); !errors.Is(err, os.ErrNotExist) || f.edits != 0 {
				t.Fatalf("failed preflight wrote an intent or invoked edit: edits=%d err=%v", f.edits, err)
			}
		})
	}
}

func TestEditBindsOwnerAndPlan(t *testing.T) {
	opts := testEditOptions(t, "101")
	f := newEditFixture(t, 101)
	wrongOwner := f.connection(&opts, 102)
	callEdit(t, opts, strings.NewReader(editTestInput), wrongOwner, "refused", "owner_mismatch")
	previewForEdit(t, &opts, f.connection(&opts, 101))
	callEdit(t, opts, nil, wrongOwner, "refused", "owner_mismatch")
	changed := opts
	changed.PeerID = "202"
	callEdit(t, changed, nil, noSendConnection(t), "refused", "plan_mismatch")
	changed = opts
	changed.Confirmation = strings.Repeat("0", 64)
	callEdit(t, changed, nil, noSendConnection(t), "refused", "confirmation_mismatch")
	if f.reads != 1 || f.edits != 0 {
		t.Fatalf("binding failure accessed the target: reads=%d edits=%d", f.reads, f.edits)
	}
}

func TestEditReadsAfterRefusalOrUnknownResponse(t *testing.T) {
	for _, tc := range []struct {
		status, reason string
		err            error
		wait           int64
	}{
		{"refused", "access_denied", tgerr.New(403, "MESSAGE_AUTHOR_REQUIRED"), 0},
		{"refused", "edit_window_expired", tgerr.New(400, "MESSAGE_EDIT_TIME_EXPIRED"), 0},
		{"refused", "flood_wait", tgerr.New(420, "FLOOD_WAIT_60"), 60},
		{"uncertain", "replacement_not_observed", tgerr.New(500, "MSG_WAIT_FAILED"), 0},
		{"uncertain", "replacement_not_observed", nil, 0},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			opts := testEditOptions(t, "101")
			f := newEditFixture(t, 101)
			f.apply, f.editErr = false, tc.err
			connect := f.connection(&opts, 101)
			previewForEdit(t, &opts, connect)
			for range 2 {
				result := callEdit(t, opts, nil, connect, tc.status, tc.reason)
				if result.RetryAfterSecs != tc.wait {
					t.Fatalf("incorrect wait: %+v", result)
				}
			}
			if f.edits != 1 || f.reads != 4 || f.rows[editTestID].Message != editTestOld {
				t.Fatalf("edits=%d reads=%d target=%+v", f.edits, f.reads, f.rows[editTestID])
			}
		})
	}
}

func TestEditCrashIntentAllowsOnlyReadback(t *testing.T) {
	opts := testEditOptions(t, "101")
	f := newEditFixture(t, 101)
	connect := f.connection(&opts, 101)
	previewForEdit(t, &opts, connect)
	root, err := planfile.Open(opts.PlanPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := planfile.Write(root, sendIntentFile, editIntent{Confirmation: opts.Confirmation}); err != nil {
		t.Fatal(err)
	}
	callEdit(t, opts, nil, connect, "uncertain", "replacement_not_observed")
	f.rows[editTestID] = editRow(202, editTestNew)
	callEdit(t, opts, nil, connect, "uncertain", "message_peer_mismatch")
	f.rows[editTestID] = editRow(101, editTestNew)
	callEdit(t, opts, nil, connect, "confirmed", "")
	if f.edits != 0 || f.reads != 4 {
		t.Fatalf("edits=%d reads=%d", f.edits, f.reads)
	}
}

func TestEditConcurrentConfirmationClaimsOnlyOnce(t *testing.T) {
	opts := testEditOptions(t, "101")
	var reads, edits atomic.Int32
	var applied atomic.Bool
	ready, release := make(chan struct{}, 2), make(chan struct{})
	connect := testSendConnection(101, func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
		switch req := in.(type) {
		case *tg.MessagesGetMessagesRequest:
			if err := checkEditRead(req); err != nil {
				return err
			}
			row := editRow(101, editTestOld)
			if n := reads.Add(1); n == 2 || n == 3 {
				ready <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			} else if applied.Load() {
				row.Message = editTestNew
			}
			out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessages{Messages: []tg.MessageClass{&row}}
		case *tg.MessagesEditMessageRequest:
			edits.Add(1)
			applied.Store(true)
		default:
			return errors.New("unexpected RPC")
		}
		return nil
	})
	previewForEdit(t, &opts, connect)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	type outcome struct {
		result *EditResult
		err    error
	}
	done := make(chan outcome, 2)
	for range 2 {
		go func() {
			result, err := edit(ctx, opts, nil, connect)
			done <- outcome{result, err}
		}()
	}
	for range 2 {
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal("both confirmations did not reach preflight")
		}
	}
	close(release)
	for range 2 {
		select {
		case got := <-done:
			if got.err != nil || got.result == nil || (got.result.Status != "confirmed" && got.result.Status != "uncertain") {
				t.Fatalf("result=%+v err=%v", got.result, got.err)
			}
		case <-ctx.Done():
			t.Fatal("confirmation did not complete")
		}
	}
	callEdit(t, opts, nil, connect, "confirmed", "")
	if edits.Load() != 1 || reads.Load() != 6 {
		t.Fatalf("edits=%d reads=%d", edits.Load(), reads.Load())
	}
}
