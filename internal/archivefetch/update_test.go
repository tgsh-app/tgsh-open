package archivefetch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

func TestUpdateOnlyMissingLocalDay(t *testing.T) {
	opts := Options{DB: filepath.Join(t.TempDir(), "archive.sqlite"), Account: "default",
		Channel: "@sample", From: "2026-03-07", To: "2026-03-07", Timezone: "America/New_York"}
	const owner = 101
	start := int(time.Date(2026, 3, 7, 5, 0, 0, 0, time.UTC).Unix())
	boundary := start + 24*3600
	end := boundary + 23*3600 // Spring-forward day.
	var offsets, downloads []int
	var diagnostics bytes.Buffer
	payload := []byte{0, 1, 2, 255}
	document := func(id, date int) *tg.Message {
		msg := post(id, date)
		msg.Media = &tg.MessageMediaDocument{Document: &tg.Document{ID: int64(id), AccessHash: 2,
			Size: int64(len(payload))}}
		return msg
	}
	run := updateTestSession(t, channelID, owner, func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		switch req := in.(type) {
		case *tg.MessagesGetHistoryRequest:
			offsets = append(offsets, req.OffsetDate)
			var rows []tg.MessageClass
			switch req.OffsetDate {
			case boundary:
				rows = []tg.MessageClass{document(20, boundary-1), post(19, start-1)}
			case end:
				if !strings.Contains(diagnostics.String(), "  2026-03-08\n") || strings.Contains(diagnostics.String(), "2026-03-07") {
					t.Fatalf("plan before history request = %q", diagnostics.String())
				}
				rows = []tg.MessageClass{document(33, end), document(32, end-1), post(31, boundary), document(20, boundary-1)}
			default:
				t.Fatalf("unexpected history offset: %d", req.OffsetDate)
			}
			out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{Messages: rows}
		case *tg.UploadGetFileRequest:
			location := req.Location.(*tg.InputDocumentFileLocation)
			downloads = append(downloads, int(location.ID))
			out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: payload}
		default:
			t.Fatalf("unexpected RPC %T", req)
		}
		return nil
	})
	if _, err := fetch(t.Context(), opts, run); err != nil {
		t.Fatal(err)
	}
	initial, err := archivedb.Show(t.Context(), opts.DB, channelID)
	if err != nil || len(initial.Messages) != 1 || initial.Messages[0].Attachment == nil {
		t.Fatalf("initial archive = %+v, %v", initial, err)
	}

	opts.To = "2026-03-08"
	result, err := update(t.Context(), opts, run, &diagnostics)
	if err != nil {
		t.Fatal(err)
	}
	day := []string{opts.To}
	checkUpdateWindows(t, result, day, day, nil)
	if !slices.Equal(offsets, []int{boundary, end}) || !slices.Equal(downloads, []int{20, 32}) {
		t.Fatalf("history offsets = %v, downloads = %v", offsets, downloads)
	}
	p := archivedb.PlanHistory(t.Context(), opts.DB, archivedb.PlanOptions{CoverageOptions: opts.coverage(channelID, owner),
		Mode: "strict", AsOf: time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC), Types: []string{"photo", "document"}})
	if p.Decision != "satisfied" || !p.Files[0].ExpectedKnown || p.Files[0].Verified != 0 || !p.Files[1].ExpectedKnown || p.Files[1].Verified != 2 {
		t.Fatal(p)
	}
	view, err := archivedb.Show(t.Context(), opts.DB, channelID)
	if err != nil || len(view.Messages) != 3 || view.Messages[0].ID != 20 || view.Messages[1].ID != 31 ||
		view.Messages[2].ID != 32 || view.Messages[0].Attachment == nil ||
		view.Messages[0].Attachment.SHA256 != initial.Messages[0].Attachment.SHA256 || len(view.Messages[0].Observations) != 1 {
		t.Fatalf("updated archive = %+v, %v", view, err)
	}
	var extracted bytes.Buffer
	if err := archivedb.Extract(t.Context(), opts.DB, channelID, 20, &extracted); err != nil || !bytes.Equal(extracted.Bytes(), payload) {
		t.Fatalf("preserved attachment = %x, %v", extracted.Bytes(), err)
	}
	before, err := os.ReadFile(opts.DB)
	if err != nil {
		t.Fatal(err)
	}
	offsets, downloads = nil, nil
	diagnostics.Reset()
	result, err = update(t.Context(), opts, run, &diagnostics)
	if err != nil {
		t.Fatal(err)
	}
	checkUpdateWindows(t, result, nil, nil, nil)
	after, err := os.ReadFile(opts.DB)
	if err != nil || !bytes.Equal(before, after) || len(offsets) != 0 || len(downloads) != 0 {
		t.Fatalf("no-op changed archive or used history/files: %v, %v, %v", err, offsets, downloads)
	}
}

