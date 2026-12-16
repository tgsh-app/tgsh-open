package archivefetch

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/archiveplan"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

func executionFixture(t *testing.T) ExecuteOptions {
	t.Helper()
	opts := ExecuteOptions{DB: filepath.Join(t.TempDir(), "PRIVATE.sqlite"), Account: "demo", ExpectedOwner: "101", Channel: "sample", Online: true,
		Request: archiveplan.Request{Scope: archiveplan.Scope{Account: "demo", Owner: "101", PeerType: "channel", PeerID: "725", Feed: "main"},
			First: "2026-01-01", Last: "2026-01-01", Timezone: "UTC", Mode: "strict", Types: []string{"photo", "document"}}}
	seedEmptyFetch(t, opts.DB, archivedb.CoverageOptions{ChannelID: 999, CoverageScope: archivedb.CoverageScope{Account: "demo", OwnerID: 101}, Window: archivedb.Window{From: opts.Request.First, To: opts.Request.Last, Timezone: "UTC"}})
	return opts
}

func executionNow() time.Time { return time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC) }

func offlineExecution(t *testing.T, opts ExecuteOptions, decision string) {
	t.Helper()
	before, err := os.ReadFile(opts.DB)
	if err != nil {
		t.Fatal(err)
	}
	got, err := execute(t.Context(), opts, executionNow, func(Options, bool) runSession {
		t.Fatal("attempted to open a session")
		return nil
	})
	if decision == "" {
		if err == nil || got != nil {
			t.Fatalf("expected refusal, got %+v %v", got, err)
		}
	} else if err != nil || got == nil || got.After.Decision != decision || len(got.Steps) != 0 {
		t.Fatalf("want offline %q, got %+v %v", decision, got, err)
	}
	after, err := os.ReadFile(opts.DB)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("archive changed: %v", err)
	}
}

func TestExecuteLocalGuards(t *testing.T) {
	base := executionFixture(t)
	for _, change := range []func(*ExecuteOptions){
		func(o *ExecuteOptions) { o.Online = false },
		func(o *ExecuteOptions) { o.Account = "other" },
		func(o *ExecuteOptions) { o.ExpectedOwner = "102" },
		func(o *ExecuteOptions) { o.Request.Scope.Owner = "" },
		func(o *ExecuteOptions) { o.Request.Scope.Feed = "replies" },
		func(o *ExecuteOptions) { o.Request.Scope.PeerType = "chat" },
		func(o *ExecuteOptions) { o.Request.Scope.PeerID = "0725" },
		func(o *ExecuteOptions) { o.Request.Types = nil },
		func(o *ExecuteOptions) { o.Request.Types = []string{"document", "video"} },
		func(o *ExecuteOptions) { o.Request.Types = []string{"photo", "photo"} },
		func(o *ExecuteOptions) { o.Request.Mode = "invalid" },
		func(o *ExecuteOptions) { o.Request.Timezone = "Local" },
		func(o *ExecuteOptions) { o.Request.First = "2026-01-02" },
		func(o *ExecuteOptions) { o.Request.AsOf = executionNow().Add(-time.Hour) },
		func(o *ExecuteOptions) { o.Channel = "channel:725" },
	} {
		opts := base
		change(&opts)
		offlineExecution(t, opts, "")
	}
	opts := base
	opts.ExecutionForbidden = true
	offlineExecution(t, opts, "blocked")
	opts = base
	opts.Request.First, opts.Request.Last = "2026-05-01", "2026-05-01"
	offlineExecution(t, opts, "wait")
}

