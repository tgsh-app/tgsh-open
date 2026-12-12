//go:build !aix && !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !solaris

package gotdconfig

import "os"

// In particular, Go's Windows mode bits cannot describe NTFS ACL protection.
const privacyModesSupported = false

func privacyOwner(os.FileInfo) string { return "unknown" }

func privacySystemOwner(os.FileInfo) bool { return false }
