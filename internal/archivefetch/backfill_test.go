package archivefetch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

func TestFetchAlbumAndBackfill(t *testing.T) {
	dir := t.TempDir()
	opts := BackfillOptions{
		Options: Options{DB: filepath.Join(dir, "archive.sqlite"), Account: "example", ExpectedOwner: "101",
			Channel: "@sample", From: "2026-01-01", To: "2026-01-01", Timezone: "UTC",
			clock: func() time.Time { return time.Unix(sampleDayStart+86400, 0) }},
		ChannelID: channelID, MessageIDs: []int64{12, 14, 14, 15, 16, 99},
	}
	const group = -9007199254740993
	savedPhoto, savedDoc := []byte{1, 2, 3}, []byte{3, 4}
	wanted := bytes.Repeat([]byte{7}, filePartSize+3)
	var historyCalls, uploadCalls int
	var messageCalls []int
	var offsets []int64
	api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		switch req := in.(type) {
		case *tg.ContactsResolveUsernameRequest:
			if req.Username != "sample" {
				t.Fatalf("unexpected username %q", req.Username)
			}
			resolveBackfillFixture(out, channelID)
		case *tg.MessagesGetHistoryRequest:
			historyCalls++
			page := &tg.MessagesChannelMessages{}
			if historyCalls != 1 {
				t.Fatalf("backfill or fetch reread history: %+v", req)
			}
			outside := post(11, sampleDayStart-1)
			outside.GroupedID = group
			photo := post(12, sampleDayStart)
			photo.GroupedID = group
			photo.Media = &tg.MessageMediaPhoto{Photo: &tg.Photo{ID: 112, AccessHash: 1,
				Sizes: []tg.PhotoSizeClass{&tg.PhotoSize{Type: "x", W: 50, H: 50, Size: len(savedPhoto)}}}}
			doc := backfillFixtureDocument(13, 113, int64(len(savedDoc)), "history")
			expired := backfillFixtureDocument(14, 114, int64(len(wanted)), "history")
			contact := post(15, sampleDayStart)
			contact.Media = &tg.MessageMediaContact{}
			doc.GroupedID, expired.GroupedID = group, group
			page.Messages = []tg.MessageClass{contact, expired, doc, photo, outside}
			out.(*tg.MessagesMessagesBox).Messages = page
		case *tg.ChannelsGetMessagesRequest:
			id := checkBackfillRequest(t, req)
			messageCalls = append(messageCalls, id)
			var msg *tg.Message
			switch id {
			case 14:
				ref := "stale"
				if len(messageCalls) == 2 {
					ref = "fresh"
				}
				msg = backfillFixtureDocument(id, 114, int64(len(wanted)), ref)
				msg.GroupedID = group
			case 16:
				msg = backfillFixtureDocument(id, 116, int64(len(savedDoc)), "fresh")
			default:
				t.Fatalf("unexpected source message %d", id)
			}
			out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{Messages: []tg.MessageClass{msg}}
		case *tg.UploadGetFileRequest:
			uploadCalls++
			var data []byte
			switch loc := req.Location.(type) {
			case *tg.InputPhotoFileLocation:
				if loc.ID != 112 || loc.ThumbSize != "x" {
					t.Fatalf("unexpected photo location: %+v", loc)
				}
				data = savedPhoto
			case *tg.InputDocumentFileLocation:
				switch loc.ID {
				case 113, 116:
					data = savedDoc
				case 114:
					switch string(loc.FileReference) {
					case "history":
						return tgerr.New(400, "FILE_REFERENCE_EXPIRED")
					case "stale":
						offsets = append(offsets, req.Offset)
						if req.Offset != 0 {
							return tgerr.New(400, "FILE_REFERENCE_EXPIRED")
						}
						data = make([]byte, filePartSize)
					case "fresh":
						offsets = append(offsets, req.Offset)
						data = wanted[req.Offset:min(req.Offset+filePartSize, int64(len(wanted)))]
					default:
						t.Fatalf("unexpected file reference: %q", loc.FileReference)
					}
				default:
					t.Fatalf("unexpected document location: %+v", loc)
				}
			default:
				t.Fatalf("unexpected file location: %T", loc)
			}
			out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: data}
		default:
			t.Fatalf("unexpected RPC %T", in)
		}
		return nil
	}))
	run := backfillFixtureSession(api, 101)
	fetched, err := fetch(t.Context(), opts.Options, run)
	if err != nil || fetched.Messages != 4 || fetched.StoredFiles != 2 || fetched.MissingFiles != 1 ||
		fetched.UnsupportedFiles != 1 || uploadCalls != 3 {
		t.Fatalf("live album fetch: %+v, %v, %d uploads", fetched, err, uploadCalls)
	}
	input := filepath.Join(dir, "omitted.json")
	if err := os.WriteFile(input, []byte(`{"channel":"sample","channel_id":725,"messages":[
		{"id":16,"date":1767225600,"text":"old caption","media":"document","original_name":"example.bin","size":2}
	]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if imported, err := archivedb.Import(t.Context(), opts.DB, "gotd", input); err != nil || imported.OmittedFiles != 1 {
		t.Fatalf("omitted attachment import: %+v, %v", imported, err)
	}
	view, err := archivedb.Show(t.Context(), opts.DB, channelID)
	if err != nil || len(view.Albums) != 1 || !reflect.DeepEqual(view.Albums[0], archivedb.Album{
		GroupedID: "-9007199254740993", MessageIDs: []int64{12, 13, 14}, Completeness: "unknown",
	}) || len(view.Messages) != 5 {
		t.Fatalf("offline album: %+v, %v", view, err)
	}
	if view.Messages[0].Attachment.Kind != "photo" || view.Messages[1].Attachment.Kind != "document" ||
		view.Messages[2].Attachment.Status != "missing" || view.Messages[3].Attachment.Status != "unsupported" ||
		view.Messages[3].Attachment.UnsupportedType != "messageMediaContact" || view.Messages[4].Attachment.Status != "omitted" {
		t.Fatalf("album attachments: %+v", view.Messages)
	}
	scope := opts.coverage(channelID, 101)
	coverage, err := archivedb.Coverage(t.Context(), opts.DB, scope)
	if err != nil || len(coverage.Days) != 1 || coverage.Days[0].Status != "need_check" ||
		len(coverage.Observations) != 1 || coverage.Observations[0].Outcome != "saved" {
		t.Fatalf("incomplete live fetch coverage: %+v, %v", coverage, err)
	}
	before, err := archivedb.Export(t.Context(), opts.DB, channelID, scope.Window)
	if err != nil || len(before.Observations) != 5 {
		t.Fatalf("initial export: %+v, %v", before, err)
	}
	wantResult := []BackfillFile{
		{MessageID: 12, Status: "already_stored", SHA256: fmt.Sprintf("%x", sha256.Sum256(savedPhoto))},
		{MessageID: 14, PreviousStatus: "missing", Status: "stored", SHA256: fmt.Sprintf("%x", sha256.Sum256(wanted))},
		{MessageID: 15, Status: "unsupported"},
		{MessageID: 16, PreviousStatus: "omitted", Status: "stored", SHA256: fmt.Sprintf("%x", sha256.Sum256(savedDoc))},
		{MessageID: 99, Status: "not_archived"},
	}
	got, err := backfill(t.Context(), opts, run)
	if got == nil || !reflect.DeepEqual(got.Files, wantResult) || err == nil ||
		!reflect.DeepEqual(messageCalls, []int{14, 14, 16}) ||
		!reflect.DeepEqual(offsets, []int64{0, filePartSize, 0, filePartSize}) || uploadCalls != 8 {
		t.Fatalf("backfill: %+v, %v, messages %v, offsets %v, uploads %d", got, err, messageCalls, offsets, uploadCalls)
	}
	// The fresh read satisfies the original document. The contact keeps
	// the totals open and the unrelated import adds no expectation.
	p := archivedb.PlanHistory(t.Context(), opts.DB, archivedb.PlanOptions{CoverageOptions: scope, Mode: "strict",
		AsOf: time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC), Types: []string{"photo", "document"}})
	if p.Details == nil || p.Files[0].ExpectedKnown || p.Files[1].ExpectedKnown || p.Files[0].Verified != 1 ||
		p.History != "unknown" || p.Files[1].Missing != 0 || p.Files[1].Verified != 2 {
		t.Fatal(p)
	}
	after, err := archivedb.Export(t.Context(), opts.DB, channelID, scope.Window)
	if err != nil || len(after.Observations) != 7 || !reflect.DeepEqual(before.Coverage, after.Coverage) {
		t.Fatalf("export after backfill: %+v, %v", after, err)
	}
	byKey := make(map[string]archivedb.ExportObservation)
	for _, o := range after.Observations {
		byKey[o.Key] = o
	}
	for _, o := range before.Observations {
		if !reflect.DeepEqual(o, byKey[o.Key]) {
			t.Fatalf("observation changed or lost: %+v", o)
		}
	}
	for id, want := range map[int64][]byte{12: savedPhoto, 13: savedDoc, 14: wanted, 16: savedDoc} {
		var out bytes.Buffer
		if err := archivedb.Extract(t.Context(), opts.DB, channelID, id, &out); err != nil || !bytes.Equal(out.Bytes(), want) {
			t.Fatalf("extract %d: %d bytes, %v", id, out.Len(), err)
		}
	}
	opts.MessageIDs = []int64{14, 16, 14}
	repeated, err := backfill(t.Context(), opts, run)
	if err != nil || repeated == nil || !reflect.DeepEqual(repeated.Files, []BackfillFile{
		{MessageID: 14, Status: "already_stored", SHA256: wantResult[1].SHA256},
		{MessageID: 16, Status: "already_stored", SHA256: wantResult[3].SHA256},
	}) || len(messageCalls) != 3 || uploadCalls != 8 {
		t.Fatalf("repeated backfill: %+v, %v, source %v, uploads %d", repeated, err, messageCalls, uploadCalls)
	}
	final, err := archivedb.Export(t.Context(), opts.DB, channelID, scope.Window)
	if err != nil || !reflect.DeepEqual(after, final) {
		t.Fatalf("repeat changed archive: %+v, %v", final, err)
	}
}

func TestBackfillPublishesOnlyForOwnerWhoReadFile(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.sqlite")
	input := filepath.Join(dir, "export.json")
	if err := os.WriteFile(input, []byte(`{"channel":"sample","channel_id":725,"messages":[
		{"id":14,"date":1767225600,"text":"Offline caption","media":"document","media_id":114,"size":2}
	]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := archivedb.Import(ctx, path, "gotd", input); err != nil {
		t.Fatal(err)
	}

	type checkpoint struct {
		owner  int64
		cursor string
	}
	read := func(saved *checkpoint) []archivedb.IncrementalObservation {
		t.Helper()
		result, err := archivedb.ExportIncremental(ctx, path, archivedb.IncrementalOptions{
			ChannelID: channelID, OwnerID: saved.owner, Cursor: saved.cursor, Limit: 10,
		})
		if err != nil || result.HasMore || result.NextCursor == "" {
			t.Fatalf("incremental page for %d: %+v, %v", saved.owner, result, err)
		}
		saved.cursor = result.NextCursor
		return result.Observations
	}
	first := checkpoint{owner: 101}
	second := checkpoint{owner: 102}
	var offline checkpoint
	if rows := read(&offline); len(rows) != 1 || rows[0].Text != "Offline caption" ||
		rows[0].Attachment == nil || rows[0].Attachment.Status != "omitted" {
		t.Fatalf("offline import: %+v", rows)
	}
	for _, owner := range []*checkpoint{&first, &second} {
		if rows := read(owner); len(rows) != 0 {
			t.Fatalf("offline import attributed to owner %d: %+v", owner.owner, rows)
		}
	}

	payload := []byte{4, 9}
	checksum := fmt.Sprintf("%x", sha256.Sum256(payload))
	downloaded := payload
	var lookups, uploads int
	blockRead := false
	api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		switch req := in.(type) {
		case *tg.ContactsResolveUsernameRequest:
			resolveBackfillFixture(out, channelID)
		case *tg.ChannelsGetMessagesRequest:
			lookups++
			id := checkBackfillRequest(t, req)
			var msg tg.MessageClass = &tg.MessageEmpty{ID: id}
			if !blockRead {
				fresh := backfillFixtureDocument(id, 114, int64(len(payload)), "fresh")
				fresh.Message = "Fresh caption"
				msg = fresh
			}
			out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{Messages: []tg.MessageClass{msg}}
		case *tg.UploadGetFileRequest:
			uploads++
			out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: downloaded}
		default:
			t.Fatalf("unexpected RPC %T", in)
		}
		return nil
	}))
	run := func(owner int64, status string, wantLookups, wantUploads int) {
		t.Helper()
		opts := BackfillOptions{Options: Options{DB: path, Account: "example",
			ExpectedOwner: fmt.Sprint(owner), Channel: "@sample"}, ChannelID: channelID, MessageIDs: []int64{14}}
		result, err := backfill(ctx, opts, backfillFixtureSession(api, owner))
		wantHash := checksum
		failed := status == "unavailable" || status == "conflict"
		if failed {
			wantHash = ""
		}
		if (err != nil) != failed || result == nil || len(result.Files) != 1 ||
			result.Files[0].Status != status || result.Files[0].SHA256 != wantHash ||
			lookups != wantLookups || uploads != wantUploads {
			t.Fatalf("owner %d backfill: %+v, %v, %d lookups, %d uploads", owner, result, err, lookups, uploads)
		}
	}
	run(first.owner, "stored", 1, 1)
	rows := read(&first)
	if len(rows) != 1 || rows[0].Text != "Fresh caption" ||
		rows[0].Attachment == nil || rows[0].Attachment.Status != "stored" || rows[0].Attachment.SHA256 != checksum {
		t.Fatalf("owner's late observation: %+v", rows)
	}
	key := rows[0].Key
	var extracted bytes.Buffer
	if err := archivedb.ExtractObservation(ctx, path, key, &extracted); err != nil || !bytes.Equal(extracted.Bytes(), payload) {
		t.Fatalf("exact late file: %x, %v", extracted.Bytes(), err)
	}
	if rows := read(&second); len(rows) != 0 {
		t.Fatalf("late observation given to second owner: %+v", rows)
	}
	run(first.owner, "already_stored", 1, 1)

	// A stored blob does not establish that the second owner could read it.
	blockRead = true
	run(second.owner, "unavailable", 2, 1)
	if rows := read(&second); len(rows) != 0 {
		t.Fatalf("unsuccessful read granted attribution: %+v", rows)
	}
	blockRead = false
	downloaded = []byte{2, 8}
	run(second.owner, "conflict", 3, 2)
	if rows := read(&second); len(rows) != 0 {
		t.Fatalf("conflicting payload granted attribution: %+v", rows)
	}
	downloaded = payload
	run(second.owner, "already_stored", 4, 3)
	if rows := read(&second); len(rows) != 1 || rows[0].Key != key {
		t.Fatalf("verified reread did not publish the same exact observation for the second owner: %+v", rows)
	}
	run(second.owner, "already_stored", 4, 3)
	for _, saved := range []*checkpoint{&first, &second, &offline} {
		if rows := read(saved); len(rows) != 0 {
			t.Fatalf("unexpected observations on replay for %d: %+v", saved.owner, rows)
		}
	}
}

