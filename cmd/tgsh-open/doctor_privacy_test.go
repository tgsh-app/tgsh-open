package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/gotd/td/crypto"
	"github.com/gotd/td/session"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

func TestDoctorPrivacyPreservesReadinessAndFiles(t *testing.T) {
	t.Setenv("TG_PROXY", "")
	key := crypto.Key{1, 2, 3}
	id := key.ID()
	storage := &session.StorageMemory{}
	loader := session.Loader{Storage: storage}
	if err := loader.Save(t.Context(), &session.Data{DC: 2, AuthKey: key[:], AuthKeyID: id[:]}); err != nil {
		t.Fatal(err)
	}
	data, err := storage.LoadSession(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, parentMode := range []os.FileMode{0700, 0755} {
		for _, configMode := range []os.FileMode{0600, 0644} {
			for _, sessionMode := range []os.FileMode{0600, 0644} {
				t.Run(fmt.Sprintf("%04o/%04o/%04o", parentMode, configMode, sessionMode), func(t *testing.T) {
					dir := filepath.Join(t.TempDir(), "synthetic-parent")
					if err := os.Mkdir(dir, parentMode); err != nil {
						t.Fatal(err)
					}
					path := filepath.Join(dir, "synthetic-config.yaml")
					config := []byte("keychain: false\napp_id: 41\napp_hash: synthetic-secret\n")
					if err := os.WriteFile(path, config, configMode); err != nil {
						t.Fatal(err)
					}
					_, sessionPath, err := gotdconfig.Select(path, "default")
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(sessionPath, data, sessionMode); err != nil {
						t.Fatal(err)
					}
					before := make(map[string]os.FileInfo)
					for name, mode := range map[string]os.FileMode{dir: parentMode, path: configMode, sessionPath: sessionMode} {
						info, err := os.Stat(name)
						if err != nil {
							t.Fatal(err)
						}
						if runtime.GOOS != "windows" && info.Mode().Perm() != mode {
							t.Skip("filesystem or umask did not retain requested synthetic modes")
						}
						before[name] = info
					}
					var out, diagnostics bytes.Buffer
					code, err := run(t.Context(), []string{"doctor", "--account", "default", "--config", path}, &out, &diagnostics)
					var report doctorReport
					if code != 0 || err != nil || diagnostics.Len() != 0 || json.Unmarshal(out.Bytes(), &report) != nil ||
						report.Status != gotdconfig.LocalReady || report.NextStep != doctorNextSteps[gotdconfig.LocalReady] ||
						report.Privacy == nil || report.TelegramOwner != "not_checked" {
						t.Fatalf("doctor readiness changed: (%d, %v), %q, %q", code, err, &out, &diagnostics)
					}
					// Existing consumers can still decode the original two fields.
					var legacy struct {
						Status   string `json:"status"`
						NextStep string `json:"next_step"`
					}
					if json.Unmarshal(out.Bytes(), &legacy) != nil || legacy.Status != "ready" || legacy.NextStep == "" {
						t.Fatal("legacy doctor fields changed")
					}
					if report.Privacy.Config.Mode != "" && (configMode == 0644 || sessionMode == 0644) && report.Privacy.Status != "warning" {
						t.Fatal("broad permissions did not produce an aggregate privacy warning")
					}
					if runtime.GOOS == "windows" && report.Privacy.Status != "unknown" {
						t.Fatal("Windows privacy must remain unknown")
					}
					for _, file := range []struct {
						check gotdconfig.FilePrivacy
						mode  os.FileMode
					}{
						{report.Privacy.Config, configMode}, {report.Privacy.Session, sessionMode},
					} {
						if file.check.ACL != "not_checked" || (file.check.Status != "warning" && file.check.Status != "unknown") {
							t.Fatalf("unsupported privacy claim: %+v", file.check)
						}
						if file.check.Mode != "" && (file.check.Mode != fmt.Sprintf("%04o", file.mode) ||
							file.check.ParentMode != fmt.Sprintf("%04o", parentMode) ||
							(file.mode == 0644 && file.check.Status != "warning")) {
							t.Fatalf("missing mode diagnostics: %+v", file.check)
						}
						if runtime.GOOS == "windows" && (file.check.Status != "unknown" || file.check.Mode != "" || file.check.ModeReachability != "unknown") {
							t.Fatalf("Windows ACL protection inferred from mode bits: %+v", file.check)
						}
					}
					if strings.Contains(out.String(), "synthetic-") || strings.Contains(out.String(), dir) {
						t.Fatal("doctor disclosed synthetic paths or secrets")
					}
					for name, info := range before {
						after, err := os.Stat(name)
						if err != nil || after.Mode() != info.Mode() || !after.ModTime().Equal(info.ModTime()) {
							t.Fatal("doctor changed file or directory metadata")
						}
					}
					for name, contents := range map[string][]byte{path: config, sessionPath: data} {
						after, err := os.ReadFile(name)
						if err != nil || !bytes.Equal(contents, after) {
							t.Fatal("doctor changed file contents")
						}
					}
					entries, err := os.ReadDir(dir)
					if err != nil || len(entries) != 2 {
						t.Fatal("doctor created additional files")
					}
				})
			}
		}
	}
}
