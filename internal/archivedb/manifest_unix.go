//go:build unix

package archivedb

import (
	"fmt"
	"os"
	"syscall"
)

func archiveFileID(_ string, info os.FileInfo) string {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Ino == 0 {
		return ""
	}
	return fmt.Sprintf("%d/%d", stat.Dev, stat.Ino)
}