func TestExecuteGapsAndRepeat(t *testing.T) {
	opts := executionFixture(t)
	opts.Request.First, opts.Request.Last, opts.Request.Timezone = "2026-04-05", "2026-04-16", "Asia/Novosibirsk"
	seed := Options{DB: opts.DB, Account: "demo", Channel: "sample", From: "2026-04-10", To: "2026-04-15", Timezone: opts.Request.Timezone, clock: executionNow}
	empty := func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		if _, ok := in.(*tg.MessagesGetHistoryRequest); !ok {
			t.Fatalf("unexpected %T", in)
		}
		out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessages{}
		return nil
	}
	if _, err := fetch(t.Context(), seed, updateTestSession(t, 725, 101, empty)); err != nil {
		t.Fatal(err)
	}
	var offsets []int
	sessions := 0
	result, err := execute(t.Context(), opts, executionNow, func(o Options, files bool) runSession {
		sessions++
		if files || o.ExpectedOwner != "101" || o.Account != "demo" {
			t.Fatal("wrong session")
		}
		return updateTestSession(t, 725, 101, func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
			req := in.(*tg.MessagesGetHistoryRequest)
			if req.Peer.(*tg.InputPeerChannel).ChannelID != 725 {
				t.Fatal("wrong peer")
			}
			offsets = append(offsets, req.OffsetDate)
			return empty(ctx, in, out)
		})
	})
	want := []int{}
	for _, day := range []int{5, 6, 7, 8, 9, 16} {
		want = append(want, int(time.Date(2026, 4, day, 17, 0, 0, 0, time.UTC).Unix()))
	}
	if err != nil || sessions != 1 || !slices.Equal(offsets, want) || len(result.Steps) != 6 || result.Before.History != "partial" || result.After.Decision != "satisfied" {
		t.Fatalf("sessions %d offsets %v report %+v err %v", sessions, offsets, result, err)
	}
	offlineExecution(t, opts, "satisfied")
}

func TestExecuteIdentityBeforeReading(t *testing.T) {
	for _, test := range []string{"owner", "id", "group", "duplicate", "private_group"} {
		t.Run(test, func(t *testing.T) {
			opts := executionFixture(t)
			if test == "private_group" {
				opts.Channel = ""
			}
			owner := int64(101)
			if test == "owner" {
				owner++
			}
			calls := 0
			api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
				calls++
				switch in.(type) {
				case *tg.MessagesGetPinnedDialogsRequest:
					*out.(*tg.MessagesPeerDialogs) = tg.MessagesPeerDialogs{Dialogs: []tg.DialogClass{&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 725}}}, Chats: []tg.ChatClass{&tg.Channel{ID: 725, Megagroup: true, AccessHash: 1}}}
				case *tg.ContactsResolveUsernameRequest:
					if test == "id" {
						resolveBackfillFixture(out, 726)
						return nil
					}
					resolveBackfillFixture(out, 725)
					p := out.(*tg.ContactsResolvedPeer)
					if test == "group" {
						p.Chats[0].(*tg.Channel).Megagroup = true
					}
					if test == "duplicate" {
						p.Chats = append(p.Chats, p.Chats[0])
					}
				default:
					t.Fatalf("unexpected read %T", in)
				}
				return nil
			}))
			got, err := execute(t.Context(), opts, executionNow, func(Options, bool) runSession { return fakeArchiveSession(api, owner) })
			if err == nil || got == nil || len(got.Steps) != 0 || len(got.After.Evidence) != 0 || calls > 1 ||
				test == "owner" && (calls != 0 || !errors.Is(err, gotdconfig.ErrOwnerMismatch)) {
				t.Fatalf("%+v %v calls=%d", got, err, calls)
			}
		})
	}
}

