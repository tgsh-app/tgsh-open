//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package gotdconfig

import (
	"os"
	"syscall"
)

const privacyModesSupported = true

func privacyOwner(info os.FileInfo) string {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "unknown"
	}
	if uint64(stat.Uid) == uint64(os.Geteuid()) {
		return "current_user"
	}
	return "other_user"
}

func privacySystemOwner(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == 0
}
