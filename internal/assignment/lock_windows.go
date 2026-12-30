//go:build windows

package assignment

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/tgsh-app/tgsh-open/internal/planfile"
	"golang.org/x/sys/windows"
)

// ErrCompetitor means another executor still holds the assignment lock.
var ErrCompetitor = errors.New("assignment blocked by competitor")

// errDirectoryChanged reports a renamed, replaced or copied assignment
// directory: the path no longer names the locked directory, so execution must
// not write through it.
var errDirectoryChanged = errors.New("assignment directory changed while locking")

const (
	// lockName is the private lock file inside the assignment directory. The
	// directory itself cannot host the lock: the same protocol must keep
	// opening that directory to read and replace its records.
	lockName = ".assignment-lock"
	// lockBindingSize bytes at the start of the lock file record the identity
	// of the directory the lock belongs to. The locked byte range starts after
	// them, so reading or writing the binding never meets the mandatory lock.
	lockBindingSize = 64
	lockRangeOffset = 64
	lockRangeLength = 8
)

// heldDirectories keeps the protocol's refusal inside one process as well:
// Windows byte-range locks may not make two handles of one process compete,
// while the kernel lock on Unix does. Keyed by directory identity, so two
// names of one directory cannot both enter.
var (
	heldMu   sync.Mutex
	heldDirs = map[string]bool{}
)

// WithExclusive holds an exclusive NTFS lock for the entire callback,
// including while the process is suspended. Process exit releases it. The lock is a mandatory
// byte-range lock on a private lock file inside the assignment directory and
// the directory handle stays open beside it, so the directory cannot be
// renamed, replaced or removed while the callback runs. A second caller, in
// this process or another one, gets ErrCompetitor and changes nothing. It
// never takes ownership based on a stale heartbeat and never takes over a
// legacy claim. All executors must use this protocol on the same local NTFS
// assignment directory.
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
	lock, err := openLockFile(root)
	if err != nil {
		return err
	}
	defer lock.Close()
	locked, err := file.Stat()
	if err != nil {
		return err
	}
	identity, err := directoryIdentity(file)
	if err != nil {
		return err
	}
	if !holdDirectory(identity) {
		return ErrCompetitor
	}
	defer releaseDirectory(identity)
	overlapped := windows.Overlapped{Offset: lockRangeOffset}
	if err := windows.LockFileEx(windows.Handle(lock.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, lockRangeLength, 0, &overlapped); err != nil {
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return ErrCompetitor
		}
		return err
	}
	defer windows.UnlockFileEx(windows.Handle(lock.Fd()), 0, lockRangeLength, 0, &overlapped)
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := bindLockIdentity(lock, identity); err != nil {
		return err
	}
	// Verify the directory name still addresses the directory that was locked.
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || !os.SameFile(info, locked) {
		return errDirectoryChanged
	}
	if err := execute(); err != nil {
		return err
	}
	// The callback updates and reconciles through the same path. If it stopped
	// naming the locked directory, the run must not be reported as done.
	info, err = os.Lstat(dir)
	if err != nil {
		return errDirectoryChanged
	}
	if !info.IsDir() || !os.SameFile(info, locked) {
		return errDirectoryChanged
	}
	return nil
}

// openLockFile opens the private lock file of the assignment directory. A
// competitor only opens it and never changes it.
func openLockFile(root *os.Root) (*os.File, error) {
	info, err := root.Lstat(lockName)
	if errors.Is(err, os.ErrNotExist) {
		f, createErr := planfile.CreateRecord(root, lockName)
		if !errors.Is(createErr, os.ErrExist) {
			return f, createErr
		}
		// A concurrent first open created the file. Compete on that handle.
		info, err = root.Lstat(lockName)
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("assignment lock must be a regular file")
	}
	f, err := root.OpenFile(lockName, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || !planfile.PrivateLockFile(f) {
		f.Close()
		return nil, errors.New("assignment lock must be private and unaliased")
	}
	return f, nil
}

// directoryIdentity names the opened directory object itself, so two names of
// one directory share one identity and one lock domain.
func directoryIdentity(dir *os.File) (string, error) {
	var opened windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(dir.Fd()), &opened); err != nil {
		return "", err
	}
	return fmt.Sprintf("%08x:%016x", opened.VolumeSerialNumber,
		uint64(opened.FileIndexHigh)<<32|uint64(opened.FileIndexLow)), nil
}

func holdDirectory(identity string) bool {
	heldMu.Lock()
	defer heldMu.Unlock()
	if heldDirs[identity] {
		return false
	}
	heldDirs[identity] = true
	return true
}

func releaseDirectory(identity string) {
	heldMu.Lock()
	defer heldMu.Unlock()
	delete(heldDirs, identity)
}

// bindLockIdentity binds the lock file to the identity of the directory that
// created it. A copied or replaced directory keeps the recorded identity of
// its source and is refused instead of running beside it, so a path
// substitution cannot open a second lock domain for the same assignment. The
// binding is written once, by the holder of the lock, and only when absent.
func bindLockIdentity(lock *os.File, binding string) error {
	if _, err := lock.Seek(0, io.SeekStart); err != nil {
		return err
	}
	var buf [lockBindingSize]byte
	n, err := lock.Read(buf[:])
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	saved := strings.TrimSpace(string(buf[:n]))
	if saved == binding {
		return nil
	}
	if saved != "" {
		return errDirectoryChanged
	}
	if _, err := lock.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if _, err := lock.Write([]byte(binding + "\n")); err != nil {
		return err
	}
	return lock.Sync()
}
