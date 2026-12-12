package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestStageArchive(t *testing.T) {
	const commit = "0123456789abcdef0123456789abcdef01234567"
	const version = "commit-" + commit
	const toolchain = "go1.26.0"
	const payload = "candidate executable bytes\x00\xff"

	for _, tc := range []struct {
		name    string
		target  string
		fault   string
		wantErr string
	}{
		{name: "Linux tar", target: "linux-amd64"},
		{name: "macOS ARM tar", target: "darwin-arm64"},
		{name: "Windows zip", target: "windows-amd64"},
		{name: "other architecture", target: "darwin-amd64", fault: "target", wantErr: "expected a tgsh-open archive"},
		{name: "other revision", target: "linux-amd64", fault: "release", wantErr: "archive version"},
		{name: "changed archive", target: "linux-amd64", fault: "archive", wantErr: "archive SHA-256"},
		{name: "changed executable", target: "windows-amd64", fault: "manifest", wantErr: "do not match SHA256SUMS"},
		{name: "wrong commit", target: "darwin-arm64", fault: "commit", wantErr: "provenance does not match"},
		{name: "omitted license", target: "windows-amd64", fault: "license", wantErr: "missing package member"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			extension, executable := ".tar.gz", "tgsh-open"
			if tc.target == "windows-amd64" {
				extension, executable = ".zip", "tgsh-open.exe"
			}
			platform, arch, _ := strings.Cut(tc.target, "-")
			recordedCommit := commit
			if tc.fault == "commit" {
				recordedCommit = strings.Repeat("a", 40)
			}
			files := map[string]string{
				executable:                              payload,
				"LICENSE":                               "synthetic license",
				"MODULES.tsv":                           "synthetic modules",
				"licenses/go/" + toolchain + "/LICENSE": "synthetic Go license",
				"licenses/go/" + toolchain + "/PATENTS": "synthetic Go patents",
				"PROVENANCE.txt": fmt.Sprintf("source=https://example.com/project\ncommit=%s\nversion=%s\ngoos=%s\ngoarch=%s\ntoolchain=%s\n",
					recordedCommit, version, platform, arch, toolchain),
			}
			if tc.fault == "license" {
				delete(files, "LICENSE")
			}
			var manifest strings.Builder
			names := make([]string, 0, len(files))
			for name := range files {
				names = append(names, name)
			}
			slices.Sort(names)
			for _, name := range names {
				fmt.Fprintf(&manifest, "%x  ./%s\n", sha256.Sum256([]byte(files[name])), name)
			}
			files["SHA256SUMS"] = manifest.String()
			if tc.fault == "manifest" {
				files[executable] = "changed bytes"
			}
			root := "tgsh-open-" + version + "-" + tc.target
			archive := writeTestArchive(t, root, extension, files)
			checksum := fmt.Sprintf("%x", sha256.Sum256(archive))
			if tc.fault == "archive" {
				archive = append(archive, 0)
			}
			filename := root + extension
			path := filepath.Join(t.TempDir(), filename)
			if err := os.WriteFile(path, archive, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path+".sha256", []byte(checksum+"  "+filename+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			target, expected := tc.target, version
			switch tc.fault {
			case "target":
				target = "darwin-arm64"
			case "release":
				expected = "commit-" + strings.Repeat("b", 40)
			}
			work := t.TempDir()
			binary, gotVersion, gotChecksum, err := stageArchive(path, work, target, expected)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("stageArchive error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || binary != filepath.Join(work, executable) || gotVersion != version || gotChecksum != checksum {
				t.Fatalf("stageArchive = %q, %q, %q, %v", binary, gotVersion, gotChecksum, err)
			}
			if staged, err := os.ReadFile(binary); err != nil || string(staged) != payload {
				t.Fatalf("staged executable = %q, %v", staged, err)
			}
			if entries, err := os.ReadDir(work); err != nil || len(entries) != 1 {
				t.Fatalf("workspace should contain only the executable, got %v, %v", entries, err)
			}
		})
	}
}

func writeTestArchive(t *testing.T, root, extension string, files map[string]string) []byte {
	t.Helper()
	var contents bytes.Buffer
	if extension == ".zip" {
		writer := zip.NewWriter(&contents)
		for name, data := range files {
			header := &zip.FileHeader{Name: root + "/" + name}
			header.SetMode(0755)
			entry, err := writer.CreateHeader(header)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := entry.Write([]byte(data)); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		return contents.Bytes()
	}
	compressed := gzip.NewWriter(&contents)
	writer := tar.NewWriter(compressed)
	if err := writer.WriteHeader(&tar.Header{Name: root + "/", Typeflag: tar.TypeDir, Mode: 0755}); err != nil {
		t.Fatal(err)
	}
	for name, data := range files {
		header := &tar.Header{Name: root + "/" + name, Mode: 0755, Size: int64(len(data))}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	return contents.Bytes()
}
