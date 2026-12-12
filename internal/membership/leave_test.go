package membership

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

const leaveOwnerID, leavePeerID = int64(501), int64(601)

type leaveFake struct {
	channel       *tg.Channel
	resolvedPeer  tg.PeerClass
	participant   tg.ChannelParticipantClass
	group         *tg.Chat
	groupSelf     tg.ChatParticipantClass
	invite        tg.ChatInviteClass
	inviteErr     error
	reads         atomic.Int32
	writes        atomic.Int32
	absent        atomic.Bool
	lastInvite    string
	leftOnResolve bool
	postReadErr   error
	writeErr      error
	rejectWrite   bool
	beforeWrite   func()
}

func publicLeaveFake() *leaveFake {
	return &leaveFake{
		channel:     &tg.Channel{ID: leavePeerID, AccessHash: 799, Title: "Test channel", Broadcast: true, Username: "example_channel"},
		participant: &tg.ChannelParticipantSelf{UserID: leaveOwnerID},
	}
}

func (f *leaveFake) ContactsResolveUsername(_ context.Context, req *tg.ContactsResolveUsernameRequest) (*tg.ContactsResolvedPeer, error) {
	if f.channel == nil || !strings.EqualFold(req.Username, f.channel.Username) {
		return nil, tgerr.New(400, "USERNAME_NOT_OCCUPIED")
	}
	peer := f.resolvedPeer
	if peer == nil {
		peer = &tg.PeerChannel{ChannelID: f.channel.ID}
	}
	channel := *f.channel
	channel.Left = f.leftOnResolve && f.absent.Load()
	return &tg.ContactsResolvedPeer{Peer: peer, Chats: []tg.ChatClass{&channel}}, nil
}

func (f *leaveFake) ChannelsGetParticipant(_ context.Context, req *tg.ChannelsGetParticipantRequest) (*tg.ChannelsChannelParticipant, error) {
	f.reads.Add(1)
	channel, ok := req.Channel.(*tg.InputChannel)
	_, self := req.Participant.(*tg.InputPeerSelf)
	if !ok || !self || channel.ChannelID != leavePeerID || channel.AccessHash != f.channel.AccessHash {
		return nil, errors.New("wrong channel or participant")
	}
	if f.absent.Load() {
		if f.postReadErr != nil {
			return nil, f.postReadErr
		}
		return nil, tgerr.New(400, "USER_NOT_PARTICIPANT")
	}
	return &tg.ChannelsChannelParticipant{Participant: f.participant}, nil
}

func (f *leaveFake) MessagesGetPinnedDialogs(_ context.Context, folder int) (*tg.MessagesPeerDialogs, error) {
	pinned := &tg.MessagesPeerDialogs{}
	if folder == 1 && f.channel != nil && !f.absent.Load() {
		// Put a different peer type with the same numerical ID first.
		pinned.Dialogs = []tg.DialogClass{
			&tg.Dialog{Peer: &tg.PeerChat{ChatID: f.channel.ID}},
			&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: f.channel.ID}},
		}
		pinned.Chats = []tg.ChatClass{&tg.Chat{ID: f.channel.ID, Title: "Other type"}, f.channel}
	}
	return pinned, nil
}

func (f *leaveFake) MessagesGetDialogs(context.Context, *tg.MessagesGetDialogsRequest) (tg.MessagesDialogsClass, error) {
	return &tg.MessagesDialogs{}, nil
}

func (f *leaveFake) MessagesGetFullChat(_ context.Context, id int64) (*tg.MessagesChatFull, error) {
	f.reads.Add(1)
	if f.group == nil || f.group.ID != id {
		return nil, errors.New("wrong basic group")
	}
	group := *f.group
	roster := &tg.ChatParticipants{ChatID: id}
	if f.absent.Load() {
		group.Left = true
	} else if f.groupSelf != nil {
		roster.Participants = []tg.ChatParticipantClass{f.groupSelf}
	}
	return &tg.MessagesChatFull{
		FullChat: &tg.ChatFull{ID: id, Participants: roster},
		Chats:    []tg.ChatClass{&group},
	}, nil
}