func TestBackfillRejectsUnverifiedSource(t *testing.T) {
	for _, tc := range []struct {
		name, status     string
		lookups, uploads int
	}{
		{"owner mismatch", "", 0, 0},
		{"channel mismatch", "", 0, 0},
		{"message mismatch", "conflict", 1, 0},
		{"message peer mismatch", "conflict", 1, 0},
		{"message unavailable", "unavailable", 1, 0},
		{"media mismatch", "conflict", 1, 0},
		{"refreshed media mismatch", "conflict", 2, 1},
		{"second expiry", "failed", 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			opts := BackfillOptions{Options: Options{DB: filepath.Join(dir, "archive.sqlite"),
				Account: "example", ExpectedOwner: "101", Channel: "@sample"}, ChannelID: channelID, MessageIDs: []int64{14}}
			input := filepath.Join(dir, "export.json")
			if err := os.WriteFile(input, []byte(`{"channel":"sample","channel_id":725,"messages":[
				{"id":14,"date":1767225600,"text":"","media":"document","file":"missing.bin","media_id":114,"size":2}
			]}`), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := archivedb.Import(t.Context(), opts.DB, "gotd", input); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(opts.DB)
			if err != nil {
				t.Fatal(err)
			}
			var lookups, uploads int
			api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
				switch req := in.(type) {
				case *tg.ContactsResolveUsernameRequest:
					if tc.name == "owner mismatch" {
						t.Fatal("username resolved with unverified owner")
					}
					if tc.name == "channel mismatch" {
						resolveBackfillFixture(out, channelID+1)
					} else {
						resolveBackfillFixture(out, channelID)
					}
				case *tg.ChannelsGetMessagesRequest:
					lookups++
					id := checkBackfillRequest(t, req)
					msg := backfillFixtureDocument(id, 114, 2, "stale")
					var row tg.MessageClass = msg
					switch tc.name {
					case "message mismatch":
						msg.ID++
					case "message peer mismatch":
						msg.PeerID = &tg.PeerChannel{ChannelID: channelID + 1}
					case "message unavailable":
						row = &tg.MessageEmpty{ID: id}
					case "media mismatch":
						msg.Media = backfillFixtureDocument(id, 115, 2, "stale").Media
					case "refreshed media mismatch":
						if lookups == 2 {
							msg.Media = backfillFixtureDocument(id, 115, 2, "fresh").Media
						}
					}
					out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{Messages: []tg.MessageClass{row}}
				case *tg.UploadGetFileRequest:
					uploads++
					return tgerr.New(400, "FILE_REFERENCE_EXPIRED")
				default:
					t.Fatalf("unexpected RPC %T", in)
				}
				return nil
			}))
			var owner int64 = 101
			if tc.name == "owner mismatch" {
				owner++
			}
			result, err := backfill(t.Context(), opts, backfillFixtureSession(api, owner))
			if err == nil || lookups != tc.lookups || uploads != tc.uploads ||
				(tc.status == "" && result != nil) || (tc.status != "" && (result == nil ||
				len(result.Files) != 1 || result.Files[0].Status != tc.status || result.Files[0].SHA256 != "")) {
				t.Fatalf("backfill: %+v, %v, lookups %d, uploads %d", result, err, lookups, uploads)
			}
			after, err := os.ReadFile(opts.DB)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("unsuccessful backfill changed the archive: %v", err)
			}
		})
	}
}

