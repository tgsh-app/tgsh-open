package main

import (
	"archive/zip"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestInstallWindowsCandidates uses the exact same-run archives, not executable
// stubs. The baseline is built from the same source with a distinct version;
// this tests replacement/version behavior, not historical data compatibility.
func TestInstallWindowsCandidates(t *testing.T) {
	root := os.Getenv("TGSH_WINDOWS_CANDIDATES")
	version := os.Getenv("TGSH_WINDOWS_VERSION")
	baseline := os.Getenv("TGSH_WINDOWS_BASELINE_VERSION")
	if root == "" && version == "" && baseline == "" {
		t.Skip("requires same-run Windows candidate archives; CI rejects this skip")
	}
	if runtime.GOARCH != "amd64" {
		t.Fatal("requires native windows-amd64")
	}
	if root == "" || version == "" || baseline == "" || version == baseline {
		t.Fatal("requires candidate directory and two distinct expected versions")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	packages := filepath.Join(work, "release packages with spaces")
	target := filepath.Join(work, "installation with spaces")
	home := filepath.Join(work, "empty user profile")
	temp := filepath.Join(work, "temporary files")
	for _, dir := range []string{packages, home, temp} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	type candidate struct{ archive, checksum, digest, version string }
	load := func(directory, version string) candidate {
		t.Helper()
		name := "tgsh-open-" + version + "-windows-amd64.zip"
		// Copy archives and their trusted same-run sidecars into a spaced path.
		archive := filepath.Join(packages, name)
		for _, suffix := range []string{"", ".sha256"} {
			data, err := os.ReadFile(filepath.Join(root, directory, name+suffix))
			if err != nil {
				t.Fatal("read same-run candidate:", err)
			}
			if err := os.WriteFile(archive+suffix, data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		staged, _, checksum, err := stageArchive(archive, t.TempDir(), "windows-amd64", version)
		if err != nil {
			t.Fatal("candidate trust, manifest or license verification failed:", err)
		}
		checkWindowsPackageContents(t, archive)
		return candidate{archive, checksum, windowsFileDigest(t, staged), version}
	}
	first := load("windows-amd64-baseline", baseline)
	second := load("windows-amd64", version)
	if first.digest == second.digest {
		t.Fatal("installer candidates must contain distinct real executables")
	}
	shell, err := exec.LookPath("powershell.exe")
	if err != nil {
		t.Fatal("requires Windows PowerShell")
	}
	script, err := filepath.Abs("install-windows-amd64.ps1")
	if err != nil {
		t.Fatal(err)
	}
	run := func(wantFailure bool, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), shell, append([]string{
			"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", script,
		}, args...)...)
		cmd.Dir = work
		// No developer profile, Telegram credentials or runner credentials reach
		// the installer. PowerShell still gets the native Windows prerequisites.
		cmd.Env = []string{
			"OS=Windows_NT", "PROCESSOR_ARCHITECTURE=AMD64",
			"USERPROFILE=" + home, "HOME=" + home, "APPDATA=" + home, "LOCALAPPDATA=" + home,
			"TEMP=" + temp, "TMP=" + temp,
		}
		out, err := cmd.CombinedOutput()
		for _, marker := range []string{"synthetic-profile-secret", "synthetic-session-secret", "synthetic-wal-secret"} {
			if strings.Contains(string(out), marker) {
				t.Fatal("installer output disclosed a synthetic secret (output withheld)")
			}
		}
		if (err != nil) != wantFailure {
			// Never forward subprocess output into CI logs, including failures.
			t.Fatalf("installer success mismatch: want failure=%t (output withheld)", wantFailure)
		}
	}
	install := func(c candidate, checksum string, wantFailure bool) {
		t.Helper()
		run(wantFailure, "-Archive", c.archive, "-TrustedSha256", checksum, "-TargetDirectory", target)
	}
	binary := filepath.Join(target, "tgsh-open.exe")
	previous := binary + ".previous"
	check := func(c candidate) {
		t.Helper()
		if windowsFileDigest(t, binary) != c.digest {
			t.Fatal("installed executable differs from verified package")
		}
		if _, err := verifyBinary(t.Context(), binary, c.version); err != nil {
			t.Fatal("installed candidate failed offline CLI/version checks (output withheld)")
		}
	}
	assertMissing := func(path string) {
		t.Helper()
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("unexpected installation file or staging directory")
		}
	}
	install(first, strings.Repeat("0", 64), true)
	assertMissing(target)
	install(first, first.checksum, false)
	check(first)
	assertMissing(previous)
	install(first, first.checksum, false)
	assertMissing(previous)
	run(true, "-Rollback", "-TargetDirectory", target)
	check(first)

	sentinels := map[string]string{
		"profile.yaml": "synthetic-profile-secret", "session.json": "synthetic-session-secret",
		"archive.db": "synthetic database", "archive.db-wal": "synthetic-wal-secret",
	}
	for name, data := range sentinels {
		if err := os.WriteFile(filepath.Join(target, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	install(second, second.checksum, false)
	check(second)
	if windowsFileDigest(t, previous) != first.digest {
		t.Fatal("update did not preserve the baseline executable")
	}
	install(second, second.checksum, false)
	install(first, strings.Repeat("0", 64), true)
	check(second)
	if windowsFileDigest(t, previous) != first.digest {
		t.Fatal("idempotent or rejected update changed the rollback executable")
	}
	for range 2 {
		run(false, "-Rollback", "-TargetDirectory", target)
		check(first)
	}
	if windowsFileDigest(t, previous) != first.digest {
		t.Fatal("repeated rollback changed the saved baseline")
	}
	for name, want := range sentinels {
		data, err := os.ReadFile(filepath.Join(target, name))
		if err != nil || string(data) != want {
			t.Fatal("installer changed a synthetic profile, session or database")
		}
	}
	if entries, err := os.ReadDir(target); err != nil || len(entries) != len(sentinels)+2 {
		t.Fatal("installer left unexpected files, lock or staging directory")
	}
	t.Log("Verified real Windows artifacts, install, idempotency, update, rejection, rollback, spaced paths and synthetic secret preservation")
}

func windowsFileDigest(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", hash.Sum(nil))
}

func checkWindowsPackageContents(t *testing.T, path string) {
	t.Helper()
	archive, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	root := strings.TrimSuffix(filepath.Base(path), ".zip") + "/"
	required := map[string]bool{
		"tgsh-open.exe": false, "SHA256SUMS": false, "LICENSES.sha256": false,
		"LICENSE": false, "MODULES.tsv": false, "PROVENANCE.txt": false,
		"README.md": false, "README.ru.md": false,
		"examples/result.json": false, "examples/sample.txt": false, "examples/legacy-archive.sql": false,
	}
	for _, entry := range archive.File {
		name := strings.TrimPrefix(entry.Name, root)
		if entry.FileInfo().IsDir() {
			continue // stageArchive already validates all paths and member types.
		}
		if _, ok := required[name]; ok {
			required[name] = true
		} else if !strings.HasPrefix(name, "licenses/") {
			t.Fatal("unexpected Windows artifact member (name withheld)")
		}
		if name == "PROVENANCE.txt" {
			f, err := entry.Open()
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(io.LimitReader(f, 8<<20))
			closeErr := f.Close()
			if err != nil || closeErr != nil || strings.Contains(string(data), "publisher_qr=") {
				t.Fatal("public CI candidate has invalid or publisher provenance")
			}
		}
	}
	for _, found := range required {
		if !found {
			t.Fatal("required Windows artifact member is absent")
		}
	}
}
