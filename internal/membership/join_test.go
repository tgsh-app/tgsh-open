package membership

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
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

type fakeAPI struct {
	channelID      int64
	approval       bool
	participant    tg.ChannelParticipantClass
	participantErr error
	invite         tg.ChatInviteClass
	inviteErr      error
	beforeJoin     func()
	onJoin         func()
	joinErr        error
	joins          int
	checks         int
	resolutions    int
	lastHash       string
	joinedChannel  tg.InputChannelClass
}

func (f *fakeAPI) ContactsResolveUsername(_ context.Context, req *tg.ContactsResolveUsernameRequest) (*tg.ContactsResolvedPeer, error) {
	f.resolutions++
	if req.Username != "test_channel" {
		return nil, errors.New("unexpected username")
	}
	return &tg.ContactsResolvedPeer{
		Peer: &tg.PeerChannel{ChannelID: f.channelID},
		Chats: []tg.ChatClass{&tg.Channel{ID: f.channelID, AccessHash: 799, Title: "Test channel",
			Broadcast: true, JoinRequest: f.approval}},
	}, nil
}

func (f *fakeAPI) ChannelsGetParticipant(_ context.Context, req *tg.ChannelsGetParticipantRequest) (*tg.ChannelsChannelParticipant, error) {
	channel, channelOK := req.Channel.(*tg.InputChannel)
	_, self := req.Participant.(*tg.InputPeerSelf)
	if !self || !channelOK || channel.ChannelID != f.channelID {
		return nil, errors.New("unexpected participant request")
	}
	f.checks++
	if f.participantErr != nil {
		return nil, f.participantErr
	}
	if f.participant == nil {
		return nil, tgerr.New(400, "USER_NOT_PARTICIPANT")
	}
	return &tg.ChannelsChannelParticipant{Participant: f.participant}, nil
}

func (f *fakeAPI) ChannelsJoinChannel(_ context.Context, channel tg.InputChannelClass) (tg.MessagesChatInviteJoinResultClass, error) {
	f.joinedChannel = channel
	return f.mutate()
}

func (f *fakeAPI) MessagesCheckChatInvite(_ context.Context, hash string) (tg.ChatInviteClass, error) {
	f.checks++
	f.lastHash = hash
	return f.invite, f.inviteErr
}

func (f *fakeAPI) MessagesImportChatInvite(_ context.Context, hash string) (tg.MessagesChatInviteJoinResultClass, error) {
	f.lastHash = hash
	return f.mutate()
}

func (f *fakeAPI) mutate() (tg.MessagesChatInviteJoinResultClass, error) {
	if f.beforeJoin != nil {
		f.beforeJoin()
	}
	f.joins++
	if f.onJoin != nil {
		f.onJoin()
	}
	if f.joinErr != nil {
		return nil, f.joinErr
	}
	return &tg.MessagesChatInviteJoinResultOk{Updates: &tg.Updates{}}, nil
}

func (f *fakeAPI) run(ctx context.Context, _ bool, call func(context.Context, telegramAPI) error) error {
	return call(ctx, f)
}

func publicOptions(t *testing.T) Options {
	return Options{Account: "test", ExpectedOwner: "501", Username: "@TEST_CHANNEL",
		PlanPath: filepath.Join(t.TempDir(), "join")}
}

func runJoin(t *testing.T, opts Options, run sessionRunner) *Result {
	t.Helper()
	r, err := join(context.Background(), opts, run)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func prepare(t *testing.T, opts Options, run sessionRunner) (Options, *Result) {
	t.Helper()
	r := runJoin(t, opts, run)
	if r.Status != "preview" || r.Confirmation == "" || r.OwnerUserID != opts.ExpectedOwner || r.Account != opts.Account {
		t.Fatalf("preview = %+v", r)
	}
	opts.Confirmation, opts.InviteFile = r.Confirmation, ""
	return opts, r
}

func TestPublicPreviewMembership(t *testing.T) {
	for _, tc := range []struct {
		name        string
		participant tg.ChannelParticipantClass
		err         error
		want        string
	}{
		{name: "member", participant: &tg.ChannelParticipantSelf{UserID: 501}, want: member},
		{name: "not a member", want: notMember},
		{name: "unexpected participant", participant: &tg.ChannelParticipantSelf{UserID: 502}, want: unknown},
		{name: "lookup failed", err: tgerr.New(403, "CHAT_ADMIN_REQUIRED"), want: unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeAPI{channelID: 601, participant: tc.participant, participantErr: tc.err}
			_, r := prepare(t, publicOptions(t), f.run)
			if r.Membership != tc.want || f.checks != 1 || f.joins != 0 {
				t.Fatalf("preview = %+v, participant reads = %d, join attempts = %d", r, f.checks, f.joins)
			}
		})
	}
}

