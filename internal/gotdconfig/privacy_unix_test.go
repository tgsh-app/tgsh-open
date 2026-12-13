//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package gotdconfig

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
)

type privacyTestInfo struct {
	mode    os.FileMode
	uid     uint32
	noOwner bool
}

func (i privacyTestInfo) Name() string       { return "synthetic" }
func (i privacyTestInfo) Size() int64        { return 0 }
func (i privacyTestInfo) Mode() os.FileMode  { return i.mode }
func (i privacyTestInfo) ModTime() time.Time { return time.Time{} }
func (i privacyTestInfo) IsDir() bool        { return i.mode.IsDir() }
func (i privacyTestInfo) Sys() any {
	if i.noOwner {
		return nil
	}
	return &syscall.Stat_t{Uid: i.uid}
}

// Synthetic metadata keeps the shared-directory cases independent of the test
// runner's private temporary ancestors, UID, umask and available privileges.
func TestPrivacyModeMatrix(t *testing.T) {
	for _, fileMode := range []os.FileMode{0600, 0644} {
		for _, parentMode := range []os.FileMode{0700, 0755} {
			t.Run(fmt.Sprintf("%04o/%04o", parentMode, fileMode), func(t *testing.T) {
				path, entries := privacyTestTree(fileMode, parentMode)
				got := inspectPrivacyModes(path, privacyTestStat(entries), false)
				wantStatus, wantReachability := "unknown", "not_restricted_by_parent"
				if fileMode == 0644 {
					wantStatus = "warning"
				}
				if parentMode == 0700 {
					wantReachability = "restricted_by_parent"
				}
				if got.Status != wantStatus || got.Mode != fmt.Sprintf("%04o", fileMode) ||
					got.ParentMode != fmt.Sprintf("%04o", parentMode) || got.Owner != "current_user" ||
					got.ParentOwner != "current_user" || got.ModeReachability != wantReachability || got.ACL != "not_checked" ||
					!slices.Contains(got.Diagnostics, "acl_unchecked") ||
					slices.Contains(got.Diagnostics, "file_group_or_other_permissions") != (fileMode == 0644) {
					t.Fatalf("unexpected mode assessment: %+v", got)
				}
			})
		}
	}
}

func TestPrivacyOwnershipAndDirectories(t *testing.T) {
	otherUID := uint32(os.Geteuid()) + 1
	if otherUID == 0 {
		otherUID = 1
	}
	for _, tc := range []struct {
		name    string
		change  func(string, map[string]privacyTestInfo)
		warning string
	}{
		{"file owner", func(path string, entries map[string]privacyTestInfo) {
			entries[path] = privacyTestInfo{mode: 0600, uid: otherUID}
		}, "file_owner_mismatch"},
		{"parent owner", func(path string, entries map[string]privacyTestInfo) {
			entries[filepath.Dir(path)] = privacyTestInfo{mode: os.ModeDir | 0700, uid: otherUID}
		}, "parent_owner_mismatch"},
		{"ancestor owner", func(path string, entries map[string]privacyTestInfo) {
			entries[filepath.Dir(filepath.Dir(path))] = privacyTestInfo{mode: os.ModeDir | 0755, uid: otherUID}
		}, "directory_owner_mismatch"},
		{"ancestor writable", func(path string, entries map[string]privacyTestInfo) {
			entries[filepath.Dir(filepath.Dir(path))] = privacyTestInfo{mode: os.ModeDir | 0777, uid: uint32(os.Geteuid())}
		}, "directory_group_or_other_writable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, entries := privacyTestTree(0600, 0700)
			tc.change(path, entries)
			got := inspectPrivacyModes(path, privacyTestStat(entries), false)
			if got.Status != "warning" || !slices.Contains(got.Diagnostics, tc.warning) {
				t.Fatalf("missing ownership/directory warning: %+v", got)
			}
		})
	}
}

func TestPrivacyUncertainty(t *testing.T) {
	for _, tc := range []struct {
		name    string
		symlink bool
	}{{"metadata", false}, {"symlink", true}, {"owner", false}} {
		t.Run(tc.name, func(t *testing.T) {
			path, entries := privacyTestTree(0600, 0700)
			code := "symlink_unchecked"
			switch tc.name {
			case "metadata":
				delete(entries, filepath.Dir(filepath.Dir(path)))
				code = "metadata_unavailable"
			case "owner":
				entries[path] = privacyTestInfo{mode: 0600, noOwner: true}
				code = "owner_unchecked"
			}
			got := inspectPrivacyModes(path, privacyTestStat(entries), tc.symlink)
			if got.Status != "unknown" || got.ModeReachability != "unknown" || !slices.Contains(got.Diagnostics, code) {
				t.Fatalf("unchecked access was not unknown: %+v", got)
			}
		})
	}
}

func TestPrivacyStickyAncestor(t *testing.T) {
	path, entries := privacyTestTree(0600, 0700)
	ancestor := filepath.Dir(filepath.Dir(path))
	entries[ancestor] = privacyTestInfo{mode: os.ModeDir | os.ModeSticky | 0777, uid: uint32(os.Geteuid())}
	got := inspectPrivacyModes(path, privacyTestStat(entries), false)
	if got.Status != "unknown" || slices.Contains(got.Diagnostics, "directory_group_or_other_writable") {
		t.Fatalf("sticky directory treated as replaceable: %+v", got)
	}
}

func privacyTestTree(fileMode, parentMode os.FileMode) (string, map[string]privacyTestInfo) {
	root := string(filepath.Separator)
	ancestor := filepath.Join(root, "synthetic")
	parent := filepath.Join(ancestor, "private")
	path := filepath.Join(parent, "file")
	uid := uint32(os.Geteuid())
	return path, map[string]privacyTestInfo{
		root:     {mode: os.ModeDir | 0755, uid: 0},
		ancestor: {mode: os.ModeDir | 0755, uid: uid},
		parent:   {mode: os.ModeDir | parentMode, uid: uid},
		path:     {mode: fileMode, uid: uid},
	}
}

func privacyTestStat(entries map[string]privacyTestInfo) func(string) (os.FileInfo, error) {
	return func(path string) (os.FileInfo, error) {
		if info, ok := entries[path]; ok {
			return info, nil
		}
		return nil, os.ErrNotExist
	}
}