func TestExecuteRecheckDay(t *testing.T) {
	for _, at := range []string{"before_session", "after_resolve", "partial", "during_update"} {
		t.Run(at, func(t *testing.T) {
			opts := executionFixture(t)
			if at == "during_update" {
				opts.Request.Last = "2026-01-02"
			}
			fill := func() {
				o := Options{DB: opts.DB, Account: "demo", Channel: "sample", From: opts.Request.Last, To: opts.Request.Last, Timezone: "UTC", clock: executionNow}
				if at == "partial" || at == "during_update" {
					o.clock = func() time.Time {
						v, _ := time.Parse(time.DateOnly, o.From)
						return v.Add(time.Second)
					}
				}
				if _, err := fetch(t.Context(), o, updateTestSession(t, 725, 101, func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
					out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessages{}
					return nil
				})); err != nil {
					t.Fatal(err)
				}
			}
			clocks, sessions, reads := 0, 0, 0
			now := func() time.Time {
				clocks++
				if at == "before_session" && clocks == 2 {
					fill()
				}
				return executionNow()
			}
			got, err := execute(t.Context(), opts, now, func(Options, bool) runSession {
				sessions++
				return fakeArchiveSession(tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
					switch req := in.(type) {
					case *tg.ContactsResolveUsernameRequest:
						resolveBackfillFixture(out, 725)
						if at != "during_update" {
							fill()
						}
					case *tg.MessagesGetHistoryRequest:
						reads++
						if at != "during_update" || req.OffsetDate != sampleDayStart+86400 {
							t.Fatalf("widened read %+v", req)
						}
						fill()
						out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessages{}
					default:
						t.Fatalf("unexpected %T", in)
					}
					return nil
				})), 101)
			})
			if err != nil || (sessions == 0) != (at == "before_session") || (reads == 1) != (at == "during_update") {
				t.Fatalf("%+v %v sessions=%d reads=%d", got, err, sessions, reads)
			}
			if at == "partial" || at == "during_update" {
				if got.After.Decision != "work" || len(got.After.Gaps) != 1 || got.After.Gaps[0].End.Sub(got.After.Gaps[0].Start) != 24*time.Hour-time.Second {
					t.Fatal(got.After)
				}
				offlineExecution(t, opts, "work")
			} else if got.After.Decision != "satisfied" {
				t.Fatal(got.After)
			}
		})
	}
}

func TestExecutePartialAndLateFailure(t *testing.T) {
	for _, late := range []bool{false, true} {
		opts := executionFixture(t)
		opts.Channel = ""
		opts.Request.Last = "2026-01-03"
		failure := errors.New("connection lost")
		count := 0
		api := tg.NewClient(typedUpdateChannelRPC(func(req *tg.MessagesGetHistoryRequest, out bin.Decoder) error {
			count++
			if count == 2 && !late {
				return failure
			}
			out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessages{}
			return nil
		}))
		got, err := execute(t.Context(), opts, executionNow, func(Options, bool) runSession {
			return func(ctx context.Context, read func(context.Context, *tg.Client, int64) error) error {
				if err := read(ctx, api, 101); err != nil {
					return nil
				} // session swallowed the callback error
				return failure
			}
		})
		if !errors.Is(err, failure) || got.Stop != "failed" || (got.After.Decision == "satisfied") != late ||
			!late && (count != 2 || len(got.After.Gaps) != 1 || got.After.Gaps[0].Start.Unix() != sampleDayStart+86400) {
			t.Fatalf("%+v %v", got, err)
		}
	}
}

// A real staged history pass supplies both the opaque file reference and
// the independent SQLite observation. Never construct an action by hand.
func executionMedia(t *testing.T, opts ExecuteOptions, state string) {
	t.Helper()
	fetchOpts := Options{DB: opts.DB, Account: "demo", Channel: "sample", From: opts.Request.First, To: opts.Request.Last, Timezone: "UTC", clock: executionNow}
	doc := backfillFixtureDocument(24, 124, 5, "old")
	doc.Message = "PRIVATE"
	doc.EditDate = sampleDayStart + 42
	if state == "missing" || state == "large" {
		d := doc.Media.(*tg.MessageMediaDocument).Document.(*tg.Document)
		d.AccessHash = 0
		if state == "large" {
			d.Size = archivedb.MaxAttachmentBytes + 1
		}
	}
	photo := post(21, sampleDayStart)
	photo.Media = &tg.MessageMediaPhoto{Photo: &tg.Photo{ID: 121, AccessHash: 1, Sizes: []tg.PhotoSizeClass{&tg.PhotoSize{Type: "x", W: 640, H: 480, Size: 3}}}}
	run := updateTestSession(t, 725, 101, func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		switch req := in.(type) {
		case *tg.MessagesGetHistoryRequest:
			out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{Messages: []tg.MessageClass{doc, photo, post(20, sampleDayStart-1)}}
		case *tg.UploadGetFileRequest:
			data := "abc"
			if _, ok := req.Location.(*tg.InputDocumentFileLocation); ok {
				if state != "stored" {
					t.Fatal("unrequested document download")
				}
				data = "hello"
			}
			out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: []byte(data)}
		default:
			t.Fatalf("unexpected %T", req)
		}
		return nil
	})
	if state == "omitted" {
		opts.Request.Types = []string{"photo"}
		got, err := execute(t.Context(), opts, executionNow, func(Options, bool) runSession { return run })
		if err != nil || got.After.Decision != "verify" || got.Steps[0].Status != "partial" {
			t.Fatalf("%+v %v", got, err)
		}
	} else if _, err := fetch(t.Context(), fetchOpts, run); err != nil {
		t.Fatal(err)
	}
}