func TestPublicConfirmationRechecksPreviewMembership(t *testing.T) {
	f := &fakeAPI{channelID: 601}
	opts, r := prepare(t, publicOptions(t), f.run)
	if r.Membership != notMember {
		t.Fatalf("preview = %+v", r)
	}
	f.participant = &tg.ChannelParticipantSelf{UserID: 501}
	r = runJoin(t, opts, f.run)
	if r.Status != "already_member" || r.Membership != member || f.checks != 3 || f.joins != 0 {
		t.Fatalf("confirmation = %+v, participant reads = %d, join attempts = %d", r, f.checks, f.joins)
	}
}

func TestPublicJoinAfterLostReply(t *testing.T) {
	f := &fakeAPI{channelID: 601, joinErr: io.ErrUnexpectedEOF}
	opts, preview := prepare(t, publicOptions(t), f.run)
	if f.joins != 0 || f.checks != 1 || preview.Target.PeerID != "601" || preview.Target.PeerType != "channel" ||
		preview.Target.Kind != "broadcast" || preview.Identity != "peer_id" || preview.Username != "test_channel" {
		t.Fatalf("preview = %+v, target = %+v, API = %+v", preview, preview.Target, f)
	}
	f.beforeJoin = func() {
		root, err := planfile.Open(opts.PlanPath)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		var saved targetRecord
		if _, err := planfile.Read(root, attemptName, &saved); err != nil ||
			saved.Confirmation != opts.Confirmation || saved.Target.PeerID != "601" {
			t.Fatalf("before write, attempt = %+v, error = %v", saved, err)
		}
	}
	r := runJoin(t, opts, f.run)
	if r.Status != "uncertain" || r.Reason != "join_reply_unconfirmed" || r.Membership != notMember {
		t.Fatalf("lost reply = %+v", r)
	}
	f.participant = &tg.ChannelParticipantSelf{UserID: 501}
	r = runJoin(t, opts, f.run)
	if r.Status != "joined" || r.Membership != member || f.joins != 1 || f.checks != 4 {
		t.Fatalf("fresh check = %+v, API = %+v", r, f)
	}
	channel, ok := f.joinedChannel.(*tg.InputChannel)
	if !ok || channel.ChannelID != 601 || channel.AccessHash != 799 {
		t.Fatalf("wrong write peer: %+v", f.joinedChannel)
	}
}

func TestJoinOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name, status, reason string
		initial              tg.ChannelParticipantClass
		writeErr             error
		join                 bool
		update               bool
		wait                 int64
	}{
		{name: "verified join", status: "joined", join: true, update: true},
		{name: "ack without membership", status: "uncertain", reason: "membership_not_confirmed", join: true},
		{name: "already member", status: "already_member", initial: &tg.ChannelParticipantCreator{UserID: 501}},
		{name: "already race", status: "already_member", writeErr: tgerr.New(400, "USER_ALREADY_PARTICIPANT"), join: true, update: true},
		{name: "requested", status: "requested", reason: "request_acknowledged", writeErr: tgerr.New(400, "INVITE_REQUEST_SENT"), join: true},
		{name: "flood", status: "refused", reason: "flood_wait", writeErr: tgerr.New(420, "FLOOD_WAIT_60"), join: true, wait: 60},
		{name: "denied", status: "refused", reason: "access_denied", writeErr: tgerr.New(403, "USER_BANNED_IN_CHANNEL"), join: true},
		{name: "limit", status: "refused", reason: "capacity_limit", writeErr: tgerr.New(400, "CHANNELS_TOO_MUCH"), join: true},
		{name: "server error", status: "uncertain", reason: "join_reply_unconfirmed", writeErr: tgerr.New(500, "CHAT_INVITE_UNKNOWN"), join: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeAPI{channelID: 601, approval: tc.status == "requested", participant: tc.initial, joinErr: tc.writeErr}
			if tc.update {
				f.onJoin = func() { f.participant = &tg.ChannelParticipant{UserID: 501} }
			}
			opts, _ := prepare(t, publicOptions(t), f.run)
			for range 2 {
				r := runJoin(t, opts, f.run)
				if r.Status != tc.status || (tc.reason != "" && r.Reason != tc.reason) || r.RetryAfter != tc.wait {
					t.Fatalf("join result = %+v", r)
				}
			}
			want := 0
			if tc.join {
				want = 1
			}
			if f.joins != want {
				t.Fatalf("writes = %d, want %d", f.joins, want)
			}
			if tc.status == "requested" {
				f.participant = &tg.ChannelParticipantSelf{UserID: 501, ViaRequest: true}
				if r := runJoin(t, opts, f.run); r.Status != "joined" || r.Membership != member || f.joins != 1 {
					t.Fatalf("after approval = %+v, writes = %d", r, f.joins)
				}
			}
		})
	}
}

func TestConfirmationPreflight(t *testing.T) {
	t.Run("wrong token leaves plan open", func(t *testing.T) {
		f := &fakeAPI{channelID: 601, participant: &tg.ChannelParticipantSelf{UserID: 501}}
		opts, _ := prepare(t, publicOptions(t), f.run)
		wrong := opts
		wrong.Confirmation = strings.Repeat("0", 64)
		r := runJoin(t, wrong, f.run)
		if r.Status != "refused" || r.Reason != "confirmation_mismatch" || f.resolutions != 1 {
			t.Fatalf("wrong confirmation = %+v, reads = %d", r, f.resolutions)
		}
		if r := runJoin(t, opts, f.run); r.Status != "already_member" || f.joins != 0 {
			t.Fatalf("correct confirmation = %+v, writes = %d", r, f.joins)
		}
	})
	t.Run("owner mismatch consumes confirmation", func(t *testing.T) {
		f := &fakeAPI{channelID: 601}
		opts, _ := prepare(t, publicOptions(t), f.run)
		mismatch := func(context.Context, bool, func(context.Context, telegramAPI) error) error {
			return gotdconfig.ErrOwnerMismatch
		}
		r := runJoin(t, opts, mismatch)
		if r.Status != "refused" || r.Reason != "owner_mismatch" || f.resolutions != 1 || f.joins != 0 {
			t.Fatalf("owner mismatch = %+v, API = %+v", r, f)
		}
		r = runJoin(t, opts, f.run)
		if r.Status != "refused" || r.Reason != "owner_mismatch" || f.joins != 0 {
			t.Fatalf("repeat = %+v, API = %+v", r, f)
		}
	})
	t.Run("local owner binding", func(t *testing.T) {
		f := &fakeAPI{channelID: 601}
		opts, _ := prepare(t, publicOptions(t), f.run)
		opts.ExpectedOwner = "502"
		r := runJoin(t, opts, f.run)
		if r.Status != "refused" || r.Reason != "plan_mismatch" || f.resolutions != 1 || f.joins != 0 {
			t.Fatalf("owner binding = %+v, API = %+v", r, f)
		}
	})
	t.Run("username retarget", func(t *testing.T) {
		f := &fakeAPI{channelID: 601}
		opts, _ := prepare(t, publicOptions(t), f.run)
		f.channelID = 602
		r := runJoin(t, opts, f.run)
		if r.Status != "refused" || r.Reason != "target_changed" || r.Target.PeerID != "601" || f.checks != 1 || f.joins != 0 {
			t.Fatalf("retarget = %+v, API = %+v", r, f)
		}
		f.channelID = 601
		r = runJoin(t, opts, f.run)
		if r.Status != "refused" || f.joins != 0 {
			t.Fatalf("repeat = %+v, API = %+v", r, f)
		}
	})
	t.Run("approval policy changes", func(t *testing.T) {
		f := &fakeAPI{channelID: 601}
		opts, _ := prepare(t, publicOptions(t), f.run)
		f.approval = true
		if r := runJoin(t, opts, f.run); r.Status != "refused" || r.Reason != "target_changed" || f.joins != 0 {
			t.Fatalf("policy change = %+v, API = %+v", r, f)
		}
	})
}

