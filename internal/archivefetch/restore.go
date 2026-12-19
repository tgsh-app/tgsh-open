package archivefetch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
)

func restoreFile(ctx context.Context, api *tg.Client, channel *tg.InputPeerChannel, opts Options, id, owner int64, original error) (file BackfillFile, err error) {
	file = BackfillFile{MessageID: id, Status: "failed", Action: "none"}
	username := strings.TrimPrefix(opts.Channel, "@")
	target, err := archivedb.ReadRestoreTarget(ctx, opts.DB, opts.Account, username, channel.ChannelID, id, owner)
	if err != nil {
		return file, errors.Join(original, err)
	}
	file.Before, file.After, file.SHA256 = target.State, target.State, target.SHA256
	if target.State == "verified" {
		file.Status, file.Reason = "already_stored", "already_restored"
		return file, nil
	}
	if target.State != "missing" && target.State != "damaged" {
		file.Reason = "unverified"
		return file, archivedb.ErrRestoreEvidence
	}
	file.Action = "restore"
	defer func() {
		switch {
		case errors.Is(err, archivedb.ErrRestoreVersion), errors.Is(err, archivedb.ErrAttachmentConflict):
			file.Reason = "version_mismatch"
		case errors.Is(err, archivedb.ErrRestoreSize):
			file.Reason = "size_mismatch"
		case errors.Is(err, archivedb.ErrRestoreHash):
			file.Reason = "hash_mismatch"
		case errors.Is(err, errSourceUnavailable):
			file.Reason = "source_unavailable"
		case err != nil:
			file.Reason = "rollback"
		}
	}()
	msg, err := sourceMessage(ctx, api, channel, int(id))
	if err != nil {
		if !errors.Is(err, archivedb.ErrAttachmentConflict) {
			err = fmt.Errorf("%w: %v", errSourceUnavailable, err)
		}
		return file, err
	}
	fresh, location := messageMedia(msg)
	if err = target.Match(id, fresh, int64(msg.EditDate)); err != nil {
		return file, err
	}
	if location == nil {
		return file, errSourceUnavailable
	}
	var data bytes.Buffer
	if err = downloadAttachment(ctx, api, &data, location, target.Size); err != nil {
		if strings.Contains(err.Error(), "downloaded attachment exceeds") || strings.Contains(err.Error(), "downloaded attachment is shorter") {
			return file, fmt.Errorf("%w: %v", archivedb.ErrRestoreSize, err)
		}
		return file, fmt.Errorf("%w: %v", errSourceUnavailable, err)
	}
	saved, err := archivedb.RestoreStored(ctx, opts.DB, opts.Account, username, channel.ChannelID, id, owner, target, fresh, int64(msg.EditDate), data.Bytes())
	if err != nil {
		return file, err
	}
	file.Status, file.After, file.Reason = "restored", saved.State, "restored"
	return file, nil
}