func TestExecuteFileOnly(t *testing.T) {
	for _, test := range []string{"missing", "omitted", "proven", "revision", "moved", "lost", "large", "damaged", "stored", "owner"} {
		t.Run(test, func(t *testing.T) {
			opts := executionFixture(t)
			state := "missing"
			want, stop := "verify", "verify"
			switch test {
			case "proven":
				// An independent completed pass covers the history. The
				// later saved pass alone only proves attachment membership.
				seed := Options{DB: opts.DB, Account: "demo", Channel: "sample", From: opts.Request.First, To: opts.Request.Last, Timezone: "UTC",
					clock: func() time.Time { return executionNow().Add(-time.Hour) }}
				if _, err := fetch(t.Context(), seed, updateTestSession(t, 725, 101, func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
					out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessages{}
					return nil
				})); err != nil {
					t.Fatal(err)
				}
				want, stop = "satisfied", ""
			case "omitted", "large", "stored":
				state = test
			case "damaged", "lost":
				state = "stored"
			}
			executionMedia(t, opts, state)
			switch test {
			case "stored":
				offlineExecution(t, opts, "satisfied")
				return
			case "large":
				offlineExecution(t, opts, "verify")
				return
			case "damaged", "lost":
				db, err := sql.Open("sqlite", opts.DB)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				query := "UPDATE blobs SET data=X'48454C4C4F' WHERE length(data)=5"
				if test == "lost" {
					query = "DELETE FROM blobs WHERE length(data)=5"
				}
				if _, err := db.Exec(query); err != nil {
					t.Fatal(err)
				}
				offlineExecution(t, opts, "blocked")
				return
			}
			for _, name := range []string{"", "another"} {
				private := opts
				private.Channel = name
				offlineExecution(t, private, "work")
			}
			reads, uploads, sessions := 0, 0, 0
			result, err := execute(t.Context(), opts, executionNow, func(o Options, files bool) runSession {
				sessions++
				if !files {
					t.Fatal("opened update session for a file")
				}
				channel, owner := int64(725), int64(101)
				if test == "moved" {
					channel++
				}
				if test == "owner" {
					owner++
				}
				return updateTestSession(t, channel, owner, func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
					switch req := in.(type) {
					case *tg.ChannelsGetMessagesRequest:
						reads++
						if checkBackfillRequest(t, req) != 24 {
							t.Fatal("wrong message")
						}
						msg := backfillFixtureDocument(24, 124, 5, "fresh")
						msg.Message = "PRIVATE"
						msg.EditDate = sampleDayStart + 42
						if test == "revision" {
							msg.EditDate++
						}
						out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{Messages: []tg.MessageClass{msg}}
					case *tg.UploadGetFileRequest:
						uploads++
						if req.Location.(*tg.InputDocumentFileLocation).ID != 124 {
							t.Fatal("wrong file")
						}
						out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: []byte("hello")}
					default:
						t.Fatalf("unexpected %T", in)
					}
					return nil
				})
			})
			if sessions != 1 || result == nil || result.Before.Files[0].Verified != 1 || result.Before.Files[1].Missing != 1 {
				t.Fatalf("%+v %v", result, err)
			}
			if test == "owner" || test == "moved" || test == "revision" {
				if err == nil || uploads != 0 || (reads == 1) != (test == "revision") || result.After.Files[1].Missing != 1 {
					t.Fatalf("reads=%d uploads=%d %+v %v", reads, uploads, result, err)
				}
				return
			}
			if err != nil || reads != 1 || uploads != 1 || len(result.Steps) != 1 || result.Steps[0].Status != "stored" ||
				result.After.Files[1].Verified != 1 || result.After.Decision != want || result.Stop != stop {
				t.Fatalf("reads=%d uploads=%d %+v %v", reads, uploads, result, err)
			}
			raw, err := json.Marshal(result)
			if err != nil || bytes.Contains(raw, []byte("PRIVATE")) || bytes.Contains(raw, []byte("example.bin")) || bytes.Contains(raw, []byte("sample")) {
				t.Fatalf("%s %v", raw, err)
			}
			offlineExecution(t, opts, want)
		})
	}
}

