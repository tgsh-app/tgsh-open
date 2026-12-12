package messagerecent

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

const syntheticText = "Проверка\nsecond line"

func testSendOptions(t *testing.T, peer string) SendOptions {
	t.Helper()
	return SendOptions{
		Account: "sample", ExpectedOwner: "101", PeerType: "user", PeerID: peer,
		PlanPath: filepath.Join(t.TempDir(), "send-plan"), Config: "synthetic-config",
		Proxy: "synthetic-proxy-setting",
	}
}

func testSendConnection(owner int64, invoke telegram.InvokeFunc) sendConnection {
	return func(context.Context) (connection, error) {
		return fakeSession{owner: owner, api: tg.NewClient(invoke)}, nil
	}
}

func noSendConnection(t *testing.T) sendConnection {
	t.Helper()
	return func(context.Context) (connection, error) {
		t.Fatal("unexpected session connection")
		return nil, nil
	}
}

func callSend(t *testing.T, opts SendOptions, input io.Reader, connect sendConnection, status string) *SendResult {
	t.Helper()
	result, err := send(t.Context(), opts, input, connect)
	if err != nil || result == nil || result.Status != status {
		t.Fatalf("want %s, result=%+v err=%v", status, result, err)
	}
	return result
}

func previewForSend(t *testing.T, opts *SendOptions, connect sendConnection) *SendResult {
	t.Helper()
	preview := callSend(t, *opts, strings.NewReader(syntheticText), connect, "preview")
	opts.Confirmation = preview.Confirmation
	return preview
}

func setSendHistory(req *tg.MessagesGetHistoryRequest, out bin.Decoder, rows ...*tg.Message) {
	var history []tg.MessageClass
	for _, row := range rows {
		if req.OffsetID == 0 || row.ID < req.OffsetID {
			history = append(history, row)
		}
		if len(history) == req.Limit {
			break
		}
	}
	out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessages{Messages: history}
}