func (f *leaveFake) MessagesCheckChatInvite(_ context.Context, hash string) (tg.ChatInviteClass, error) {
	f.lastInvite = hash
	return f.invite, f.inviteErr
}

func (f *leaveFake) ChannelsLeaveChannel(_ context.Context, input tg.InputChannelClass) (tg.UpdatesClass, error) {
	channel, ok := input.(*tg.InputChannel)
	if !ok || channel.ChannelID != leavePeerID || channel.AccessHash != f.channel.AccessHash {
		return nil, errors.New("wrong channel mutation")
	}
	return f.write()
}

func (f *leaveFake) MessagesDeleteChatUser(_ context.Context, req *tg.MessagesDeleteChatUserRequest) (tg.UpdatesClass, error) {
	if _, self := req.UserID.(*tg.InputUserSelf); !self || req.ChatID != leavePeerID || req.RevokeHistory {
		return nil, errors.New("unsafe basic group mutation")
	}
	return f.write()
}

func (f *leaveFake) write() (tg.UpdatesClass, error) {
	f.writes.Add(1)
	if f.beforeWrite != nil {
		f.beforeWrite()
	}
	if !f.rejectWrite {
		f.absent.Store(true)
	}
	if f.writeErr != nil {
		return nil, f.writeErr
	}
	return &tg.Updates{}, nil
}

func (f *leaveFake) run(ctx context.Context, _ bool, call func(context.Context, leaveAPI) error) error {
	return call(ctx, f)
}

func leaveOpts(t *testing.T, peerType string) LeaveOptions {
	return LeaveOptions{Account: "test", ExpectedOwner: "501", PeerType: peerType, PeerID: "601",
		PlanPath: filepath.Join(t.TempDir(), "leave")}
}

func runLeave(t *testing.T, opts LeaveOptions, run leaveSession) *LeaveResult {
	t.Helper()
	r, err := leave(context.Background(), opts, run)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func previewLeaveForTest(t *testing.T, opts *LeaveOptions, run leaveSession) *LeaveResult {
	t.Helper()
	r := runLeave(t, *opts, run)
	if r.Status != "preview" || r.Confirmation == "" || r.Target.PeerID != opts.PeerID || r.Target.PeerType != opts.PeerType {
		t.Fatalf("preview = %+v", r)
	}
	opts.Confirmation = r.Confirmation
	return r
}

func TestLeavePublicWithoutInvite(t *testing.T) {
	for _, mode := range []string{"normal", "lost reply", "already left", "explicit left flag"} {
		t.Run(mode, func(t *testing.T) {
			f := publicLeaveFake()
			opts := leaveOpts(t, "channel")
			p := previewLeaveForTest(t, &opts, f.run)
			if p.Membership != member || p.RequiresConsent || p.Return.Method != returnPublic || f.writes.Load() != 0 {
				t.Fatalf("preview = %+v", p)
			}
			want, writes := "left", int32(1)
			switch mode {
			case "lost reply":
				f.writeErr = context.DeadlineExceeded
			case "already left":
				f.absent.Store(true)
				want, writes = "already_left", 0
			case "explicit left flag":
				f.leftOnResolve = true
				f.postReadErr = tgerr.New(403, "CHAT_ADMIN_REQUIRED")
			}
			for range 2 {
				before := f.reads.Load()
				r := runLeave(t, opts, f.run)
				if r.Status != want || r.Membership != notMember || f.writes.Load() != writes || f.reads.Load() <= before {
					t.Fatalf("confirmation = %+v, writes = %d, reads = %d", r, f.writes.Load(), f.reads.Load())
				}
			}
		})
	}
}

func TestLeaveRefusesRetargetingAndCreator(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		change       func(*leaveFake)
	}{
		{"handle moved", "return_evidence_changed", func(f *leaveFake) { f.resolvedPeer = &tg.PeerChannel{ChannelID: 602} }},
		{"handle now belongs to user", "return_evidence_changed", func(f *leaveFake) { f.resolvedPeer = &tg.PeerUser{UserID: leavePeerID} }},
		{"peer kind changed", "target_changed", func(f *leaveFake) { f.channel.Broadcast, f.channel.Megagroup = false, true }},
		{"became creator", "target_creator", func(f *leaveFake) { f.participant = &tg.ChannelParticipantCreator{UserID: leaveOwnerID} }},
		{"wrong self participant", "membership_check_failed", func(f *leaveFake) { f.participant = &tg.ChannelParticipantSelf{UserID: 502} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := publicLeaveFake()
			opts := leaveOpts(t, "channel")
			previewLeaveForTest(t, &opts, f.run)
			tc.change(f)
			r := runLeave(t, opts, f.run)
			if r.Status != "refused" || r.Reason != tc.reason || f.writes.Load() != 0 {
				t.Fatalf("confirmation = %+v, writes = %d", r, f.writes.Load())
			}
		})
	}
}

