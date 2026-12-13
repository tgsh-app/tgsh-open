package gotdconfig

import (
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestQRDestinationWindowsACL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new private directory", "account with spaces.yaml")
	target, err := reserveQRDestination(path, Account{AppID: syntheticQRApp.AppID, AppHash: syntheticQRApp.AppHash})
	if err != nil {
		t.Fatal(err)
	}
	defer target.close(false)
	if err := target.publish(t.Context(), []byte("synthetic session")); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{target.path, path, filepath.Join(target.path, target.sessionName)} {
		sd, err := windows.GetNamedSecurityInfo(file, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		control, _, err := sd.Control()
		if err != nil || (file == target.path && control&windows.SE_DACL_PROTECTED == 0) {
			t.Fatal("destination directory can inherit permissions from its parent")
		}
		acl, _, err := sd.DACL()
		if err != nil || acl == nil || acl.AceCount != 1 {
			t.Fatal("expected a single access entry")
		}
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, 0, &ace); err != nil {
			t.Fatal(err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE ||
			!user.User.Sid.Equals((*windows.SID)(unsafe.Pointer(&ace.SidStart))) {
			t.Fatal("access entry does not belong to the current user")
		}
		// FILE_ALL_ACCESS after Windows maps the SDDL FA right to file rights.
		const fileAllAccess = 0x001f01ff
		if ace.Mask != fileAllAccess || ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			t.Fatal("current user does not have effective full file access")
		}
		if file == target.path {
			const inherit = windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE
			if ace.Header.AceFlags&inherit != inherit {
				t.Fatal("private directory does not propagate its user-only ACL")
			}
		} else if ace.Header.AceFlags&windows.INHERITED_ACE == 0 {
			t.Fatal("published file did not inherit the private directory ACL")
		}
	}
}
