package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInstallRelease(t *testing.T) {
	if runtime.GOARCH != "amd64" {
		t.Skip("installers require amd64")
	}
	var shell, platform, extension, executable string
	var scriptArgs []string
	switch runtime.GOOS {
	case "linux":
		shell, platform, extension, executable = "bash", "linux-amd64", ".tar.gz", "tgsh-open"
		scriptArgs = []string{"./install-linux-amd64.sh"}
	case "windows":
		shell, platform, extension, executable = "powershell.exe", "windows-amd64", ".zip", "tgsh-open.exe"
		scriptArgs = []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", ".\\run.ps1"}
	default:
		t.Skip("no automated installer for this OS")
	}
	if _, err := exec.LookPath(shell); err != nil {
		if runtime.GOOS == "windows" {
			t.Fatalf("Windows installer requires %s", shell)
		}
		t.Skipf("requires %s: %v", shell, err)
	}

	work := t.TempDir()
	packages := filepath.Join(work, "local release packages")
	target := filepath.Join(work, "local install directory")
	if err := os.Mkdir(packages, 0700); err != nil {
		t.Fatal(err)
	}
	var windowsEnv []string
	if runtime.GOOS == "windows" {
		// Match the real-package test's clean environment, excluding PSModulePath
		// inherited from PowerShell 7. Resolve the shell before removing PATH.
		var err error
		shell, err = exec.LookPath(shell)
		if err != nil {
			t.Fatal("Windows installer requires Windows PowerShell")
		}
		home := filepath.Join(work, "empty user profile")
		temp := filepath.Join(work, "temporary files")
		for _, dir := range []string{home, temp} {
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
		}
		windowsEnv = []string{
			"OS=Windows_NT", "PROCESSOR_ARCHITECTURE=AMD64",
			"USERPROFILE=" + home, "HOME=" + home, "APPDATA=" + home, "LOCALAPPDATA=" + home,
			"TEMP=" + temp, "TMP=" + temp,
		}
		// Keep the installer bytes intact, but run from a short isolated path.
		script, err := os.ReadFile("install-windows-amd64.ps1")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, "install.ps1"), script, 0600); err != nil {
			t.Fatal(err)
		}
		// Catch the exception before PowerShell's host renderer wraps its text.
		// Forward bound parameters as data; never interpolate paths into code.
		const runner = `param([string] $Archive, [string] $TrustedSha256, [string] $TargetDirectory, [switch] $Rollback)
$ErrorActionPreference = 'Stop'
try { & "$PSScriptRoot\install.ps1" @PSBoundParameters }
catch { [Console]::Error.WriteLine($_.Exception.Message); exit 1 }
`
		if err := os.WriteFile(filepath.Join(work, "run.ps1"), []byte(runner), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(wantErr string, args ...string) {
		t.Helper()
		cmd := exec.Command(shell, append(append([]string{}, scriptArgs...), args...)...)
		if runtime.GOOS == "windows" {
			cmd.Dir = work
			// os/exec also supplies SYSTEMROOT on Windows.
			cmd.Env = windowsEnv
		}
		out, err := cmd.CombinedOutput()
		if runtime.GOOS == "windows" {
			if (err != nil) != (wantErr != "") || (wantErr != "" &&
				(cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || !strings.Contains(string(out), wantErr))) {
				t.Fatalf("installer outcome mismatch: expected error %q (output withheld)", wantErr)
			}
			return
		}
		if wantErr == "" {
			if err != nil {
				t.Fatalf("%v: %v\n%s", args, err, out)
			}
		} else if err == nil || !strings.Contains(string(out), wantErr) {
			t.Fatalf("%v: got %v\n%s\nwant error containing %q", args, err, out, wantErr)
		}
	}
	install := func(path, checksum, wantErr string) {
		t.Helper()
		if runtime.GOOS == "windows" {
			run(wantErr, "-Archive", path, "-TrustedSha256", checksum, "-TargetDirectory", target)
		} else {
			run(wantErr, path, checksum, target)
		}
	}
	rollback := func(wantErr string) {
		t.Helper()
		if runtime.GOOS == "windows" {
			run(wantErr, "-Rollback", "-TargetDirectory", target)
		} else {
			run(wantErr, "--rollback", target)
		}
	}
	fixture := func(version, payload, manifest string) (path, checksum string) {
		t.Helper()
		root := "tgsh-open-" + version + "-" + platform
		data := writeTestArchive(t, root, extension, map[string]string{
			executable:   payload,
			"SHA256SUMS": manifest,
		})
		path = filepath.Join(packages, root+extension)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path, fmt.Sprintf("%x", sha256.Sum256(data))
	}
	manifest := func(payload string) string {
		return fmt.Sprintf("%x  ./%s\n", sha256.Sum256([]byte(payload)), executable)
	}
	assertMissing := func(path string) {
		t.Helper()
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be absent, got %v", path, err)
		}
	}
	assertContents := func(path, want string) {
		t.Helper()
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q, %v, want %q", path, got, err, want)
		}
	}

	const first, second, third = "synthetic executable 1\x00", "synthetic executable 2\x00", "synthetic executable 3\x00"
	v1, sum1 := fixture("v1.0.0", first, manifest(first))
	v2, sum2 := fixture("v2.0.0", second, manifest(second))
	v3, sum3 := fixture("v3.0.0", third, manifest(third))
	bad, badSum := fixture("v3.0.0-bad", third, manifest(second))
	duplicate, dupSum := fixture("v3.0.0-dup", third, manifest(third)+manifest(third))
	wrongSum := strings.Repeat("0", 64)
	binary := filepath.Join(target, executable)
	previous := binary + ".previous"

	install(v1, wrongSum, "Archive SHA-256 mismatch")
	assertMissing(target)
	install(bad, badSum, "Executable SHA-256 mismatch")
	assertMissing(target)
	install(v1, strings.ToUpper(sum1), "")
	assertContents(binary, first)
	if runtime.GOOS == "linux" {
		if info, err := os.Stat(binary); err != nil || info.Mode().Perm()&0111 == 0 {
			t.Fatalf("installed file should be executable, got %v, %v", info, err)
		}
	}
	install(v1, sum1, "")
	assertMissing(previous)
	rollback("No previous executable")
	assertContents(binary, first)

	sentinels := map[string]string{
		"synthetic profile.yaml":   "synthetic profile",
		"synthetic archive.db":     "synthetic SQLite main file",
		"synthetic archive.db-wal": "synthetic SQLite WAL",
	}
	for name, data := range sentinels {
		if err := os.WriteFile(filepath.Join(target, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	install(v2, sum2, "")
	assertContents(binary, second)
	assertContents(previous, first)
	install(v2, sum2, "")
	assertContents(binary, second)
	assertContents(previous, first)
	rollback("")
	assertContents(binary, first)
	assertContents(previous, first)
	install(v2, sum2, "")
	install(v3, wrongSum, "Archive SHA-256 mismatch")
	install(bad, badSum, "Executable SHA-256 mismatch")
	install(duplicate, dupSum, "executable entry in SHA256SUMS")
	assertContents(binary, second)
	assertContents(previous, first)
	install(v3, sum3, "")
	assertContents(binary, third)
	assertContents(previous, second)
	rollback("")
	rollback("")
	assertContents(binary, second)
	assertContents(previous, second)
	for name, data := range sentinels {
		assertContents(filepath.Join(target, name), data)
	}
	if entries, err := os.ReadDir(target); err != nil || len(entries) != len(sentinels)+2 {
		t.Fatalf("unexpected target contents after rollback: %v, %v", entries, err)
	}
}
