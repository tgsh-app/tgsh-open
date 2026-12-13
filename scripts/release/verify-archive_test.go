package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"debug/elf"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
)

const fixtureCommit = "0123456789abcdef0123456789abcdef01234567"
const fixtureVersion = "commit-" + fixtureCommit
const fixtureToolchain = "go1.26.0"
const fixtureModule = "example.org/alpha@v1.0.0/"
const fixtureGoRoot = "licenses/go/" + fixtureToolchain + "/"

func TestStageArchive(t *testing.T) {
	// These fixtures encode Go build info directly; they require no compiler,
	// module cache or runnable foreign executable. Real format/native checks
	// remain the responsibility of the release builder and native CI jobs.
	faults := []struct {
		fault   string
		wantErr string
	}{
		{"", ""},
		{"target", "expected a tgsh-open archive"},
		{"release", "archive version"},
		{"archive", "archive SHA-256"},
		{"manifest", "do not match SHA256SUMS"},
		{"commit", "provenance does not match"},
		{"project license", "missing package member"},
		{"empty project license", "empty or nontext license"},
		{"module license", "missing primary license"},
		{"secondary notice", "license documents do not match"},
		{"nested license", "license documents do not match"},
		{"empty license", "empty or nontext license"},
		{"blank license", "empty or nontext license"},
		{"binary license", "empty or nontext license"},
		{"renamed license", "license documents do not match"},
		{"wrong module version directory", "unexpected module license"},
		{"missing module row", "MODULES.tsv does not match"},
		{"extra module row", "MODULES.tsv does not match"},
		{"duplicate module row", "MODULES.tsv does not match"},
		{"module checksum", "MODULES.tsv does not match"},
		{"module version", "MODULES.tsv does not match"},
		{"unsorted module rows", "MODULES.tsv does not match"},
		{"no modules", "MODULES.tsv does not match"},
		{"Go license", "empty or nontext license"},
		{"Go patents", "empty or nontext license"},
		{"Go embedded notices", "empty or nontext license"},
		{"Go embedded family", "Go embedded notices are missing"},
		{"Go vendor", "missing Go vendor license"},
		{"edited coverage manifest", "license manifest does not match executable"},
		{"missing coverage manifest", "missing package member"},
		{"missing anchor", "license manifest does not match executable"},
		{"wrong executable target", "executable build settings"},
		{"wrong executable toolchain", "executable toolchain"},
		{"replacement", "invalid or replaced executable dependency"},
		{"invalid module checksum", "invalid executable module checksum"},
		{"duplicate executable module", "duplicate executable module"},
		{"unsafe module path", "invalid or replaced executable dependency"},
		{"unsafe archive path", "invalid package path"},
		{"tab in path", "invalid package path"},
		{"private variant", ""},
	}
	for _, target := range []string{"linux-amd64", "windows-amd64", "darwin-arm64", "darwin-amd64"} {
		for _, tc := range faults {
			t.Run(target+"/"+tc.fault, func(t *testing.T) {
				files, info := licenseFixture(target)
				executable, _ := targetExecutable(target)
				extension := ".tar.gz"
				if target == "windows-amd64" {
					extension = ".zip"
				}
				license := "licenses/modules/" + fixtureModule + "LICENSE"
				switch tc.fault {
				case "commit":
					files["PROVENANCE.txt"] = strings.ReplaceAll(files["PROVENANCE.txt"], "commit="+fixtureCommit, "commit="+strings.Repeat("a", 40))
				case "project license":
					delete(files, "LICENSE")
				case "empty project license":
					files["LICENSE"] = ""
				case "module license":
					delete(files, license)
				case "secondary notice":
					delete(files, "licenses/modules/"+fixtureModule+"nested/NOTICE")
				case "nested license":
					delete(files, "licenses/modules/example.org/beta/v2@v2.0.0/third_party/LICENSE.third-party")
				case "empty license":
					files[license] = ""
				case "blank license":
					files[license] = " \t\n"
				case "binary license":
					files[license] = "\x00not a license"
				case "renamed license":
					files[license+".txt"] = files[license]
					delete(files, license)
				case "wrong module version directory":
					files[strings.ReplaceAll(license, "@v1.0.0/", "@v1.0.1/")] = files[license]
					delete(files, license)
				case "missing module row":
					_, files["MODULES.tsv"], _ = strings.Cut(files["MODULES.tsv"], "\n")
				case "extra module row":
					files["MODULES.tsv"] += "example.org/extra\tv1.0.0\th1:extra\n"
				case "duplicate module row":
					files["MODULES.tsv"] += strings.SplitAfter(files["MODULES.tsv"], "\n")[0]
				case "module checksum":
					files["MODULES.tsv"] = strings.Replace(files["MODULES.tsv"], "h1:", "h2:", 1)
				case "module version":
					files["MODULES.tsv"] = strings.Replace(files["MODULES.tsv"], "v1.0.0", "v1.0.1", 1)
				case "unsorted module rows":
					rows := strings.SplitAfter(files["MODULES.tsv"], "\n")
					slices.Reverse(rows)
					files["MODULES.tsv"] = strings.Join(rows, "")
				case "no modules":
					files["MODULES.tsv"] = ""
				case "Go license":
					delete(files, fixtureGoRoot+"LICENSE")
				case "Go patents":
					delete(files, fixtureGoRoot+"PATENTS")
				case "Go embedded notices":
					delete(files, fixtureGoRoot+"EMBEDDED-NOTICES.txt")
				case "Go embedded family":
					files[fixtureGoRoot+"EMBEDDED-NOTICES.txt"] = "Cephes Math Library Release\nSun Microsystems\n"
				case "Go vendor":
					delete(files, fixtureGoRoot+"src/vendor/example.org/vendor/LICENSE")
				case "edited coverage manifest":
					delete(files, license)
					files["LICENSES.sha256"] = fixtureNoticeManifest(files)
				case "missing coverage manifest":
					delete(files, "LICENSES.sha256")
				case "missing anchor":
					info.Settings = info.Settings[1:]
				case "wrong executable target":
					info.Settings[1].Value = "other"
				case "wrong executable toolchain":
					info.GoVersion = "go1.26.1"
				case "replacement":
					info.Deps[0].Replace = &debug.Module{Path: "example.org/replacement", Version: "v1.0.0", Sum: info.Deps[0].Sum}
				case "invalid module checksum":
					info.Deps[0].Sum = "h1:bad"
				case "duplicate executable module":
					info.Deps = append(info.Deps, info.Deps[0])
				case "unsafe module path":
					info.Deps[0].Path = "../escape"
				case "unsafe archive path":
					files["../escape"] = "synthetic"
				case "tab in path":
					files["licenses/tab\tLICENSE"] = "synthetic"
				case "private variant":
					files["PROVENANCE.txt"] += "publisher_qr=enabled\n"
				}
				// Mutations above never silently update the executable's anchor.
				files[executable] = fixtureBuildInfo(t, info)
				files["SHA256SUMS"] = fixturePackageManifest(files)
				if tc.fault == "manifest" {
					files[executable] = "changed bytes"
				}
				root := "tgsh-open-" + fixtureVersion + "-" + target
				data := writeTestArchive(t, root, extension, files)
				checksum := fmt.Sprintf("%x", sha256.Sum256(data))
				if tc.fault == "archive" {
					data = append(data, 0)
				}
				path := filepath.Join(t.TempDir(), root+extension)
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path+".sha256", []byte(checksum+"  "+root+extension+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
				checkTarget, expected := target, fixtureVersion
				if tc.fault == "target" {
					if target != "darwin-arm64" {
						checkTarget = "darwin-arm64"
					} else {
						checkTarget = "darwin-amd64"
					}
				}
				if tc.fault == "release" {
					expected = "commit-" + strings.Repeat("b", 40)
				}
				work := t.TempDir()
				binary, version, sum, err := stageArchive(path, work, checkTarget, expected)
				if tc.wantErr != "" {
					if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
						t.Fatalf("stageArchive error = %v, want %q", err, tc.wantErr)
					}
					return
				}
				if err != nil || version != fixtureVersion || sum != checksum || binary != filepath.Join(work, executable) {
					t.Fatalf("stageArchive = %q, %q, %q, %v", binary, version, sum, err)
				}
				if staged, err := os.ReadFile(binary); err != nil || string(staged) != files[executable] {
					t.Fatalf("staged executable differs: %v", err)
				}
				if entries, err := os.ReadDir(work); err != nil || len(entries) != 1 {
					t.Fatalf("workspace should contain only executable: %v, %v", entries, err)
				}
				var out, diagnostics bytes.Buffer
				if code := run(t.Context(), []string{"-archive", "-package-only", "-target", target, path}, &out, &diagnostics); code != 0 {
					t.Fatalf("package-only: exit %d: %s", code, &diagnostics)
				}
			})
		}
	}
}

