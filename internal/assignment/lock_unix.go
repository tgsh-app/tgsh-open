//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package assignment

import (
	"context"
	"errors"
	"os"

	"github.com/tgsh-app/tgsh-open/internal/planfile"
	"golang.org/x/sys/unix"
)

// ErrCompetitor means another executor still holds the assignment lock.
var ErrCompetitor = errors.New("assignment blocked by competitor")

// WithExclusive holds a kernel lock for the entire callback, including while
// the process is stopped. It never takes ownership based on a stale heartbeat.
// All executors must use this protocol on the same local assignment directory;
// the directory must not be renamed, replaced, or removed during execution.
func WithExclusive(ctx context.Context, dir string, execute func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := planfile.Open(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	file, err := root.Open(".")
	if err != nil {
		return err
	}
	defer file.Close()
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return ErrCompetitor
		}
		return err
	}
	defer unix.Flock(int(file.Fd()), unix.LOCK_UN)
	if err := ctx.Err(); err != nil {
		return err
	}
	// Verify the directory name still addresses the inode that was locked.
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	locked, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.IsDir() || !os.SameFile(info, locked) {
		return errors.New("assignment directory changed while locking")
	}
	return execute()
}
