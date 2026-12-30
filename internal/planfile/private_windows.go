//go:build windows

package planfile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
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
	sd, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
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
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !owner.Equals(user.User.Sid) {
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
	// An elevated process can have the Administrators group as its default
	// owner. Set the user explicitly, independently of the access list.
	sid := user.User.Sid.String()
	sd, err := windows.SecurityDescriptorFromString("O:" + sid + "D:PAI(A;OICI;FA;;;" + sid + ")")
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

// CreateRecord creates a new file under the already opened root. Windows
// inherits the directory ACL but takes the owner from the token by default.
// Supply just the owner and let NTFS inherit the private access list.
func CreateRecord(root *os.Root, name string) (*os.File, error) {
	if !filepath.IsLocal(name) || name == "." || strings.ContainsAny(name, `/\:`) {
		return nil, os.ErrInvalid
	}
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	sd, err := windows.SecurityDescriptorFromString("O:" + user.User.Sid.String())
	if err != nil {
		return nil, err
	}
	object, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return nil, err
	}
	attrs := windows.OBJECT_ATTRIBUTES{
		RootDirectory:      windows.Handle(dir.Fd()),
		ObjectName:         object,
		Attributes:         windows.OBJ_CASE_INSENSITIVE,
		SecurityDescriptor: sd,
	}
	attrs.Length = uint32(unsafe.Sizeof(attrs))
	var h windows.Handle
	var status windows.IO_STATUS_BLOCK
	err = windows.NtCreateFile(&h, windows.FILE_GENERIC_READ|windows.FILE_GENERIC_WRITE,
		&attrs, &status, nil, windows.FILE_ATTRIBUTE_NORMAL,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, windows.FILE_CREATE,
		windows.FILE_NON_DIRECTORY_FILE|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
	if err != nil {
		if nt, ok := err.(windows.NTStatus); ok {
			return nil, nt.Errno()
		}
		return nil, err
	}
	file := os.NewFile(uintptr(h), name)
	if !privateObject(file) {
		file.Close()
		root.Remove(name)
		return nil, errors.New("new record must be private")
	}
	return file, nil
}

// PrivateLockFile checks the opened object before the caller writes a
// directory binding. A hard link could otherwise modify an unrelated file.
func PrivateLockFile(file *os.File) bool {
	var info windows.ByHandleFileInformation
	return windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info) == nil &&
		info.NumberOfLinks == 1 && privateObject(file)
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