func TestPackageDirLicenseCoverage(t *testing.T) {
	// An absent module cache cannot affect customer package checks.
	t.Setenv("GOMODCACHE", filepath.Join(t.TempDir(), "absent module cache"))
	for _, target := range []string{"linux-amd64", "windows-amd64", "darwin-arm64", "darwin-amd64"} {
		for _, fault := range []string{"", "missing", "empty", "renamed", "both manifests rewritten"} {
			t.Run(target+"/"+fault, func(t *testing.T) {
				files, info := licenseFixture(target)
				executable, _ := targetExecutable(target)
				files[executable] = fixtureBuildInfo(t, info)
				license := "licenses/modules/" + fixtureModule + "LICENSE"
				switch fault {
				case "missing", "both manifests rewritten":
					delete(files, license)
				case "empty":
					files[license] = ""
				case "renamed":
					files[license+".txt"] = files[license]
					delete(files, license)
				}
				if fault == "both manifests rewritten" {
					files["LICENSES.sha256"] = fixtureNoticeManifest(files)
				}
				files["SHA256SUMS"] = fixturePackageManifest(files)
				root := t.TempDir()
				for name, data := range files {
					path := filepath.Join(root, filepath.FromSlash(name))
					if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte(data), 0700); err != nil {
						t.Fatal(err)
					}
				}
				var out, diagnostics bytes.Buffer
				code := run(t.Context(), []string{"-package-dir", "-target", target, "-expected-version", fixtureVersion, root}, &out, &diagnostics)
				if fault == "" {
					if code != 0 || diagnostics.Len() != 0 {
						t.Fatalf("valid directory: exit %d: %s", code, &diagnostics)
					}
				} else if code != 1 || out.Len() != 0 || !strings.Contains(diagnostics.String(), "license") {
					t.Fatalf("incomplete directory: exit %d, stdout %q, stderr %q", code, &out, &diagnostics)
				}
			})
		}
	}
}