func TestInterruptedPlanChecksOnly(t *testing.T) {
	f := &fakeAPI{channelID: 601}
	opts, p := prepare(t, publicOptions(t), f.run)
	root, err := planfile.Open(opts.PlanPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := planfile.Write(root, claimName, claim{Confirmation: opts.Confirmation}); err != nil {
		t.Fatal(err)
	}
	if _, err := planfile.Write(root, attemptName, targetRecord{Confirmation: opts.Confirmation, Target: *p.Target}); err != nil {
		t.Fatal(err)
	}
	if r := runJoin(t, opts, f.run); r.Status != "uncertain" || f.checks != 2 || f.joins != 0 {
		t.Fatalf("after interruption = %+v, API = %+v", r, f)
	}
}

func TestConcurrentConfirmationsWriteOnce(t *testing.T) {
	opts := publicOptions(t)
	opts, _ = prepare(t, opts, (&fakeAPI{channelID: 601}).run)
	started, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	var writes atomic.Int32
	run := func(ctx context.Context, write bool, call func(context.Context, telegramAPI) error) error {
		f := &fakeAPI{channelID: 601}
		if write {
			f.beforeJoin = func() {
				if writes.Add(1) == 1 {
					close(started)
				}
				<-release
			}
		}
		return call(ctx, f)
	}
	type answer struct {
		result *Result
		err    error
	}
	first := make(chan answer, 1)
	second := make(chan answer, 1)
	go func() {
		r, err := join(context.Background(), opts, run)
		first <- answer{r, err}
	}()
	select {
	case <-started:
	case a := <-first:
		t.Fatalf("first confirmation did not reach the write: %+v", a)
	}
	go func() {
		r, err := join(context.Background(), opts, run)
		second <- answer{r, err}
	}()
	var a answer
	select {
	case a = <-second:
	case <-time.After(5 * time.Second):
		t.Fatal("parallel confirmation did not finish its read while the first write was blocked")
	}
	close(release)
	b := <-first
	if a.err != nil || b.err != nil || a.result.Status != "uncertain" || b.result.Status != "uncertain" || writes.Load() != 1 {
		t.Fatalf("concurrent confirmation = %+v / %+v, writes = %d", a, b, writes.Load())
	}
}

func TestParticipantVariants(t *testing.T) {
	self := &tg.PeerUser{UserID: 501}
	for _, tc := range []struct {
		name, state string
		p           tg.ChannelParticipantClass
		err         error
	}{
		{"regular", member, &tg.ChannelParticipant{UserID: 501}, nil},
		{"self", member, &tg.ChannelParticipantSelf{UserID: 501}, nil},
		{"admin", member, &tg.ChannelParticipantAdmin{UserID: 501}, nil},
		{"creator", member, &tg.ChannelParticipantCreator{UserID: 501}, nil},
		{"restricted member", member, &tg.ChannelParticipantBanned{Peer: self}, nil},
		{"left", notMember, &tg.ChannelParticipantLeft{Peer: self}, nil},
		{"restricted and left", notMember, &tg.ChannelParticipantBanned{Peer: self, Left: true}, nil},
		{"banned", notMember, &tg.ChannelParticipantBanned{Peer: self, BannedRights: tg.ChatBannedRights{ViewMessages: true}}, errDenied},
		{"other user", unknown, &tg.ChannelParticipantSelf{UserID: 502}, errParticipant},
		{"other peer kind", unknown, &tg.ChannelParticipantLeft{Peer: &tg.PeerChannel{ChannelID: 501}}, errParticipant},
		{"empty", unknown, nil, errParticipant},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := participantState(tc.p, 501)
			if got != tc.state || !errors.Is(err, tc.err) {
				t.Fatalf("participant = %s, %v", got, err)
			}
		})
	}
}