func resolveBackfillFixture(out bin.Decoder, id int64) {
	*out.(*tg.ContactsResolvedPeer) = tg.ContactsResolvedPeer{
		Peer:  &tg.PeerChannel{ChannelID: id},
		Chats: []tg.ChatClass{&tg.Channel{ID: id, Username: "sample", Broadcast: true, AccessHash: 1}},
	}
}

func checkBackfillRequest(t *testing.T, req *tg.ChannelsGetMessagesRequest) int {
	t.Helper()
	channel, ok := req.Channel.(*tg.InputChannel)
	if !ok || channel.ChannelID != channelID || channel.AccessHash != 1 || len(req.ID) != 1 {
		t.Fatalf("unexpected source request: %+v", req)
	}
	id, ok := req.ID[0].(*tg.InputMessageID)
	if !ok {
		t.Fatalf("unexpected message selector: %T", req.ID[0])
	}
	return id.ID
}

func backfillFixtureDocument(id int, mediaID, size int64, ref string) *tg.Message {
	msg := post(id, sampleDayStart)
	msg.Media = &tg.MessageMediaDocument{Document: &tg.Document{ID: mediaID, AccessHash: 1, FileReference: []byte(ref),
		Size: size, Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeFilename{FileName: "example.bin"}}}}
	return msg
}