func TestSendPreviewConfirmationAndReplay(t *testing.T) {
	for _, peer := range []struct {
		id   int64
		flag string
	}{
		{202, "202"},
		{101, "101"},
	} {
		t.Run(peer.flag, func(t *testing.T) {
			opts := testSendOptions(t, peer.flag)
			const hash = 1234567890123456789
			target := &tg.PeerUser{UserID: peer.id}
			sent, historyCalls := 0, 0
			var plan sendPlan
			connect := testSendConnection(101, func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
				switch req := in.(type) {
				case *tg.MessagesGetPinnedDialogsRequest:
					if peer.id == 101 || req.FolderID != 0 {
						t.Fatalf("unexpected dialog lookup: %+v", req)
					}
					page := out.(*tg.MessagesPeerDialogs)
					page.Dialogs = []tg.DialogClass{
						&tg.Dialog{Peer: &tg.PeerChat{ChatID: peer.id}},
						&tg.Dialog{Peer: target},
					}
					page.Users = []tg.UserClass{&tg.User{ID: peer.id, AccessHash: hash}}
				case *tg.MessagesGetHistoryRequest:
					historyCalls++
					if sent == 0 {
						setSendHistory(req, out)
					} else {
						setSendHistory(req, out, &tg.Message{ID: 8, Date: 600, PeerID: target, Out: peer.id != 101, Message: syntheticText})
					}
				case *tg.MessagesSendMessageRequest:
					sent++
					if req.Message != syntheticText || req.RandomID != plan.RandomID ||
						!req.NoWebpage || req.AllowPaidFloodskip || req.AllowPaidStars != 0 ||
						req.ScheduleDate != 0 || req.SendAs != nil {
						t.Fatalf("unexpected send request: %+v", req)
					}
					switch p := req.Peer.(type) {
					case *tg.InputPeerSelf:
						if peer.id != 101 {
							t.Fatal("used Saved Messages for a different user")
						}
						out.(*tg.UpdatesBox).Updates = &tg.UpdateShortSentMessage{ID: 8}
					case *tg.InputPeerUser:
						if peer.id == 101 || p.UserID != peer.id || p.AccessHash != hash {
							t.Fatalf("unexpected input peer: %+v", p)
						}
						out.(*tg.UpdatesBox).Updates = &tg.UpdatesCombined{Updates: []tg.UpdateClass{
							&tg.UpdateMessageID{RandomID: req.RandomID ^ 1, ID: 7},
							&tg.UpdateMessageID{RandomID: req.RandomID, ID: 8},
						}}
					default:
						t.Fatalf("unexpected input peer: %T", req.Peer)
					}
					intentPath := filepath.Join(opts.PlanPath, sendIntentFile)
					if data, err := os.ReadFile(intentPath); err != nil || !strings.Contains(string(data), opts.Confirmation) {
						t.Fatalf("intent unavailable before send: %s (%v)", data, err)
					}
				default:
					t.Fatalf("unexpected RPC: %T", in)
				}
				return nil
			})
			preview := previewForSend(t, &opts, connect)
			if sent != 0 || historyCalls != 0 || preview.Text == nil || *preview.Text != syntheticText ||
				preview.OwnerUserID != "101" || preview.Peer != (peerID{Type: "user", ID: peer.id}) ||
				preview.SavedMessages != (peer.id == 101) {
				t.Fatalf("unexpected preview: %+v", preview)
			}
			root, err := planfile.Open(opts.PlanPath)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			digest, err := planfile.Read(root, sendPlanFile, &plan)
			if err != nil || digest != opts.Confirmation || plan.RandomID == 0 ||
				!planfile.ValidHex(plan.OperationID, 16) || plan.OperationID != preview.OperationID {
				t.Fatalf("invalid persisted plan: %+v, %v", plan, err)
			}
			result := callSend(t, opts, nil, connect, "confirmed")
			replay := callSend(t, opts, nil, noSendConnection(t), "confirmed")
			if sent != 1 || historyCalls < 2 || result.MessageID != 8 || replay.MessageID != 8 {
				t.Fatalf("sends=%d history=%d result=%+v replay=%+v", sent, historyCalls, result, replay)
			}
			entries, err := os.ReadDir(opts.PlanPath)
			if err != nil || len(entries) != 4 {
				t.Fatalf("plan entries=%v err=%v", entries, err)
			}
			for _, entry := range entries {
				path := filepath.Join(opts.PlanPath, entry.Name())
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				for _, secret := range []string{opts.Config, opts.Proxy, "1234567890123456789", "access_hash"} {
					if strings.Contains(string(data), secret) {
						t.Fatalf("%s contains session or proxy data", entry.Name())
					}
				}
				if info, err := entry.Info(); err != nil || info.Mode().Perm()&0077 != 0 {
					t.Fatalf("%s is not private: %v %v", entry.Name(), info, err)
				}
			}
		})
	}
}

func TestSendRefusalAndFloodWait(t *testing.T) {
	for _, tc := range []struct {
		err    error
		reason string
		wait   int64
	}{
		{tgerr.New(403, "CHAT_WRITE_FORBIDDEN"), "access_denied", 0},
		{tgerr.New(403, "ALLOW_PAYMENT_REQUIRED_10"), "payment_required", 0},
		{tgerr.New(420, "FLOOD_WAIT_60"), "flood_wait", 60},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			opts := testSendOptions(t, "101")
			calls := 0
			connect := testSendConnection(101, func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
				switch req := in.(type) {
				case *tg.MessagesGetHistoryRequest:
					if calls > 0 {
						t.Fatal("read history following a definitive refusal")
					}
					setSendHistory(req, out)
				case *tg.MessagesSendMessageRequest:
					calls++
					return tc.err
				default:
					t.Fatalf("unexpected RPC: %T", req)
				}
				return nil
			})
			previewForSend(t, &opts, connect)
			for _, client := range []sendConnection{connect, noSendConnection(t)} {
				result := callSend(t, opts, nil, client, "refused")
				if result.Reason != tc.reason || result.RetryAfterSecs != tc.wait || result.MessageID != 0 || calls != 1 {
					t.Fatalf("calls=%d result=%+v", calls, result)
				}
			}
		})
	}
}

