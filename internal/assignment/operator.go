package assignment

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/tgsh-app/tgsh-open/internal/archivefetch"
	"github.com/tgsh-app/tgsh-open/internal/planfile"
)

// Continue runs the ordinary archive update under the assignment lock. Its
// report remains available even when an update is interrupted.
func Continue(ctx context.Context, dir string, current Session, opts archivefetch.Options, diagnostics io.Writer) (*archivefetch.UpdateResult, error) {
	var result *archivefetch.UpdateResult
	err := continueWith(ctx, dir, current, opts, diagnostics, func(ctx context.Context, o archivefetch.Options, w io.Writer) (*archivefetch.UpdateResult, error) {
		var err error
		result, err = archivefetch.Update(ctx, o, w)
		return result, err
	})
	return result, err
}

// Cancel records cancellation under the same lock used by continuation.
func Cancel(ctx context.Context, dir string, current Session) error {
	return WithExclusive(ctx, dir, func() error {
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
		var claim Claim
		if _, err := planfile.Read(root, ClaimName, &claim); err == nil || !errors.Is(err, os.ErrNotExist) {
			return errors.New("assignment claim requires executor reconciliation")
		}
		if rec.Schema != Schema || !validRecord(rec) || rec.Session != current {
			return errors.New("assignment session or record mismatch")
		}
		if rec.State == "completed" {
			return errors.New("assignment already completed")
		}
		if rec.State == "cancelled" {
			return nil
		}
		rec.State = "cancelled"
		return replaceRecord(root, digest, rec)
	})
}