func TestExecuteDoesNotExpandAfterProofLoss(t *testing.T) {
	opts := executionFixture(t)
	seed := Options{DB: opts.DB, Account: "demo", Channel: "sample", From: opts.Request.First, To: opts.Request.Last, Timezone: "UTC", clock: executionNow}
	empty := func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessages{}
		return nil
	}
	if _, err := fetch(t.Context(), seed, updateTestSession(t, 725, 101, empty)); err != nil {
		t.Fatal(err)
	}
	opts.Request.Last = "2026-01-02"
	got, err := execute(t.Context(), opts, executionNow, func(Options, bool) runSession {
		db, err := sql.Open("sqlite", opts.DB)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec("UPDATE coverage_observations SET outcome='failed' WHERE channel_id=725"); err != nil {
			t.Fatal(err)
		}
		return updateTestSession(t, 725, 101, func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
			if req := in.(*tg.MessagesGetHistoryRequest); req.OffsetDate != sampleDayStart+2*86400 {
				t.Fatalf("newly exposed day read: %+v", req)
			}
			return empty(ctx, in, out)
		})
	})
	if err != nil || len(got.Steps) != 1 || got.Steps[0].Day != "2026-01-02" || got.After.Decision != "work" || len(got.After.Gaps) != 1 || got.After.Gaps[0].Start.Unix() != sampleDayStart {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestExecuteDoesNotAuthorizeDiscoveredFile(t *testing.T) {
	for _, public := range []bool{false, true} {
		opts := executionFixture(t)
		if !public {
			opts.Channel = ""
		}
		history := func(_ *tg.MessagesGetHistoryRequest, out bin.Decoder) error {
			doc := backfillFixtureDocument(24, 124, 5, "old")
			doc.Media.(*tg.MessageMediaDocument).Document.(*tg.Document).AccessHash = 0
			out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{Messages: []tg.MessageClass{doc, post(20, sampleDayStart-1)}}
			return nil
		}
		got, err := execute(t.Context(), opts, executionNow, func(_ Options, files bool) runSession {
			if files {
				t.Fatal("unapproved file session")
			}
			if !public {
				return fakeArchiveSession(tg.NewClient(typedUpdateChannelRPC(history)), 101)
			}
			return updateTestSession(t, 725, 101, func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
				return history(in.(*tg.MessagesGetHistoryRequest), out)
			})
		})
		if err != nil || len(got.Steps) != 1 || got.Steps[0].Status != "partial" || got.After.Files[1].Missing != 1 ||
			(got.After.Decision == "work") != public {
			t.Fatalf("%+v %v", got, err)
		}
		if !public {
			opts.Channel = "sample" // a supplied name cannot create a route for a private pass
			offlineExecution(t, opts, "verify")
		}
	}
}