func TestSendOwnerPlanAndConfirmationMismatch(t *testing.T) {
	opts := testSendOptions(t, "101")
	failRPC := func(context.Context, bin.Encoder, bin.Decoder) error {
		t.Fatal("unexpected RPC")
		return nil
	}
	wrongOwner := testSendConnection(102, failRPC)
	result := callSend(t, opts, strings.NewReader(syntheticText), wrongOwner, "refused")
	if result.Reason != "owner_mismatch" {
		t.Fatalf("preview result=%+v", result)
	}
	previewForSend(t, &opts, testSendConnection(101, failRPC))
	result = callSend(t, opts, nil, wrongOwner, "refused")
	if result.Reason != "owner_mismatch" {
		t.Fatalf("apply result=%+v", result)
	}
	for _, change := range []func(*SendOptions){
		func(o *SendOptions) { o.Account = "second" },
		func(o *SendOptions) { o.ExpectedOwner = "102" },
		func(o *SendOptions) { o.PeerID = "202" },
	} {
		changed := opts
		change(&changed)
		result := callSend(t, changed, nil, noSendConnection(t), "refused")
		if result.Reason != "plan_mismatch" {
			t.Fatalf("result=%+v", result)
		}
	}
	planPath := filepath.Join(opts.PlanPath, sendPlanFile)
	file, err := os.OpenFile(planPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("\n"); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	result = callSend(t, opts, nil, noSendConnection(t), "refused")
	if result.Reason != "confirmation_mismatch" {
		t.Fatalf("result=%+v", result)
	}
	if _, err := os.Stat(filepath.Join(opts.PlanPath, sendIntentFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected intent: %v", err)
	}
}

func TestSendCancelIsOfflineAndTerminal(t *testing.T) {
	opts := testSendOptions(t, "101")
	previewForSend(t, &opts, testSendConnection(101, func(context.Context, bin.Encoder, bin.Decoder) error {
		t.Fatal("unexpected RPC during Saved Messages preview")
		return nil
	}))
	cancel := opts
	cancel.Confirmation, cancel.Cancel = "", true
	for _, command := range []SendOptions{cancel, cancel, opts} {
		callSend(t, command, nil, noSendConnection(t), "cancelled")
	}
}

func TestSendLostResponseChecksHistoryAndNeverResends(t *testing.T) {
	for _, tc := range []struct {
		name       string
		exactCount int
		reason     string
		candidate  int
	}{
		{"stale and similar", 0, "no_correlated_message_in_recent_history", 0},
		{"one new exact match", 1, "history_candidate_without_acknowledgement", 11},
		{"two new exact matches", 2, "multiple_history_candidates", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := testSendOptions(t, "101")
			peer := &tg.PeerUser{UserID: 101}
			old := &tg.Message{PeerID: peer, ID: 8, Date: 500, Message: syntheticText}
			similar := &tg.Message{PeerID: peer, ID: 9, Date: 600, Message: syntheticText + "!"}
			foreign := &tg.Message{PeerID: peer, FromID: &tg.PeerUser{UserID: 500}, ID: 10, Date: 600, Message: syntheticText}
			rows := []*tg.Message{foreign, similar, old}
			for i := range tc.exactCount {
				rows = append([]*tg.Message{{PeerID: peer, ID: 11 + i, Date: 600, Message: syntheticText}}, rows...)
			}
			var calls []string
			sent := false
			connect := testSendConnection(101, func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
				switch req := in.(type) {
				case *tg.MessagesGetHistoryRequest:
					if req.OffsetID == 0 {
						calls = append(calls, "history")
					}
					if sent {
						setSendHistory(req, out, rows...)
					} else {
						setSendHistory(req, out, old)
					}
				case *tg.MessagesSendMessageRequest:
					if sent {
						t.Fatal("send invoked again after a lost response")
					}
					calls = append(calls, "send")
					sent = true
					return io.ErrUnexpectedEOF
				default:
					t.Fatalf("unexpected RPC: %T", in)
				}
				return nil
			})
			previewForSend(t, &opts, connect)
			for range 2 {
				result := callSend(t, opts, nil, connect, "uncertain")
				if result.Reason != tc.reason || result.CandidateMessageID != tc.candidate || result.MessageID != 0 {
					t.Fatalf("result=%+v", result)
				}
			}
			if !slices.Equal(calls, []string{"history", "send", "history", "history"}) {
				t.Fatalf("calls=%v", calls)
			}
		})
	}
}