func TestUpdateOpenDayAcrossMidnight(t *testing.T) {
	const yesterday, today, tomorrow = "2026-03-07", "2026-03-08", "2026-03-09"
	dayEnd := time.Date(2026, 3, 9, 4, 0, 0, 0, time.UTC) // 23-hour day in New York.
	now := dayEnd.Add(-10 * time.Second)
	repeatStart := now.Add(2 * time.Second)
	opts := Options{DB: filepath.Join(t.TempDir(), "archive.sqlite"), Account: "sample",
		Channel: "sample", From: yesterday, To: tomorrow, Timezone: "America/New_York",
		clock: func() time.Time { return now }}
	scope := opts.coverage(channelID, 101)
	scope.To = yesterday
	seedEmptyFetch(t, opts.DB, scope)

	var historyEnds []int
	var secondPost, crossMidnight bool
	firstDate := int(now.Add(-time.Minute).Unix())
	run := updateTestSession(t, channelID, scope.OwnerID, func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		req, ok := in.(*tg.MessagesGetHistoryRequest)
		if !ok || req.OffsetID != 0 {
			t.Fatalf("unexpected RPC %+v", in)
		}
		historyEnds = append(historyEnds, req.OffsetDate)
		rows := []tg.MessageClass{post(23, int(dayEnd.Unix()))}
		if secondPost {
			rows = append(rows, post(22, int(repeatStart.Unix())))
		}
		rows = append(rows, post(21, firstDate), post(20, int(dayEnd.Add(-23*time.Hour).Unix())-1))
		if crossMidnight {
			now = dayEnd.Add(time.Second)
		}
		out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{Messages: rows}
		return nil
	})
	todayOpts := opts
	todayOpts.From, todayOpts.To = today, today
	initialEnd := int(now.Unix()) + 1
	if fetched, err := fetch(t.Context(), todayOpts, run); err != nil || fetched.Messages != 1 {
		t.Fatalf("fetch for open day = %+v, %v", fetched, err)
	}
	tomorrowOpts := opts
	tomorrowOpts.From = tomorrow
	if fetched, err := fetch(t.Context(), tomorrowOpts, run); err != nil || fetched.Messages != 0 ||
		!slices.Equal(historyEnds, []int{initialEnd}) {
		t.Fatalf("fetch for future day = %+v, %v, history ends %v", fetched, err, historyEnds)
	}

	secondPost, crossMidnight = true, true
	now = repeatStart
	repeatEnd := int(now.Unix()) + 1
	result, err := update(t.Context(), opts, run, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	checkUpdateWindows(t, result, []string{today}, nil, []string{today, tomorrow})
	scope.To = tomorrow
	report, err := archivedb.Coverage(t.Context(), opts.DB, scope)
	if err != nil || len(report.Observations) != 4 || len(report.Days) != 3 || report.Days[0].Status != "confirmed" ||
		report.Days[1].Status != "need_check" || report.Days[2].Status != "need_check" {
		t.Fatalf("coverage after crossing midnight = %+v, %v", report, err)
	}
	view, err := archivedb.Show(t.Context(), opts.DB, channelID)
	if err != nil || len(view.Messages) != 2 || view.Messages[0].ID != 21 || view.Messages[1].ID != 22 ||
		len(view.Messages[0].Observations) != 1 {
		t.Fatalf("archive after repeat = %+v, %v", view, err)
	}

	opts.To = today
	result, err = update(t.Context(), opts, run, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	checkUpdateWindows(t, result, []string{today}, []string{today}, nil)
	result, err = update(t.Context(), opts, run, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	checkUpdateWindows(t, result, nil, nil, nil)
	if !slices.Equal(historyEnds, []int{initialEnd, repeatEnd, int(dayEnd.Unix())}) {
		t.Fatalf("history ends = %v", historyEnds)
	}
	after, err := archivedb.Coverage(t.Context(), opts.DB, scope)
	if err != nil || len(after.Observations) != 5 || after.Days[1].Status != "confirmed" {
		t.Fatalf("coverage after closing the day = %+v, %v", after, err)
	}
	for _, before := range report.Observations {
		if !slices.ContainsFunc(after.Observations, func(o archivedb.CoverageObservation) bool { return o.ID == before.ID }) {
			t.Fatalf("lost attempt %s after retry", before.ID)
		}
	}
}

func TestUpdateKeepsDayWithMissingPhotoRemaining(t *testing.T) {
	opts := Options{DB: filepath.Join(t.TempDir(), "archive.sqlite"), Account: "example",
		Channel: "sample", From: "2026-01-01", To: "2026-01-02", Timezone: "UTC"}
	scope := opts.coverage(channelID, 101)

	var historyStarts []int
	run := updateTestSession(t, channelID, scope.OwnerID, func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		req, ok := in.(*tg.MessagesGetHistoryRequest)
		if !ok {
			t.Fatalf("unexpected RPC %T", in)
		}
		page := &tg.MessagesChannelMessages{}
		if req.OffsetID == 0 {
			historyStarts = append(historyStarts, req.OffsetDate)
			switch req.OffsetDate {
			case sampleDayStart + 86400:
				page.Messages = []tg.MessageClass{post(41, sampleDayStart)}
			case sampleDayStart + 2*86400:
				msg := post(42, sampleDayStart+86400)
				msg.Media = &tg.MessageMediaPhoto{Photo: &tg.PhotoEmpty{ID: 99}}
				page.Messages = []tg.MessageClass{msg}
			case sampleDayStart + 3*86400:
			default:
				t.Fatalf("unexpected day offset %d", req.OffsetDate)
			}
		}
		out.(*tg.MessagesMessagesBox).Messages = page
		return nil
	})
	adjacent := opts
	adjacent.To = adjacent.From
	if fetched, err := fetch(t.Context(), adjacent, run); err != nil || fetched.Messages != 1 {
		t.Fatalf("seed adjacent day = %+v, %v", fetched, err)
	}

	result, err := update(t.Context(), opts, run, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	p := archivedb.PlanHistory(t.Context(), opts.DB, archivedb.PlanOptions{CoverageOptions: scope,
		Mode: "strict", AsOf: time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC), Types: []string{"photo", "document"}})
	if p.Details == nil || p.Decision == "satisfied" || !p.Files[0].ExpectedKnown || p.Files[0].Missing != 1 || !p.Files[1].ExpectedKnown || p.Files[1].Verified != 0 {
		t.Fatal(p)
	}
	missingDay := []string{opts.To}
	checkUpdateWindows(t, result, missingDay, nil, missingDay)
	if files := result.UnavailableFiles[opts.To]; files.MissingFiles != 1 || files.UnsupportedFiles != 0 {
		t.Fatalf("update unavailable files = %+v", result.UnavailableFiles)
	}
	report, err := archivedb.Coverage(t.Context(), opts.DB, scope)
	if err != nil || len(report.Days) != 2 || report.Days[0].Status != "confirmed" || report.Days[1].Status != "need_check" ||
		len(report.Interrupted) != 0 || len(report.Unfinished) != 0 || len(report.Observations) != 2 ||
		!slices.ContainsFunc(report.Observations, func(o archivedb.CoverageObservation) bool {
			return o.From == opts.To && o.Outcome == "saved"
		}) {
		t.Fatalf("coverage after incomplete update = %+v, %v", report, err)
	}
	view, err := archivedb.Show(t.Context(), opts.DB, channelID)
	if err != nil || len(view.Messages) != 2 || view.Messages[0].ID != 41 || view.Messages[1].ID != 42 ||
		view.Messages[1].Attachment == nil || view.Messages[1].Attachment.Status != "missing" ||
		view.Messages[1].Attachment.MediaID != "99" {
		t.Fatalf("archive after incomplete update = %+v, %v", view, err)
	}

	fetchOpts := opts
	fetchOpts.From = opts.To
	fetched, err := fetch(t.Context(), fetchOpts, run)
	if err != nil || fetched.Messages != 1 || fetched.MissingFiles != 1 || fetched.UnsupportedFiles != 0 || fetched.StoredFiles != 0 {
		t.Fatalf("fetch with PhotoEmpty = %+v, %v", fetched, err)
	}

	historyStarts = nil
	opts.To = "2026-01-03"
	result, err = update(t.Context(), opts, run, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	checkUpdateWindows(t, result, []string{missingDay[0], opts.To}, []string{opts.To}, missingDay)
	if !slices.Equal(historyStarts, []int{sampleDayStart + 2*86400, sampleDayStart + 3*86400}) {
		t.Fatalf("history starts after retry = %v", historyStarts)
	}
}

func TestUpdateSevenDayGap(t *testing.T) {
	opts := Options{DB: filepath.Join(t.TempDir(), "archive.sqlite"), Account: "default",
		Channel: "@sample", From: "2026-01-01", To: "2026-01-09", Timezone: "UTC"}
	const owner = 101
	scope := opts.coverage(channelID, owner)
	for _, prior := range []struct {
		day, zone, account string
		channel, owner     int64
	}{
		{"2026-01-01", "UTC", opts.Account, channelID, owner},
		{"2026-01-09", "UTC", opts.Account, channelID, owner},
		{"2026-01-02", "UTC", opts.Account, channelID, 102},
		{"2026-01-03", "UTC", "other", channelID, owner},
		{"2026-01-04", "UTC", opts.Account, 726, owner},
		{"2026-01-05", "Europe/Berlin", opts.Account, channelID, owner}, // Partial UTC days.
	} {
		seed := scope
		seed.ChannelID, seed.OwnerID, seed.Account = prior.channel, prior.owner, prior.account
		seed.Window = archivedb.Window{From: prior.day, To: prior.day, Timezone: prior.zone}
		seedEmptyFetch(t, opts.DB, seed)
	}
	desktop := filepath.Join(t.TempDir(), "result.json")
	if err := os.WriteFile(desktop, []byte(`{"name":"Sample","type":"public_channel","id":725,"messages":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := archivedb.ImportWithOptions(t.Context(), opts.DB, "desktop", desktop, archivedb.ImportOptions{
		Account: opts.Account, ConfirmComplete: true,
		Window: archivedb.Window{From: "2026-01-06", To: "2026-01-06", Timezone: "UTC"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := archivedb.ImportWithOptions(t.Context(), opts.DB, "desktop", desktop, archivedb.ImportOptions{Account: opts.Account}); err != nil {
		t.Fatal(err)
	}

	var offsets []int
	run := updateTestSession(t, channelID, owner, func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		req := in.(*tg.MessagesGetHistoryRequest)
		offsets = append(offsets, req.OffsetDate)
		out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{}
		return nil
	})
	result, err := update(t.Context(), opts, run, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var days []string
	var wantOffsets []int
	for day := 2; day <= 8; day++ {
		days = append(days, fmt.Sprintf("2026-01-%02d", day))
		wantOffsets = append(wantOffsets, sampleDayStart+day*24*3600)
	}
	checkUpdateWindows(t, result, days, days, nil)
	if result.CoverageScope != scope.CoverageScope || result.ChannelID != channelID || !slices.Equal(offsets, wantOffsets) {
		t.Fatalf("history offsets = %v, want %v, result = %+v", offsets, wantOffsets, result)
	}
}

func TestUpdateSkippedCivilDay(t *testing.T) {
	opts := Options{DB: filepath.Join(t.TempDir(), "archive.sqlite"), Account: "default",
		Channel: "sample", From: "2011-12-29", To: "2011-12-31", Timezone: "Pacific/Apia"}
	scope := opts.coverage(channelID, 101)
	scope.To = scope.From
	seedEmptyFetch(t, opts.DB, scope)
	run := updateTestSession(t, channelID, scope.OwnerID, func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		req := in.(*tg.MessagesGetHistoryRequest)
		end := time.Date(2011, 12, 31, 10, 0, 0, 0, time.UTC).Unix()
		if int64(req.OffsetDate) != end {
			t.Fatalf("unexpected skipped-date request: %+v", req)
		}
		out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{}
		return nil
	})
	result, err := update(t.Context(), opts, run, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	day := []string{opts.To}
	checkUpdateWindows(t, result, day, day, nil)
}

func TestUpdateRequiresVerifiedScope(t *testing.T) {
	for _, scope := range []archivedb.CoverageScope{{Account: "default"}, {OwnerID: 101}} {
		opts := Options{DB: filepath.Join(t.TempDir(), "archive.sqlite"), Account: scope.Account,
			Channel: "sample", From: "2026-01-01", To: "2026-01-01", Timezone: "UTC"}
		run := func(ctx context.Context, read func(context.Context, *tg.Client, int64) error) error {
			// A missing owner or account must never become a wildcard coverage filter.
			return read(ctx, nil, scope.OwnerID)
		}
		result, err := update(t.Context(), opts, run, io.Discard)
		if result != nil || err == nil || !strings.Contains(err.Error(), "account and a verified owner") {
			t.Fatalf("unverified scope %+v returned %+v, %v", scope, result, err)
		}
	}
}

func TestUpdateInterruptedWindow(t *testing.T) {
	rpcErr := errors.New("synthetic history error")
	for _, scenario := range []string{"RPC failure", "cancelled", "publication failure"} {
		t.Run(scenario, func(t *testing.T) {
			temp := t.TempDir()
			t.Setenv("TMPDIR", temp)
			db := filepath.Join(t.TempDir(), "archive.sqlite")
			opts := Options{DB: db, Account: "default", Channel: "sample",
				From: "2026-01-01", To: "2026-01-04", Timezone: "UTC"}
			scope := opts.coverage(channelID, 101)
			scope.To = scope.From
			seedEmptyFetch(t, db, scope)
			scope.To = opts.To
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var offsets []int
			retry := false
			run := updateTestSession(t, channelID, scope.OwnerID, func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
				switch req := in.(type) {
				case *tg.MessagesGetHistoryRequest:
					if req.OffsetID == 0 {
						offsets = append(offsets, req.OffsetDate)
					}
					page := &tg.MessagesChannelMessages{}
					switch {
					case retry:
					case req.OffsetDate == sampleDayStart+2*86400:
						page.Messages = []tg.MessageClass{post(10, sampleDayStart+86400), post(9, sampleDayStart)}
					case req.OffsetDate == sampleDayStart+3*86400:
						msg := post(11, sampleDayStart+2*86400)
						msg.Media = &tg.MessageMediaDocument{Document: &tg.Document{ID: 11, AccessHash: 2, Size: 1}}
						page.Messages = []tg.MessageClass{msg}
					case req.OffsetID == 11:
						switch scenario {
						case "RPC failure":
							return rpcErr
						case "cancelled":
							cancel()
							out.(*tg.MessagesMessagesBox).Messages = page
							return nil // The client may finish the RPC as cancellation arrives.
						case "publication failure":
							dirs, err := os.ReadDir(temp)
							if err != nil || len(dirs) != 1 {
								t.Fatalf("staging directories = %v, %v", dirs, err)
							}
							if err := os.Remove(filepath.Join(temp, dirs[0].Name(), "11.bin")); err != nil {
								t.Fatal(err)
							}
						}
					default:
						t.Fatalf("unexpected history request: %+v", req)
					}
					out.(*tg.MessagesMessagesBox).Messages = page
				case *tg.UploadGetFileRequest:
					out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: []byte{1}}
				default:
					t.Fatalf("unexpected RPC %T", req)
				}
				return ctx.Err()
			})
			result, err := update(ctx, opts, run, io.Discard)
			outcome := "failed"
			switch scenario {
			case "RPC failure":
				if !errors.Is(err, rpcErr) {
					t.Fatalf("update error = %v", err)
				}
			case "cancelled":
				outcome = "cancelled"
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("update error = %v", err)
				}
			case "publication failure":
				if err == nil || !strings.Contains(err.Error(), "staged attachment is unavailable") {
					t.Fatalf("update error = %v", err)
				}
			}
			days := []string{"2026-01-02", "2026-01-03", "2026-01-04"}
			checkUpdateWindows(t, result, days, days[:1], days[1:])
			if !slices.Equal(offsets, []int{sampleDayStart + 2*86400, sampleDayStart + 3*86400}) {
				t.Fatalf("interrupted history offsets = %v", offsets)
			}
			view, err := archivedb.Show(t.Context(), db, channelID)
			if err != nil || len(view.Messages) != 1 || view.Messages[0].ID != 10 {
				t.Fatalf("archive after interruption = %+v, %v", view, err)
			}
			report, err := archivedb.Coverage(t.Context(), db, scope)
			if err != nil || len(report.Interrupted) != 1 || report.Interrupted[0].From != days[1] ||
				report.Interrupted[0].Outcome != outcome || len(report.Unfinished) != 0 ||
				len(report.Observations) != 2 || report.Days[1].Status != "confirmed" || report.Days[2].Status != "need_check" {
				t.Fatalf("coverage after interruption = %+v, %v", report, err)
			}
			dirs, err := os.ReadDir(temp)
			if err != nil || len(dirs) != 0 {
				t.Fatalf("staging directories after interruption = %v, %v", dirs, err)
			}

			retry = true
			offsets = nil
			result, err = update(t.Context(), opts, run, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			checkUpdateWindows(t, result, days[1:], days[1:], nil)
			if !slices.Equal(offsets, []int{sampleDayStart + 3*86400, sampleDayStart + 4*86400}) {
				t.Fatalf("retry history offsets = %v", offsets)
			}
		})
	}
}

func TestUpdateSessionFailureAfterPublication(t *testing.T) {
	opts := Options{DB: filepath.Join(t.TempDir(), "archive.sqlite"), Account: "default",
		Channel: "sample", From: "2026-01-01", To: "2026-01-02", Timezone: "UTC"}
	scope := opts.coverage(channelID, 101)
	scope.To = scope.From
	seedEmptyFetch(t, opts.DB, scope)
	run := updateTestSession(t, channelID, scope.OwnerID, func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		if _, ok := in.(*tg.MessagesGetHistoryRequest); !ok {
			t.Fatalf("unexpected RPC %T", in)
		}
		out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{}
		return nil
	})
	lateErr := errors.New("synthetic late session error")
	result, err := update(t.Context(), opts, func(ctx context.Context, read func(context.Context, *tg.Client, int64) error) error {
		if err := run(ctx, read); err != nil {
			return err
		}
		return lateErr
	}, io.Discard)
	if !errors.Is(err, lateErr) {
		t.Fatalf("update error = %v", err)
	}
	day := []string{opts.To}
	checkUpdateWindows(t, result, day, day, nil)
	scope.To = opts.To
	report, err := archivedb.Coverage(t.Context(), opts.DB, scope)
	if err != nil || len(report.Observations) != 2 || report.Days[1].Status != "confirmed" {
		t.Fatalf("coverage after session failure = %+v, %v", report, err)
	}
}

func updateTestSession(t *testing.T, channel, owner int64, invoke telegram.InvokeFunc) runSession {
	t.Helper()
	api := tg.NewClient(telegram.InvokeFunc(func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
		if req, ok := in.(*tg.ContactsResolveUsernameRequest); ok {
			if req.Username != "sample" {
				t.Fatalf("unexpected username %q", req.Username)
			}
			*out.(*tg.ContactsResolvedPeer) = tg.ContactsResolvedPeer{
				Peer: &tg.PeerChannel{ChannelID: channel}, Chats: []tg.ChatClass{
					&tg.Channel{ID: channel, Username: "Sample", Broadcast: true, AccessHash: 1},
				},
			}
			return nil
		}
		return invoke(ctx, in, out)
	}))
	return func(ctx context.Context, read func(context.Context, *tg.Client, int64) error) error {
		return read(ctx, api, owner)
	}
}

func seedEmptyFetch(t *testing.T, db string, scope archivedb.CoverageOptions) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "export.json")
	export := fmt.Sprintf(`{"channel":"sample","channel_id":%d,"from":%q,"to":%q,"timezone":%q,"messages":[]}`,
		scope.ChannelID, scope.From, scope.To, scope.Timezone)
	if err := os.WriteFile(path, []byte(export), 0600); err != nil {
		t.Fatal(err)
	}
	dates, err := parseDates(scope.From, scope.To, scope.Timezone)
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := archivedb.BeginFetchAt(t.Context(), db, scope, time.Unix(int64(dates.end), 0))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := attempt.Publish(t.Context(), path); err != nil {
		t.Fatal(err)
	}
}

func checkUpdateWindows(t *testing.T, result *UpdateResult, planned, completed, remaining []string) {
	t.Helper()
	if result == nil {
		t.Fatal("missing update result")
	}
	for _, list := range []struct {
		name string
		got  []archivedb.Window
		want []string
	}{
		{"planned", result.Planned, planned},
		{"completed", result.Completed, completed},
		{"remaining", result.Remaining, remaining},
	} {
		if list.got == nil || len(list.got) != len(list.want) {
			t.Fatalf("%s = %v, want %v", list.name, list.got, list.want)
		}
		for i, day := range list.want {
			want := archivedb.Window{From: day, To: day, Timezone: result.Timezone}
			if list.got[i] != want {
				t.Fatalf("%s[%d] = %v, want %v", list.name, i, list.got[i], want)
			}
		}
	}
}

func TestUpdateRejectsResolvedChannelMismatchBeforeArchiveAccess(t *testing.T) {
	db := filepath.Join(t.TempDir(), "archive.sqlite")
	opts := Options{DB: db, Account: "sample", Channel: "sample", From: "2026-01-01", To: "2026-01-01", Timezone: "UTC", ExpectedChannelID: channelID + 1}
	run := updateTestSession(t, channelID, 101, func(_ context.Context, in bin.Encoder, _ bin.Decoder) error {
		t.Fatalf("unexpected archive RPC %T", in)
		return nil
	})
	result, err := update(t.Context(), opts, run, io.Discard)
	if result != nil || !errors.Is(err, ErrChannelMismatch) {
		t.Fatalf("wrong channel: result=%+v err=%v", result, err)
	}
	if _, err := os.Stat(db); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("archive touched: %v", err)
	}
}