func backfillFixtureSession(api *tg.Client, ownerID int64) runSession {
	return func(ctx context.Context, read func(context.Context, *tg.Client, int64) error) error {
		return read(ctx, api, ownerID)
	}
}

func TestBackfillPlanUsesFreshProfileRead(t *testing.T) {
	for _, edited := range []bool{false, true} {
		t.Run(fmt.Sprintf("edit-on-refresh=%t", edited), func(t *testing.T) {
			ctx := t.Context()
			now := time.Unix(sampleDayStart+86400, 0)
			opts := BackfillOptions{
				Options: Options{DB: filepath.Join(t.TempDir(), "archive.sqlite"), Account: "first", ExpectedOwner: "101",
					Channel: "sample", From: "2026-01-01", To: "2026-01-01", Timezone: "UTC", clock: func() time.Time { return now }},
				ChannelID: channelID, MessageIDs: []int64{14},
			}
			other := opts
			other.Account = "second"
			reads, uploads := 0, 0
			api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
				switch req := in.(type) {
				case *tg.ContactsResolveUsernameRequest:
					resolveBackfillFixture(out, channelID)
				case *tg.MessagesGetHistoryRequest:
					msg := backfillFixtureDocument(14, 114, 2, "history")
					msg.EditDate = sampleDayStart + 1
					out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{Messages: []tg.MessageClass{msg, post(13, sampleDayStart-1)}}
				case *tg.ChannelsGetMessagesRequest:
					reads++
					msg := backfillFixtureDocument(checkBackfillRequest(t, req), 114, 2, "fresh")
					msg.EditDate = sampleDayStart + 1
					if edited && reads == 2 {
						msg.EditDate++
					}
					out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{Messages: []tg.MessageClass{msg}}
				case *tg.UploadGetFileRequest:
					uploads++
					if uploads <= 3 {
						return tgerr.New(400, "FILE_REFERENCE_EXPIRED")
					}
					out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: []byte{1, 2}}
				default:
					t.Fatalf("unexpected RPC %T", in)
				}
				return nil
			}))
			run := backfillFixtureSession(api, 101)
			for _, profile := range []BackfillOptions{opts, other} {
				got, err := fetch(ctx, profile.Options, run)
				if err != nil || got.MissingFiles != 1 {
					t.Fatalf("fetch %+v %v", got, err)
				}
			}
			now = now.Add(time.Second)
			for i, profile := range []BackfillOptions{opts, other} {
				got, err := backfill(ctx, profile, run)
				if err != nil || got == nil || len(got.Files) != 1 || got.Files[0].Status != []string{"stored", "already_stored"}[i] || reads != 2 || uploads != 4 {
					t.Fatalf("backfill %+v %v reads=%d uploads=%d", got, err, reads, uploads)
				}
				p := archivedb.PlanHistory(ctx, profile.DB, archivedb.PlanOptions{CoverageOptions: profile.coverage(channelID, 101), Mode: "strict", AsOf: now, Types: []string{"document"}})
				verified := 0
				if i == 0 && !edited {
					verified = 1
				}
				if p.Details == nil || p.History != "unknown" || p.Decision != "verify" || !p.Files[0].ExpectedKnown || p.Files[0].Verified != verified || p.Files[0].Missing != 1-verified {
					t.Fatalf("profile %s plan %+v", profile.Account, p.Details)
				}
			}
		})
	}
}
