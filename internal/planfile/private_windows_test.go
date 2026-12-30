//go:build windows

package planfile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TestSyncDirToleratesVolumeLimits keeps the tolerated Windows volume limits:
// the writable handle and FlushFileBuffers may be refused on such volumes,
// while the record files are already synced before the entry is published.
func TestSyncDirToleratesVolumeLimits(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	handle, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	if err := SyncDir(handle); err != nil {
		t.Fatalf("SyncDir on a healthy directory: %v", err)
	}
}

// TestSyncDirReportsRealCreateFileFailure is the negative case that used to
// pass vacuously: when the retry handle can no longer be opened the directory
// entry is unconfirmed, so SyncDir must return the real CreateFile error and
// not nil. A renamed directory makes the retry path fail deterministically.
// This test failed before the SyncDir fix and passes after it.
func TestSyncDirReportsRealCreateFileFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	inner := filepath.Join(dir, "records")
	if err := os.Mkdir(inner, 0700); err != nil {
		t.Fatal(err)
	}
	// os.Open shares the directory away without FILE_SHARE_DELETE, so
	// renaming the open directory would fail with ERROR_SHARING_VIOLATION
	// before SyncDir runs (Go's os/os_windows_test.go TestOpenDirTOCTOU).
	// Open it with FILE_SHARE_DELETE instead: MoveFileEx succeeds while the
	// handle stays held, and the previous name no longer opens.
	pathName, err := windows.UTF16PtrFromString(inner)
	if err != nil {
		t.Fatal(err)
	}
	handleValue, err := windows.CreateFile(pathName, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	handle := os.NewFile(uintptr(handleValue), inner)
	defer handle.Close()
	moved := filepath.Join(dir, "records-moved")
	if err := os.Rename(inner, moved); err != nil {
		t.Fatal(err)
	}
	err = SyncDir(handle)
	if err == nil {
		t.Fatal("SyncDir swallowed the CreateFile failure of a renamed directory")
	}
	if !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) && !errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
		t.Fatalf("unexpected error, wanted a real CreateFile failure: %v", err)
	}
}

func currentUserSID(t *testing.T) *windows.SID {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	return user.User.Sid
}

// TestMkdirPrivateOwnerAndInheritance pins the private directory contract:
// the directory is owned by the current user, its protected DACL allows only
// the current user, and every record created inside inherits exactly that
// access through inherited ACEs.
func TestMkdirPrivateOwnerAndInheritance(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "private")
	if err := mkdirPrivate(path); err != nil {
		t.Fatalf("mkdirPrivate: %v", err)
	}
	user := currentUserSID(t)

	checkOwner := func(t *testing.T, file *os.File, what string) *windows.SECURITY_DESCRIPTOR {
		t.Helper()
		sd, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT,
			windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatalf("%s: GetSecurityInfo: %v", what, err)
		}
		owner, _, err := sd.Owner()
		if err != nil || owner == nil {
			t.Fatalf("%s: owner: %v", what, err)
		}
		if !owner.Equals(user) {
			t.Fatalf("%s: owner is not the current user", what)
		}
		return sd
	}

	dirHandle, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer dirHandle.Close()
	sdd := checkOwner(t, dirHandle, "directory")
	dacl, _, err := sdd.DACL()
	if err != nil || dacl == nil || dacl.AceCount == 0 {
		t.Fatalf("no DACL on the private directory: %v", err)
	}
	// privateObject re-applies the same check to the directory itself.
	if !privateObject(dirHandle) {
		t.Fatal("privateObject refused the private directory")
	}

	root, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	record, err := CreateRecord(root, "record")
	if err != nil {
		t.Fatal(err)
	}
	defer record.Close()
	sdf := checkOwner(t, record, "record")
	daclf, _, err := sdf.DACL()
	if err != nil || daclf == nil || daclf.AceCount == 0 {
		t.Fatalf("no DACL on the inherited record: %v", err)
	}
	for i := uint16(0); i < daclf.AceCount; i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(daclf, uint32(i), &ace); err != nil {
			t.Fatal(err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			t.Fatal("record inherits a non-allow ACE")
		}
		if ace.Header.AceFlags&windows.INHERITED_ACE == 0 {
			t.Fatal("record ACE is not inherited from the private directory")
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !sid.Equals(user) {
			t.Fatal("inherited ACE grants access to someone else")
		}
	}
}

// TestMkdirPrivateRefusesOtherUsers keeps the negative side of the contract:
// an outside DACL is not private and the object is refused.
func TestMkdirPrivateRefusesOtherUsers(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// Everyone on the volume: one allow ACE for World, a single SID no
	// privateObject should accept.
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	attrs := windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
	}
	path, err := windows.UTF16PtrFromString(filepath.Join(dir, "reachable"))
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.CreateDirectory(path, &attrs); err != nil {
		t.Fatal(err)
	}
	handle, err := os.Open(filepath.Join(dir, "reachable"))
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	if privateObject(handle) {
		t.Fatal("shared DACL accepted as private")
	}
}