func licenseFixture(target string) (map[string]string, *debug.BuildInfo) {
	platform, arch, _ := strings.Cut(target, "-")
	sum := "h1:" + base64.StdEncoding.EncodeToString(make([]byte, sha256.Size))
	deps := []*debug.Module{{Path: "example.org/alpha", Version: "v1.0.0", Sum: sum}, {Path: "example.org/beta/v2", Version: "v2.0.0", Sum: sum}}
	// A target-dependent dependency proves the check does not pin a count or
	// compare every target with one host's dependency graph.
	if platform == "windows" {
		deps = append(deps, &debug.Module{Path: "example.org/windows", Version: "v1.0.0", Sum: sum})
	}
	files := map[string]string{
		"LICENSE":                              "synthetic project license\n",
		"PROVENANCE.txt":                       fmt.Sprintf("source=https://example.org/project\ncommit=%s\nversion=%s\ngoos=%s\ngoarch=%s\ncgo_enabled=0\ntoolchain=%s\n", fixtureCommit, fixtureVersion, platform, arch, fixtureToolchain),
		fixtureGoRoot + "LICENSE":              "synthetic Go license\n",
		fixtureGoRoot + "PATENTS":              "synthetic Go patent grant\n",
		fixtureGoRoot + "EMBEDDED-NOTICES.txt": "Cephes Math Library Release\nCopyright Sun Microsystems\nCopyright The fiat-crypto Authors\n",
		fixtureGoRoot + "src/vendor/example.org/vendor/LICENSE": "synthetic Go vendor license\n",
	}
	for _, dep := range deps {
		files["MODULES.tsv"] += dep.Path + "\t" + dep.Version + "\t" + dep.Sum + "\n"
		files["licenses/modules/"+dep.Path+"@"+dep.Version+"/LICENSE"] = "synthetic module license\n"
	}
	files["licenses/modules/"+fixtureModule+"nested/NOTICE"] = "synthetic nested notice\n"
	files["licenses/modules/example.org/beta/v2@v2.0.0/third_party/LICENSE.third-party"] = "synthetic third party license\n"
	files["LICENSES.sha256"] = fixtureNoticeManifest(files)
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(files["LICENSES.sha256"])))
	return files, &debug.BuildInfo{GoVersion: fixtureToolchain, Path: "example.org/project/cmd", Main: debug.Module{Path: "example.org/project", Version: "(devel)"}, Deps: deps, Settings: []debug.BuildSetting{
		{Key: "-tags", Value: "tgsh_licenses_sha256_" + digest},
		{Key: "GOOS", Value: platform}, {Key: "GOARCH", Value: arch}, {Key: "CGO_ENABLED", Value: "0"},
	}}
}