func TestLeavePlanBoundToAccountAndTypedTarget(t *testing.T) {
	f := publicLeaveFake()
	opts := leaveOpts(t, "channel")
	previewLeaveForTest(t, &opts, f.run)
	unexpectedSession := func(context.Context, bool, func(context.Context, leaveAPI) error) error {
		t.Fatal("mismatched plan opened a session")
		return nil
	}
	for _, change := range []func(*LeaveOptions){
		func(o *LeaveOptions) { o.PeerType = "chat" },
		func(o *LeaveOptions) { o.PeerID = "602" },
		func(o *LeaveOptions) { o.Account = "other" },
		func(o *LeaveOptions) { o.ExpectedOwner = "502" },
	} {
		bad := opts
		change(&bad)
		if r := runLeave(t, bad, unexpectedSession); r.Status != "refused" || r.Reason != "plan_mismatch" {
			t.Fatalf("mismatched confirmation = %+v", r)
		}
	}
	wrongOwner := func(context.Context, bool, func(context.Context, leaveAPI) error) error {
		return gotdconfig.ErrOwnerMismatch
	}
	if r := runLeave(t, opts, wrongOwner); r.Status != "refused" || r.Reason != "owner_mismatch" {
		t.Fatalf("wrong owner = %+v", r)
	}
}

func TestLeaveBasicGroupRequiresConsent(t *testing.T) {
	f := &leaveFake{group: &tg.Chat{ID: leavePeerID, Title: "Test group"},
		groupSelf: &tg.ChatParticipant{UserID: leaveOwnerID}}
	opts := leaveOpts(t, "chat")
	p := previewLeaveForTest(t, &opts, f.run)
	if !p.RequiresConsent || p.Return.Method != returnUnverified {
		t.Fatalf("preview = %+v", p)
	}
	if r := runLeave(t, opts, f.run); r.Status != "refused" || r.Reason != "no_return_consent_required" || f.writes.Load() != 0 {
		t.Fatalf("confirmation without consent = %+v", r)
	}
	opts.AcceptNoReturn = true
	if r := runLeave(t, opts, f.run); r.Status != "left" || r.Membership != notMember || f.writes.Load() != 1 {
		t.Fatalf("confirmation with consent = %+v", r)
	}
}

func TestLeaveRefusesBasicGroupCreator(t *testing.T) {
	f := &leaveFake{group: &tg.Chat{ID: leavePeerID, Title: "Owned group"},
		groupSelf: &tg.ChatParticipantCreator{UserID: leaveOwnerID}}
	r := runLeave(t, leaveOpts(t, "chat"), f.run)
	if r.Status != "refused" || r.Reason != "target_creator" || r.Confirmation != "" || f.writes.Load() != 0 {
		t.Fatalf("creator preview = %+v", r)
	}
}

