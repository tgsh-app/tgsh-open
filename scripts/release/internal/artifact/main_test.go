package main

import (
	"archive/zip"
	"bytes"
	"debug/macho"
	"debug/pe"
	"encoding/binary"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestCheckBinary(t *testing.T) {
	mach := func(cpu macho.Cpu, kind macho.Type) []byte {
		var data bytes.Buffer
		binary.Write(&data, binary.LittleEndian, macho.FileHeader{Magic: macho.Magic64, Cpu: cpu, Type: kind})
		binary.Write(&data, binary.LittleEndian, uint32(0)) // Reserved field.
		return data.Bytes()
	}
	windows := func(cpu, characteristics uint16) []byte {
		var data bytes.Buffer
		stub := make([]byte, 96)
		copy(stub, "MZ")
		binary.LittleEndian.PutUint32(stub[0x3c:], uint32(len(stub)))
		data.Write(stub)
		data.WriteString("PE\x00\x00")
		header := pe.OptionalHeader64{Magic: 0x20b, AddressOfEntryPoint: 0x1000, NumberOfRvaAndSizes: 16}
		binary.Write(&data, binary.LittleEndian, pe.FileHeader{
			Machine: cpu, Characteristics: characteristics, SizeOfOptionalHeader: uint16(binary.Size(header)),
		})
		binary.Write(&data, binary.LittleEndian, header)
		return data.Bytes()
	}
	const exe = pe.IMAGE_FILE_EXECUTABLE_IMAGE
	for _, tc := range []struct {
		name, target string
		data         []byte
		wantErr      bool
	}{
		{"Windows amd64", "windows-amd64", windows(pe.IMAGE_FILE_MACHINE_AMD64, exe), false},
		{"Windows arm64", "windows-amd64", windows(pe.IMAGE_FILE_MACHINE_ARM64, exe), true},
		{"Windows DLL", "windows-amd64", windows(pe.IMAGE_FILE_MACHINE_AMD64, exe|pe.IMAGE_FILE_DLL), true},
		{"macOS arm64", "darwin-arm64", mach(macho.CpuArm64, macho.TypeExec), false},
		{"macOS amd64", "darwin-amd64", mach(macho.CpuAmd64, macho.TypeExec), false},
		{"wrong macOS architecture", "darwin-amd64", mach(macho.CpuArm64, macho.TypeExec), true},
		{"macOS dylib", "darwin-amd64", mach(macho.CpuAmd64, macho.TypeDylib), true},
		{"wrong format", "windows-amd64", mach(macho.CpuAmd64, macho.TypeExec), true},
		{"invalid target", "linux-amd64", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkBinary(tc.target, bytes.NewReader(tc.data)); (err != nil) != tc.wantErr {
				t.Fatalf("checkBinary(%q) = %v, want error %v", tc.target, err, tc.wantErr)
			}
		})
	}
}

func TestWriteZIP(t *testing.T) {
	const rootName = "tgsh-open-v1.2.3-windows-amd64"
	root := filepath.Join(t.TempDir(), rootName)
	if err := os.MkdirAll(filepath.Join(root, "licenses"), 0700); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"tgsh-open.exe":       "synthetic executable",
		"licenses/NOTICE.txt": "synthetic notice",
	}
	for name, content := range want {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(name)), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	stamp := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	var first, second bytes.Buffer
	if err := writeZIP(&first, root, stamp); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(root, "tgsh-open.exe"), stamp.Add(time.Hour), stamp.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := writeZIP(&second, root, stamp); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatal("package bytes depend on input file timestamps")
	}
	archive, err := zip.NewReader(bytes.NewReader(first.Bytes()), int64(first.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, file := range archive.File {
		names = append(names, file.Name)
		if !file.Modified.Equal(stamp) || file.Mode().Perm() != 0644 {
			t.Errorf("%s has timestamp %v and mode %v", file.Name, file.Modified, file.Mode())
		}
	}
	if !slices.Equal(names, []string{rootName + "/licenses/NOTICE.txt", rootName + "/tgsh-open.exe"}) {
		t.Fatalf("unexpected ZIP entries: %q", names)
	}
	for name, content := range want {
		got, err := fs.ReadFile(archive, rootName+"/"+name)
		if err != nil || string(got) != content {
			t.Errorf("%s = %q, %v", name, got, err)
		}
	}
}