func TestSendAcknowledgementSurvivesHistoryFailure(t *testing.T) {
	opts := testSendOptions(t, "101")
	sends := 0
	historyAvailable := false
	connect := testSendConnection(101, func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		switch req := in.(type) {
		case *tg.MessagesGetHistoryRequest:
			if sends == 0 {
				setSendHistory(req, out)
			} else if !historyAvailable {
				return io.ErrUnexpectedEOF
			} else {
				setSendHistory(req, out, &tg.Message{PeerID: &tg.PeerUser{UserID: 101}, ID: 8, Date: 600, Message: syntheticText})
			}
		case *tg.MessagesSendMessageRequest:
			sends++
			out.(*tg.UpdatesBox).Updates = &tg.UpdateShortSentMessage{ID: 8}
		default:
			t.Fatalf("unexpected RPC: %T", req)
		}
		return nil
	})
	previewForSend(t, &opts, connect)
	result := callSend(t, opts, nil, connect, "uncertain")
	if result.MessageID != 8 || result.Reason != "history_check_failed" {
		t.Fatalf("result=%+v", result)
	}
	historyAvailable = true
	result = callSend(t, opts, nil, connect, "confirmed")
	if result.MessageID != 8 || sends != 1 {
		t.Fatalf("sends=%d result=%+v", sends, result)
	}
}

func TestSendConcurrentConfirmationClaimsOnlyOnce(t *testing.T) {
	opts := testSendOptions(t, "101")
	arrived := make(chan struct{}, 2)
	claim, release := make(chan struct{}), make(chan struct{})
	var sends atomic.Int32
	connect := testSendConnection(101, func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
		switch req := in.(type) {
		case *tg.MessagesGetHistoryRequest:
			if req.Limit == 1 && req.OffsetID == 0 {
				arrived <- struct{}{}
				select {
				case <-claim:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			select {
			case <-release:
				setSendHistory(req, out, &tg.Message{PeerID: &tg.PeerUser{UserID: 101}, ID: 8, Date: 500, Message: syntheticText})
			default:
				setSendHistory(req, out)
			}
		case *tg.MessagesSendMessageRequest:
			if sends.Add(1) != 1 {
				return errors.New("duplicate send invocation")
			}
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			out.(*tg.UpdatesBox).Updates = &tg.UpdateShortSentMessage{ID: 8}
		default:
			return errors.New("unexpected RPC")
		}
		return nil
	})
	previewForSend(t, &opts, connect)
	type outcome struct {
		result *SendResult
		err    error
	}
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	done := make(chan outcome, 2)
	for range 2 {
		go func() {
			result, err := send(ctx, opts, nil, connect)
			done <- outcome{result, err}
		}()
	}
	for range 2 {
		select {
		case <-arrived:
		case <-ctx.Done():
			t.Fatal("both confirmations did not reach the history baseline")
		}
	}
	close(claim)
	if got := <-done; got.err != nil || got.result == nil || got.result.Status != "uncertain" {
		t.Fatalf("competing confirmation result=%+v err=%v", got.result, got.err)
	}
	cancel := opts
	cancel.Confirmation, cancel.Cancel = "", true
	if result := callSend(t, cancel, nil, noSendConnection(t), "refused"); result.Reason != "send_already_started" {
		t.Fatalf("cancellation result=%+v", result)
	}
	close(release)
	if got := <-done; got.err != nil || got.result == nil || got.result.Status != "confirmed" || got.result.MessageID != 8 {
		t.Fatalf("first confirmation result=%+v err=%v", got.result, got.err)
	}
	if sends.Load() != 1 {
		t.Fatalf("send invocations=%d", sends.Load())
	}
}