func fixtureNoticeManifest(files map[string]string) string {
	var names []string
	for name := range files {
		if name == "LICENSE" || strings.HasPrefix(name, "licenses/") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	var out strings.Builder
	for _, name := range names {
		fmt.Fprintf(&out, "%x  %s\n", sha256.Sum256([]byte(files[name])), name)
	}
	return out.String()
}

func fixturePackageManifest(files map[string]string) string {
	var names []string
	for name := range files {
		if name != "SHA256SUMS" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	var out strings.Builder
	for _, name := range names {
		fmt.Fprintf(&out, "%x  ./%s\n", sha256.Sum256([]byte(files[name])), name)
	}
	return out.String()
}

// A non-runnable ELF container with inline Go build info, suitable for inspection
// on every host OS. No Go build is needed to construct a package fixture.
func fixtureBuildInfo(t *testing.T, info *debug.BuildInfo) string {
	t.Helper()
	data := make([]byte, 32)
	copy(data, "\xff Go buildinf:")
	data[14], data[15] = 8, 2
	for _, value := range []string{info.GoVersion, strings.Repeat("a", 16) + info.String() + strings.Repeat("b", 16)} {
		data = binary.AppendUvarint(data, uint64(len(value)))
		data = append(data, value...)
	}
	var contents bytes.Buffer
	header := elf.Header64{Type: uint16(elf.ET_EXEC), Machine: uint16(elf.EM_X86_64), Version: 1, Phoff: 64, Ehsize: 64, Phentsize: 56, Phnum: 1}
	copy(header.Ident[:], "\x7fELF\x02\x01\x01")
	program := elf.Prog64{Type: uint32(elf.PT_LOAD), Flags: uint32(elf.PF_R | elf.PF_W), Off: 256, Vaddr: 4096, Filesz: uint64(len(data)), Memsz: uint64(len(data)), Align: 16}
	for _, value := range []any{header, program} {
		if err := binary.Write(&contents, binary.LittleEndian, value); err != nil {
			t.Fatal(err)
		}
	}
	contents.Write(make([]byte, 256-contents.Len()))
	contents.Write(data)
	return contents.String()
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
