package assignment

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/tgsh-app/tgsh-open/internal/archivefetch"
	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

// continueWith is an internal orchestration scaffold. It must not be exposed
// until the archive update reuses verified attachment revisions on retries.
type updateFunc func(context.Context, archivefetch.Options, io.Writer) (*archivefetch.UpdateResult, error)

func continueWith(ctx context.Context, dir string, current Session, opts archivefetch.Options, diagnostics io.Writer, update updateFunc) error {
	if diagnostics == nil {
		return errors.New("assignment requires diagnostics")
	}
	return WithExclusive(ctx, dir, func() error {
		root, err := planfile.Open(dir)
		if err != nil {
			return err
		}
		var saved Record
		_, err = planfile.Read(root, RecordName, &saved)
		var claim Claim
		_, claimErr := planfile.Read(root, ClaimName, &claim)
		root.Close()
		if err != nil {
			return err
		}
		if claimErr == nil || !errors.Is(claimErr, os.ErrNotExist) {
			return errors.New("assignment claim requires executor reconciliation")
		}
		if saved.Schema != Schema || !validRecord(saved) || saved.Session != current {
			return errors.New("assignment session or record mismatch")
		}
		if opts.Account != current.Account || opts.From != saved.Goal.From || opts.To != saved.Goal.To || opts.Timezone != saved.Goal.Timezone || opts.PeerType != "" || opts.PeerID != "" {
			return errors.New("archive options do not match assignment")
		}
		if opts.ExpectedOwner != "" && opts.ExpectedOwner != strconv.FormatInt(current.Owner, 10) {
			return errors.New("archive owner does not match assignment")
		}
		if opts.ExpectedChannelID != 0 && opts.ExpectedChannelID != current.Peer {
			return errors.New("archive channel does not match assignment")
		}
		// Recheck the archive before reporting success for a completed run.
		if saved.State == "completed" {
			if len(saved.Remaining) != 0 {
				return errors.New("completed assignment has remaining windows")
			}
			result := diagnose(ctx, dir, opts.DB, current, time.Now(), time.Minute, true)
			if result.Status != "resumable" || result.Archive == nil || result.Archive.Decision != "satisfied" {
				return fmt.Errorf("completed assignment verification: %s/%s", result.Status, result.Reason)
			}
			for _, f := range result.Archive.Files {
				if !f.ExpectedKnown || f.Missing+f.Damaged+f.Unavailable+f.Unverified != 0 {
					return errors.New("completed assignment files are not verified")
				}
			}
			return nil
		}
		now := time.Now()
		// Reconciliation refuses claims, even stale claims: the old claim protocol
		// has no fencing and cannot safely be combined with the directory lock.
		if _, err := reconcile(ctx, dir, opts.DB, current, now, time.Minute); err != nil {
			return err
		}
		result := Diagnose(ctx, dir, opts.DB, current, now, time.Minute)
		if result.Status != "resumable" {
			return fmt.Errorf("assignment %s: %s", result.Status, result.Reason)
		}
		rec := result.Record
		opts.ExpectedOwner = strconv.FormatInt(current.Owner, 10)
		opts.ExpectedChannelID = current.Peer
		if len(rec.Remaining) == 0 {
			return completeRecord(dir)
		}
		_, updateErr := update(ctx, opts, diagnostics)
		// The update may have published a complete window immediately before an
		// interruption. Re-read independent evidence even when ctx is cancelled.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, reconcileErr := reconcile(cleanup, dir, opts.DB, current, time.Now(), time.Minute)
		if reconcileErr != nil {
			return errors.Join(updateErr, reconcileErr)
		}
		if updateErr != nil {
			return updateErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		result = Diagnose(cleanup, dir, opts.DB, current, time.Now(), time.Minute)
		if result.Status != "resumable" {
			return fmt.Errorf("assignment %s: %s", result.Status, result.Reason)
		}
		if len(result.Record.Remaining) == 0 {
			return completeRecord(dir)
		}
		return errors.New("assignment has remaining windows")
	})
}

func completeRecord(dir string) error {
	root, err := planfile.Open(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	var rec Record
	digest, err := planfile.Read(root, RecordName, &rec)
	if err != nil {
		return err
	}
	if len(rec.Remaining) != 0 {
		return errors.New("assignment still has remaining windows")
	}
	rec.State = "completed"
	return replaceRecord(root, digest, rec)
}
