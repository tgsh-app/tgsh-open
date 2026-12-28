package archivefetch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

type BackfillOptions struct {
	Options
	ChannelID  int64
	MessageIDs []int64
}

type BackfillResult struct {
	ChannelID int64 `json:"channel_id"`
	archivedb.CoverageScope
	Files []BackfillFile `json:"files"`
}

type BackfillFile struct {
	MessageID      int64  `json:"message_id"`
	Status         string `json:"status"`
	PreviousStatus string `json:"previous_status,omitempty"`
	SHA256         string `json:"sha256,omitempty"`
	Before         string `json:"before,omitempty"`
	Action         string `json:"action,omitempty"`
	After          string `json:"after,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

func Backfill(ctx context.Context, opts BackfillOptions, diagnostics io.Writer) (*BackfillResult, error) {
	return backfill(ctx, opts, liveSession(opts.Options, diagnostics))
}

func backfill(ctx context.Context, opts BackfillOptions, run runSession) (*BackfillResult, error) {
	if strings.TrimSpace(opts.DB) == "" || strings.TrimSpace(opts.Account) == "" || opts.ExpectedOwner == "" ||
		opts.ChannelID <= 0 || len(opts.MessageIDs) == 0 {
		return nil, errors.New("archive backfill requires --db, --account, --expect-owner, --channel-id and at least one --message")
	}
	username := strings.TrimPrefix(opts.Channel, "@")
	if !usernamePattern.MatchString(username) {
		return nil, errors.New("--channel must be a public channel username")
	}
	if err := gotdconfig.ValidateExpectedOwner(opts.ExpectedOwner); err != nil {
		return nil, err
	}
	for _, id := range opts.MessageIDs {
		if id <= 0 || id > math.MaxInt32 {
			return nil, errors.New("--message must be a positive 32-bit Telegram message ID")
		}
	}
	var result *BackfillResult
	var callbackErr error
	runErr := run(ctx, func(ctx context.Context, api *tg.Client, ownerID int64) (err error) {
		defer func() { callbackErr = err }()
		if strconv.FormatInt(ownerID, 10) != opts.ExpectedOwner {
			return gotdconfig.ErrOwnerMismatch
		}
		channel, err := resolveChannel(ctx, api, username)
		if err != nil {
			return err
		}
		if channel.ChannelID != opts.ChannelID {
			return fmt.Errorf("username resolves to channel %d, expected channel %d", channel.ChannelID, opts.ChannelID)
		}
		result = &BackfillResult{ChannelID: channel.ChannelID,
			CoverageScope: archivedb.CoverageScope{Account: opts.Account, OwnerID: ownerID}, Files: []BackfillFile{}}
		seen := make(map[int64]bool)
		var failures error
		for _, id := range opts.MessageIDs {
			if seen[id] {
				continue
			}
			seen[id] = true
			if err := ctx.Err(); err != nil {
				return errors.Join(failures, err)
			}
			file, err := backfillFile(ctx, api, channel, opts.Options, id, ownerID, nil)
			result.Files = append(result.Files, file)
			if err != nil {
				failures = errors.Join(failures, fmt.Errorf("message %d: %w", id, err))
				var wait floodWaitStopped
				if errors.As(err, &wait) {
					break
				}
			}
		}
		return failures
	})
	if callbackErr != nil && !errors.Is(runErr, callbackErr) {
		runErr = errors.Join(callbackErr, runErr)
	}
	if runErr != nil {
		return result, runErr
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if result == nil {
		return nil, errors.New("Telegram connection ended before archive backfill")
	}
	return result, nil
}

func backfillFile(ctx context.Context, api *tg.Client, channel *tg.InputPeerChannel, opts Options, id, owner int64, planned *archivedb.FileTarget) (file BackfillFile, err error) {
	file = BackfillFile{MessageID: id, Status: "failed"}
	defer func() {
		if errors.Is(err, archivedb.ErrAttachmentConflict) {
			file.Status = "conflict"
		}
		if errors.Is(err, errSourceUnavailable) {
			file.Status = "unavailable"
		}
	}()
	target, err := archivedb.ReadAttachmentTargetForOwner(ctx, opts.DB, channel.ChannelID, id, owner)
	if err != nil {
		return restoreFile(ctx, api, channel, opts, id, owner, err)
	}
	if planned != nil && (id != planned.Message || target.Status != "missing" && target.Status != "omitted") {
		return file, archivedb.ErrAttachmentConflict
	}
	switch target.Status {
	case "already_stored":
		file.Status, file.SHA256 = target.Status, target.SHA256
		return file, nil
	case "missing", "omitted":
		file.PreviousStatus = target.Status
	case archivedb.BackfillNeedsOwnerRead:
		// Record a fresh read by this owner before reusing a matching blob.
	default:
		file.Status = target.Status
		return file, fmt.Errorf("archive attachment status is %s", target.Status)
	}
	message, err := sourceMessage(ctx, api, channel, int(id))
	if err != nil {
		return file, err
	}
	read := archivedb.BackfillRead{Planned: planned, Account: opts.Account, EditDate: int64(message.EditDate), Now: opts.now}
	fresh, location := messageMedia(message)
	if fresh.Media == "unsupported" {
		file.Status = "unsupported"
		return file, fmt.Errorf("source media type %s is unsupported", fresh.Attachment.UnsupportedType)
	}
	if location == nil {
		return file, errSourceUnavailable
	}
	if err := target.Match(fresh); err != nil {
		return file, err
	}
	if planned != nil {
		if err := planned.Match(read.EditDate, fresh); err != nil {
			return file, err
		}
	}
	a := fresh.Attachment
	if *a.Size > archivedb.MaxAttachmentBytes {
		return file, errors.New("attachment exceeds 64 MiB")
	}
	a.Path = attachmentPath(message.ID, a.OriginalName)
	var data bytes.Buffer
	if err := downloadAttachment(ctx, api, &data, location, *a.Size); err != nil {
		if !tgerr.Is(err, "FILE_REFERENCE_EXPIRED") {
			return file, err
		}
		message, err := sourceMessage(ctx, api, channel, int(id))
		if err != nil {
			return file, err
		}
		refreshed, newLocation := messageMedia(message)
		if newLocation == nil {
			return file, errSourceUnavailable
		}
		if planned != nil {
			if err := planned.Match(int64(message.EditDate), refreshed); err != nil {
				return file, err
			}
		}
		b := refreshed.Attachment
		if fresh.Date != refreshed.Date || fresh.GroupedID != refreshed.GroupedID ||
			a.Kind != b.Kind || a.MediaID != b.MediaID || a.Rendition != b.Rendition ||
			*a.Size != *b.Size {
			return file, fmt.Errorf("%w after file reference refresh", archivedb.ErrAttachmentConflict)
		}
		// The existing download tolerates a caption or filename edit.
		// Bytes from that refresh cannot attest to the first revision.
		if read.EditDate != int64(message.EditDate) || fresh.Text != refreshed.Text || a.OriginalName != b.OriginalName {
			read = archivedb.BackfillRead{}
		}
		data.Reset()
		if err := downloadAttachment(ctx, api, &data, newLocation, *a.Size); err != nil {
			return file, err
		}
	}
	saved, err := archivedb.StoreBackfilledRead(ctx, opts.DB, channel.ChannelID, id, owner, fresh, data.Bytes(), read)
	if err != nil {
		return file, err
	}
	file.Status, file.SHA256 = saved.Status, saved.SHA256
	return file, nil
}

var errSourceUnavailable = errors.New("source message or attachment is unavailable")

func sourceMessage(ctx context.Context, api *tg.Client, channel *tg.InputPeerChannel, id int) (*tg.Message, error) {
	const method = "channels.getMessages"
	result, err := api.ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{
		Channel: &tg.InputChannel{ChannelID: channel.ChannelID, AccessHash: channel.AccessHash},
		ID:      []tg.InputMessageClass{&tg.InputMessageID{ID: id}},
	})
	if err != nil {
		if tgerr.Is(err, "MSG_ID_INVALID") {
			return nil, fmt.Errorf("%w: %s: %w", errSourceUnavailable, method, err)
		}
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	rows, err := messageRows(result, method, 1)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errSourceUnavailable
	}
	if empty, ok := rows[0].(*tg.MessageEmpty); ok && empty != nil && empty.ID == id {
		return nil, errSourceUnavailable
	}
	msg, ok := rows[0].(*tg.Message)
	if ok && msg != nil && msg.ID == id {
		if peer, ok := msg.PeerID.(*tg.PeerChannel); ok && peer != nil && peer.ChannelID == channel.ChannelID {
			return msg, nil
		}
	}
	return nil, fmt.Errorf("%w: %s returned an unexpected message or channel", archivedb.ErrAttachmentConflict, method)
}
