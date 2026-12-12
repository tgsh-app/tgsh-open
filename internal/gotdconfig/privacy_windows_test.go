package gotdconfig

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sys/windows"
)

func TestPrivacyNTFSRemainsUnknown(t *testing.T) {
	dir := t.TempDir()
	handle, err := os.Open(dir)
	if err != nil {
		t.Fatal("open synthetic directory")
	}
	defer handle.Close()
	var filesystem [32]uint16
	if err := windows.GetVolumeInformationByHandle(windows.Handle(handle.Fd()), nil, 0, nil, nil, nil, &filesystem[0], uint32(len(filesystem))); err != nil {
		t.Skip("filesystem type unavailable")
	}
	if windows.UTF16ToString(filesystem[:]) != "NTFS" {
		t.Skip("NTFS temporary directory unavailable")
	}
	private := filepath.Join(dir, "synthetic-private")
	if err := mkdirQRPrivate(private); err != nil {
		t.Fatal("create synthetic user-only directory")
	}
	inherited := filepath.Join(dir, "synthetic-inherited")
	if err := os.Mkdir(inherited, 0755); err != nil {
		t.Fatal("create synthetic directory with inherited ACL")
	}
	for _, parent := range []string{private, inherited} {
		for _, mode := range []os.FileMode{0600, 0644} {
			path := filepath.Join(parent, fmt.Sprintf("synthetic-%04o", mode))
			if err := os.WriteFile(path, []byte("synthetic"), mode); err != nil {
				t.Fatal("write synthetic file")
			}
			got := checkFilePrivacy(path)
			if got.Status != "unknown" || got.Owner != "unknown" || got.ParentOwner != "unknown" ||
				got.Mode != "" || got.ParentMode != "" || got.ModeReachability != "unknown" ||
				got.ACL != "not_checked" || !slices.Contains(got.Diagnostics, "platform_unchecked") {
				t.Fatalf("NTFS privacy inferred without checking ACLs: %+v", got)
			}
		}
	}
}