const syntheticInviteHash = "Offline_Synthetic_Invite_01"

func privateOptions(t *testing.T) Options {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "source")
	if err := os.WriteFile(path, []byte("https://t.me/+"+syntheticInviteHash+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return Options{Account: "test", ExpectedOwner: "501", Private: true,
		PlanPath: filepath.Join(dir, "join"), InviteFile: path}
}

func assertSecretAbsent(t *testing.T, result *Result, err error) {
	t.Helper()
	data, jsonErr := json.Marshal(result)
	if jsonErr != nil || strings.Contains(string(data), syntheticInviteHash) ||
		(err != nil && strings.Contains(err.Error(), syntheticInviteHash)) {
		t.Fatal("unexpected invite output")
	}
}

func TestInviteBoundJoinAndSecret(t *testing.T) {
	f := &fakeAPI{invite: &tg.ChatInvite{Title: "Test basic group"}}
	input := privateOptions(t)
	opts, r := prepare(t, input, f.run)
	assertSecretAbsent(t, r, nil)
	if r.Identity != "invite_bound" || r.Target.PeerID != "" || r.Target.PeerType != "chat" || f.joins != 0 {
		t.Fatalf("preview = %+v, target = %+v", r, r.Target)
	}
	if err := os.Remove(input.InviteFile); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{opts.PlanPath: 0700, filepath.Join(opts.PlanPath, planName): 0600} {
		info, err := os.Lstat(name)
		if err != nil || info.Mode().Perm() != mode {
			t.Fatal("plan permissions are not private")
		}
	}
	f.beforeJoin = func() {
		data, err := os.ReadFile(filepath.Join(opts.PlanPath, planName))
		if err != nil || !strings.Contains(string(data), "https://t.me/+"+syntheticInviteHash) {
			t.Fatal("protected re-entry link was unavailable before import")
		}
	}
	f.onJoin = func() {
		f.invite = &tg.ChatInviteAlready{Chat: &tg.Chat{Title: "Test basic group", ID: 607}}
	}
	r = runJoin(t, opts, f.run)
	assertSecretAbsent(t, r, nil)
	if r.Status != "joined" || r.Target.PeerID != "607" || r.Identity != "peer_id" ||
		r.Membership != member || f.lastHash != syntheticInviteHash || f.joins != 1 {
		t.Fatalf("invite result = %+v, target = %+v, writes = %d", r, r.Target, f.joins)
	}
	for _, name := range []string{claimName, attemptName, receiptName, peerName} {
		data, err := os.ReadFile(filepath.Join(opts.PlanPath, name))
		if err != nil || strings.Contains(string(data), syntheticInviteHash) {
			t.Fatal("unexpected invite in join history")
		}
	}
	f.invite = &tg.ChatInviteAlready{Chat: &tg.Chat{Title: "Test basic group", ID: 608}}
	r = runJoin(t, opts, f.run)
	if r.Status != "uncertain" || r.Reason != "target_changed" || r.Membership != unknown || f.joins != 1 {
		t.Fatalf("later ID drift = %+v, writes = %d", r, f.joins)
	}
}

func TestInviteRequestChecksOnly(t *testing.T) {
	f := &fakeAPI{invite: &tg.ChatInvite{Title: "Test group", RequestNeeded: true},
		joinErr: tgerr.New(400, "INVITE_REQUEST_SENT")}
	opts, preview := prepare(t, privateOptions(t), f.run)
	if !preview.Target.Approval {
		t.Fatal("approval requirement missing from preview")
	}
	for range 2 {
		r := runJoin(t, opts, f.run)
		if r.Status != "requested" || r.Membership != notMember || r.Target.PeerID != "" || f.joins != 1 {
			t.Fatalf("pending = %+v, writes = %d", r, f.joins)
		}
	}
}

func TestInviteRefusesDriftAndPayment(t *testing.T) {
	t.Run("metadata drift", func(t *testing.T) {
		f := &fakeAPI{invite: &tg.ChatInvite{Title: "Test basic group"}}
		opts, _ := prepare(t, privateOptions(t), f.run)
		f.invite = &tg.ChatInvite{Title: "Other group"}
		r := runJoin(t, opts, f.run)
		if r.Status != "refused" || r.Reason != "target_changed" || f.joins != 0 {
			t.Fatalf("metadata drift = %+v, writes = %d", r, f.joins)
		}
	})
	t.Run("known ID drift", func(t *testing.T) {
		f := &fakeAPI{invite: &tg.ChatInvitePeek{Chat: &tg.Channel{ID: 608, Title: "Test group", Megagroup: true}}}
		opts, r := prepare(t, privateOptions(t), f.run)
		if r.Target.PeerID != "608" || r.Target.Kind != "supergroup" {
			t.Fatalf("peek target = %+v", r.Target)
		}
		f.invite = &tg.ChatInvitePeek{Chat: &tg.Channel{ID: 609, Title: "Test group", Megagroup: true}}
		r = runJoin(t, opts, f.run)
		if r.Status != "refused" || r.Reason != "target_changed" || f.joins != 0 {
			t.Fatalf("ID drift = %+v, writes = %d", r, f.joins)
		}
	})
	t.Run("paid invite", func(t *testing.T) {
		invite := &tg.ChatInvite{Title: "Test channel", Channel: true, Broadcast: true}
		invite.SetSubscriptionFormID(1)
		f := &fakeAPI{invite: invite}
		r := runJoin(t, privateOptions(t), f.run)
		if r.Status != "refused" || r.Reason != "payment_required" || f.joins != 0 {
			t.Fatalf("payment = %+v, writes = %d", r, f.joins)
		}
	})
	t.Run("diagnostics are redacted", func(t *testing.T) {
		f := &fakeAPI{invite: &tg.ChatInvite{Title: "Test basic group"}}
		opts, _ := prepare(t, privateOptions(t), f.run)
		f.joinErr = errors.New("lost reply for " + syntheticInviteHash)
		r := runJoin(t, opts, f.run)
		assertSecretAbsent(t, r, nil)
		if r.Status != "uncertain" {
			t.Fatalf("lost reply = %+v", r)
		}
		f.inviteErr = errors.New("invite check failed for " + syntheticInviteHash)
		r = runJoin(t, opts, f.run)
		assertSecretAbsent(t, r, nil)
		if r.Reason != "membership_check_failed" || f.joins != 1 {
			t.Fatalf("repeat = %+v, writes = %d", r, f.joins)
		}
	})
	t.Run("nonprivate source", func(t *testing.T) {
		opts := privateOptions(t)
		if err := os.Chmod(opts.InviteFile, 0644); err != nil {
			t.Fatal(err)
		}
		f := &fakeAPI{}
		r, err := join(context.Background(), opts, f.run)
		assertSecretAbsent(t, r, err)
		if err == nil || r != nil || f.checks != 0 {
			t.Fatal("insecure file was accepted")
		}
	})
}

type invokeFunc func(context.Context, bin.Encoder, bin.Decoder) error

func (f invokeFunc) Invoke(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
	return f(ctx, in, out)
}

func TestWriteEncoderCannotBeReplayed(t *testing.T) {
	for _, req := range []bin.Encoder{
		&tg.ChannelsJoinChannelRequest{Channel: &tg.InputChannel{ChannelID: 601, AccessHash: 799}},
		&tg.MessagesImportChatInviteRequest{Hash: syntheticInviteHash},
	} {
		var encoded bin.Encoder
		invoke := singleJoinEncoding()(invokeFunc(func(_ context.Context, in bin.Encoder, _ bin.Decoder) error {
			encoded = in
			return in.Encode(new(bin.Buffer))
		}))
		if err := invoke(context.Background(), req, nil); err != nil {
			t.Fatal(err)
		}
		if err := encoded.Encode(new(bin.Buffer)); !errors.Is(err, errJoinReplay) {
			t.Fatalf("re-encoding = %v", err)
		}
		if err := invoke(context.Background(), req, nil); !errors.Is(err, errJoinReplay) {
			t.Fatalf("second invocation = %v", err)
		}
	}
}
