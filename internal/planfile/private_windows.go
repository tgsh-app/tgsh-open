//go:build windows

package planfile

import (
	"errors"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Go's Windows mode bits cannot describe NTFS ACL protection (see
// internal/gotdconfig/privacy_other.go): every directory reports 0777 and
// every writable file 0666. Reachability is the DACL instead, so the mode bit
// stage is vacuous here and privateObject is the evidence.
func privateMode(os.FileInfo) bool { return true }

// privateObject accepts only an object whose DACL grants access to the
// current user alone. The caller has already shown that the opened object is
// the file its path names.
func privateObject(file *os.File) bool {
	sd, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil || dacl.AceCount == 0 {
		return false
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false
	}
	for i := uint16(0); i < dacl.AceCount; i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, uint32(i), &ace); err != nil {
			return false
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return false
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !sid.Equals(user.User.Sid) {
			return false
		}
	}
	return true
}

// mkdirPrivate creates a directory with a protected DACL that only the
// current user can reach. Records created inside inherit it. Volumes without
// persistent ACLs keep no such protection and are refused by privateObject.
func mkdirPrivate(path string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return err
	}
	attrs := windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	return windows.CreateDirectory(name, &attrs)
}

// SyncDir flushes a directory after an entry change. The directory handle
// that os.Root exposes is read-only and FlushFileBuffers wants GENERIC_WRITE,
// so it retries through a writable handle and then tolerates volumes that
// refuse directory flushes: each record file is already synced before its
// directory entry is published or replaced.
func SyncDir(dir *os.File) error {
	err := dir.Sync()
	if err == nil {
		return nil
	}
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_INVALID_FUNCTION) {
		return err
	}
	name, err := windows.UTF16PtrFromString(filepath.Clean(dir.Name()))
	if err != nil {
		return err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		// The same two volume limitations the first Sync reported also make
		// the writable handle impossible: there is nothing to flush and the
		// record files are already synced, so this stays tolerated. Every
		// other failure, including a lost or replaced directory, is real.
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_INVALID_FUNCTION) {
			return nil
		}
		return err
	}
	defer windows.CloseHandle(handle)
	if err := windows.FlushFileBuffers(handle); err != nil &&
		!errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_INVALID_FUNCTION) {
		return err
	}
	return nil
}
