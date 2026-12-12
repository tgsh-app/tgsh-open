// Command artifact inspects foreign executables and writes Windows release ZIPs.
package main

import (
	"archive/zip"
	"debug/macho"
	"debug/pe"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"time"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	switch {
	case len(args) == 3 && args[0] == "check-binary":
		file, err := os.Open(args[2])
		if err != nil {
			return err
		}
		defer file.Close()
		return checkBinary(args[1], file)
	case len(args) == 4 && args[0] == "zip":
		epoch, err := strconv.ParseInt(args[3], 10, 64)
		if err != nil {
			return fmt.Errorf("invalid source epoch: %w", err)
		}
		file, err := os.Create(args[2])
		if err != nil {
			return err
		}
		return errors.Join(writeZIP(file, args[1], time.Unix(epoch, 0).UTC()), file.Close())
	default:
		return errors.New("usage: artifact check-binary TARGET FILE or artifact zip PACKAGE FILE EPOCH")
	}
}

func checkBinary(target string, reader io.ReaderAt) error {
	switch target {
	case "windows-amd64":
		file, err := pe.NewFile(reader)
		if err != nil {
			return fmt.Errorf("read PE executable: %w", err)
		}
		header, ok := file.OptionalHeader.(*pe.OptionalHeader64)
		if file.Machine != pe.IMAGE_FILE_MACHINE_AMD64 || !ok || header.AddressOfEntryPoint == 0 ||
			file.Characteristics&pe.IMAGE_FILE_EXECUTABLE_IMAGE == 0 || file.Characteristics&pe.IMAGE_FILE_DLL != 0 {
			return errors.New("expected an amd64 PE32+ executable")
		}
	case "darwin-amd64", "darwin-arm64":
		file, err := macho.NewFile(reader)
		if err != nil {
			return fmt.Errorf("read Mach-O executable: %w", err)
		}
		cpu := macho.CpuAmd64
		if target == "darwin-arm64" {
			cpu = macho.CpuArm64
		}
		if file.Magic != macho.Magic64 || file.Type != macho.TypeExec || file.Cpu != cpu {
			return fmt.Errorf("expected a 64-bit Mach-O executable for %s", cpu)
		}
	default:
		return fmt.Errorf("unknown cross-build target %q", target)
	}
	return nil
}

func writeZIP(out io.Writer, root string, stamp time.Time) error {
	archive := zip.NewWriter(out)
	parent := filepath.Base(root)
	files := os.DirFS(root)
	err := fs.WalkDir(files, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("ZIP input must be a regular file: %s", name)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		header := &zip.FileHeader{Name: path.Join(parent, name), Method: zip.Deflate, Modified: stamp}
		header.SetMode(0644 | info.Mode().Perm()&0111)
		writer, err := archive.CreateHeader(header)
		if err != nil {
			return err
		}
		file, err := files.Open(name)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(writer, file)
		return errors.Join(copyErr, file.Close())
	})
	if err != nil {
		return err
	}
	return archive.Close()
}
