//go:build !windows

package planfile

import "os"

// Go's Unix mode bits describe reachability: a private record grants no
// access to group or other.
func privateMode(info os.FileInfo) bool { return info.Mode().Perm()&0077 == 0 }

// privateObject checks the opened object itself. The caller has already shown
// that it is the same file the path names.
func privateObject(file *os.File) bool {
	opened, err := file.Stat()
	return err == nil && privateMode(opened)
}

func mkdirPrivate(path string) error { return os.Mkdir(path, 0700) }

// SyncDir flushes a directory after an entry change.
func SyncDir(dir *os.File) error { return dir.Sync() }

// CreateRecord creates a private file without replacing an existing entry.
func CreateRecord(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
}