func TestLeaveInviteMustProveExactPeer(t *testing.T) {
	for _, mode := range []string{"exact", "title only", "different type", "different ID", "expired before confirmation"} {
		t.Run(mode, func(t *testing.T) {
			f := publicLeaveFake()
			f.channel.Username = ""
			f.channel.Title = "secret title https://t.me/+" + syntheticInviteHash
			f.invite = &tg.ChatInviteAlready{Chat: f.channel}
			switch mode {
			case "title only":
				f.invite = &tg.ChatInvite{Title: f.channel.Title, Channel: true, Broadcast: true}
			case "different type":
				f.invite = &tg.ChatInviteAlready{Chat: &tg.Chat{ID: leavePeerID, Title: f.channel.Title}}
			case "different ID":
				f.invite = &tg.ChatInviteAlready{Chat: &tg.Channel{ID: 602, Broadcast: true, Title: f.channel.Title}}
			}
			opts := leaveOpts(t, "channel")
			opts.InviteFile = writeLeaveInvite(t, syntheticInviteHash)
			p := runLeave(t, opts, f.run)
			if mode == "different type" || mode == "different ID" {
				if p.Status != "refused" || p.Reason != "invite_target_mismatch" || f.writes.Load() != 0 {
					t.Fatalf("invite preview = %+v", p)
				}
				return
			}
			if p.Status != "preview" || p.Target.Title != "[redacted]" || f.lastInvite != syntheticInviteHash {
				t.Fatalf("invite preview = %+v", p)
			}
			data, err := os.ReadFile(filepath.Join(opts.PlanPath, planName))
			output, jsonErr := json.Marshal(p)
			if err != nil || jsonErr != nil || strings.Contains(string(data)+string(output), syntheticInviteHash) ||
				strings.Contains(string(data), "access_hash") {
				t.Fatal("preview exposed credential material")
			}
			if mode == "title only" {
				if !p.RequiresConsent || p.Return.Method != returnUnverified {
					t.Fatalf("invite without peer ID = %+v", p)
				}
				return
			}
			if p.RequiresConsent || p.Return.Method != returnInvite {
				t.Fatalf("exact invite = %+v", p)
			}
			opts.Confirmation = p.Confirmation
			if mode == "expired before confirmation" {
				f.inviteErr = tgerr.New(400, "INVITE_HASH_EXPIRED")
				r := runLeave(t, opts, f.run)
				if r.Status != "refused" || r.Reason != "return_evidence_changed" || f.writes.Load() != 0 {
					t.Fatalf("expired invite = %+v", r)
				}
				return
			}
			bad := opts
			bad.InviteFile = writeLeaveInvite(t, "Different_Test_Token")
			if r := runLeave(t, bad, f.run); r.Reason != "invite_file_mismatch" || f.writes.Load() != 0 {
				t.Fatalf("changed invite file = %+v", r)
			}
			if r := runLeave(t, opts, f.run); r.Status != "left" || f.writes.Load() != 1 {
				t.Fatalf("private confirmation = %+v", r)
			}
		})
	}
}

