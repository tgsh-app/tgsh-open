package archivedb

import (
	"fmt"
	"os"
	"syscall"
)

func archiveFileID(path string, info os.FileInfo) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return ""
	}
	var id syscall.ByHandleFileInformation
	if syscall.GetFileInformationByHandle(syscall.Handle(file.Fd()), &id) != nil || id.FileIndexHigh == 0 && id.FileIndexLow == 0 {
		return ""
	}
	return fmt.Sprintf("%d/%d/%d", id.VolumeSerialNumber, id.FileIndexHigh, id.FileIndexLow)
}
