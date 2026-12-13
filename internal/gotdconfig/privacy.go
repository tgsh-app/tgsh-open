package gotdconfig

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// LocalPrivacy is independent of session usability and Telegram identity.
// All values are fixed vocabulary or permission bits, never paths or user IDs.
type LocalPrivacy struct {
	Status   string      `json:"status"`
	Config   FilePrivacy `json:"config"`
	Session  FilePrivacy `json:"session"`
	NextStep string      `json:"next_step"`
}

type FilePrivacy struct {
	Status           string   `json:"status"`
	Mode             string   `json:"mode,omitempty"`
	Owner            string   `json:"owner"`
	ParentMode       string   `json:"parent_mode,omitempty"`
	ParentOwner      string   `json:"parent_owner"`
	ModeReachability string   `json:"mode_reachability"`
	ACL              string   `json:"acl"`
	Diagnostics      []string `json:"diagnostics"`
}

// CheckLocalPrivacy checks storage metadata, reading YAML to locate the session.
// It never changes permissions, opens a Telegram connection, or treats unchecked
// ACLs as evidence of private storage.
func CheckLocalPrivacy(path, label string) LocalPrivacy {
	if path == "" {
		path, _ = DefaultConfigPath()
	}
	report := LocalPrivacy{
		Status: "unknown", Config: checkFilePrivacy(path), Session: unknownFilePrivacy(),
		NextStep: "Review file and directory ownership, permissions and ACLs locally. Privacy is not confirmed; no permissions were changed.",
	}
	_, sessionPath, err := selectAccount(path, label, readRegularConfig)
	if err == nil {
		report.Session = checkFilePrivacy(sessionPath)
	}
	if report.Config.Status == "warning" || report.Session.Status == "warning" {
		report.Status = "warning"
	}
	return report
}

func unknownFilePrivacy() FilePrivacy {
	return FilePrivacy{
		Status: "unknown", Owner: "unknown", ParentOwner: "unknown",
		ModeReachability: "unknown", ACL: "not_checked",
		Diagnostics: []string{"metadata_unavailable"},
	}
}

func (r *FilePrivacy) warn(code string) {
	r.Status = "warning"
	r.note(code)
}

func (r *FilePrivacy) note(code string) {
	if !slices.Contains(r.Diagnostics, code) {
		r.Diagnostics = append(r.Diagnostics, code)
	}
}

func checkFilePrivacy(path string) FilePrivacy {
	r := unknownFilePrivacy()
	if !privacyModesSupported {
		r.Diagnostics = []string{"platform_unchecked"}
		return r
	}
	// Follow the effective path for mode inspection, but do not infer reachability
	// through symlinks: their containing directories may have different access.
	abs, err := filepath.Abs(path)
	if err != nil {
		return r
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return r
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return r
	}
	return inspectPrivacyModes(resolved, os.Stat, abs != resolved)
}

func inspectPrivacyModes(path string, stat func(string) (os.FileInfo, error), symlink bool) FilePrivacy {
	r := unknownFilePrivacy()
	info, err := stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return r
	}
	r.Diagnostics = []string{"acl_unchecked"}
	r.Mode = fmt.Sprintf("%04o", info.Mode().Perm())
	r.Owner = privacyOwner(info)
	if info.Mode().Perm()&0077 != 0 {
		r.warn("file_group_or_other_permissions")
	}
	if r.Owner == "other_user" {
		r.warn("file_owner_mismatch")
	}
	if r.Owner == "unknown" {
		r.note("owner_unchecked")
	}
	complete := !symlink && r.Owner == "current_user"
	if symlink {
		r.note("symlink_unchecked")
	}
	restricted := false
	parent := filepath.Dir(path)
	for dir := parent; ; dir = filepath.Dir(dir) {
		entry, err := stat(dir)
		if err != nil || !entry.IsDir() {
			r.note("metadata_unavailable")
			complete = false
			break
		}
		owner := privacyOwner(entry)
		mode := entry.Mode()
		if dir == parent {
			r.ParentMode = fmt.Sprintf("%04o", mode.Perm())
			r.ParentOwner = owner
			if owner == "other_user" {
				r.warn("parent_owner_mismatch")
			}
		}
		if owner == "unknown" {
			r.note("owner_unchecked")
			complete = false
		}
		if owner == "other_user" {
			if !privacySystemOwner(entry) {
				r.warn("directory_owner_mismatch")
			}
			if mode.Perm()&0011 != 0011 {
				complete = false
			}
		}
		// Sticky directories protect existing entries from other users; their
		// write bits alone do not imply that this path can be replaced.
		if mode.Perm()&0022 != 0 && mode&os.ModeSticky == 0 {
			r.warn("directory_group_or_other_writable")
		}
		if owner == "current_user" && mode.Perm()&0011 == 0 {
			restricted = true
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	if complete {
		r.ModeReachability = "not_restricted_by_parent"
		if restricted {
			r.ModeReachability = "restricted_by_parent"
		}
	}
	return r
}