func writeLeaveInvite(t *testing.T, hash string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "invite")
	if err := os.WriteFile(path, []byte("https://t.me/+"+hash+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLeaveUnknownAccessAndFloodWaitNeverReplay(t *testing.T) {
	for _, mode := range []string{"lost private access", "flood wait"} {
		t.Run(mode, func(t *testing.T) {
			f := publicLeaveFake()
			opts := leaveOpts(t, "channel")
			if mode == "lost private access" {
				f.channel.Username = ""
				f.postReadErr = tgerr.New(406, "CHANNEL_PRIVATE")
				f.writeErr = errors.New("unfiltered test error " + syntheticInviteHash)
			} else {
				f.rejectWrite = true
				f.writeErr = tgerr.New(420, "FLOOD_WAIT_42")
			}
			p := previewLeaveForTest(t, &opts, f.run)
			opts.AcceptNoReturn = p.RequiresConsent
			for i := range 2 {
				r := runLeave(t, opts, f.run)
				data, _ := json.Marshal(r)
				if strings.Contains(string(data), syntheticInviteHash) || f.writes.Load() != 1 {
					t.Fatalf("unexpected result on run %d", i)
				}
				if mode == "lost private access" {
					reason := "access_denied"
					if i == 1 {
						reason = "target_unavailable"
					}
					if r.Status != "uncertain" || r.Membership != unknown || r.VerificationReason != reason {
						t.Fatalf("private channel result = %+v", r)
					}
				}
				if mode == "flood wait" && (r.Status != "refused" || r.Reason != "flood_wait" || r.RetryAfter != 42 || r.Membership != member) {
					t.Fatalf("flood-wait result = %+v", r)
				}
			}
		})
	}
}

func TestLeaveResumesFromDurableRecordsWithoutReceipt(t *testing.T) {
	for _, attempted := range []bool{false, true} {
		f := publicLeaveFake()
		opts := leaveOpts(t, "channel")
		previewLeaveForTest(t, &opts, f.run)
		root, err := planfile.Open(opts.PlanPath)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := planfile.Write(root, claimName, leaveClaim{Confirmation: opts.Confirmation}); err != nil {
			root.Close()
			t.Fatal(err)
		}
		if attempted {
			if _, err := planfile.Write(root, attemptName, claim{Confirmation: opts.Confirmation}); err != nil {
				root.Close()
				t.Fatal(err)
			}
			f.absent.Store(true)
		}
		root.Close()
		wantStatus, wantState := "uncertain", member
		if attempted {
			wantStatus, wantState = "left", notMember
		}
		reads := f.reads.Load()
		if r := runLeave(t, opts, f.run); r.Status != wantStatus || r.Membership != wantState ||
			f.writes.Load() != 0 || f.reads.Load() <= reads {
			t.Fatalf("recovered result = %+v", r)
		}
	}
}

func TestLeaveConcurrentConfirmationsWriteOnce(t *testing.T) {
	f := publicLeaveFake()
	opts := leaveOpts(t, "channel")
	previewLeaveForTest(t, &opts, f.run)
	inWrite, finishWrite := make(chan struct{}), make(chan struct{})
	f.beforeWrite = func() {
		close(inWrite)
		<-finishWrite
	}
	t.Cleanup(func() {
		select {
		case <-finishWrite:
		default:
			close(finishWrite)
		}
	})
	done := make(chan error, 1)
	go func() {
		r, err := leave(context.Background(), opts, f.run)
		if err == nil && r.Status != "left" {
			err = errors.New("concurrent writer did not verify absence")
		}
		done <- err
	}()
	select {
	case <-inWrite:
	case err := <-done:
		t.Fatalf("confirmation did not reach write: %v", err)
	}
	r := runLeave(t, opts, f.run)
	close(finishWrite)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if r.Status != "uncertain" || f.writes.Load() != 1 {
		t.Fatalf("concurrent check = %+v, writes = %d", r, f.writes.Load())
	}
}

func TestLeavePlanPathRejectsCheckout(t *testing.T) {
	checkout := t.TempDir()
	if err := os.WriteFile(filepath.Join(checkout, ".git"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := leavePrivatePath(filepath.Join(checkout, "plan")); err == nil {
		t.Fatal("plan path inside checkout accepted")
	}
}

func TestLeaveWriteEncoderCannotBeReplayed(t *testing.T) {
	for _, req := range []bin.Encoder{
		&tg.ChannelsLeaveChannelRequest{Channel: &tg.InputChannel{ChannelID: leavePeerID, AccessHash: 799}},
		&tg.MessagesDeleteChatUserRequest{ChatID: leavePeerID, UserID: &tg.InputUserSelf{}},
	} {
		var encoded bin.Encoder
		invoke := singleLeaveEncoding()(invokeFunc(func(_ context.Context, in bin.Encoder, _ bin.Decoder) error {
			encoded = in
			return in.Encode(new(bin.Buffer))
		}))
		if err := invoke(context.Background(), req, nil); err != nil {
			t.Fatal(err)
		}
		if err := encoded.Encode(new(bin.Buffer)); err == nil {
			t.Fatal("transport was allowed to re-encode leave")
		}
		if err := invoke(context.Background(), req, nil); err == nil {
			t.Fatal("second leave was allowed by middleware")
		}
	}
}
