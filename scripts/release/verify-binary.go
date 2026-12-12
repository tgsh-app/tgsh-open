// verify-binary exercises the offline CLI of a locally runnable binary or release archive.
package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	searchQuery      = "Offline release check"
	searchZone       = "America/New_York"
	exportDir        = "Desktop export é"
	attachmentName   = "sample attachment.pdf"
	attachment       = "%PDF-1.7\n\x00\x01\xff\r\nOffline attachment\n"
	popplerRequired  = "requires Poppler pdftotext on PATH"
	sessionName      = "gotd.session.default.user.e2d82b69c20f92e586daf09225696352.json" // MD5 of default:41:user:
	syntheticSession = "invalid synthetic session\n"
	desktopJSON      = `{
		"name": "Synthetic channel", "type": "public_channel", "id": 725,
		"messages": [{"id": 2, "type": "message", "date_unixtime": "123",
			"text": "` + searchQuery + `", "file": "` + attachmentName + `"}]
	}`
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, out, diagnostics io.Writer) int {
	flags := flag.NewFlagSet("verify-binary", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	archive := flags.Bool("archive", false, "verify a candidate archive and its adjacent .sha256 file")
	expectedVersion := flags.String("expected-version", "", "require this exact version from --version")
	timeout := flags.Duration("timeout", time.Minute, "time limit for the candidate checks")
	flags.Usage = func() {
		fmt.Fprintln(diagnostics, "Usage: verify-binary [options] BINARY (or -archive with ARCHIVE)")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 1 || flags.Arg(0) == "" || *timeout <= 0 {
		flags.Usage()
		return 2
	}

	path := flags.Arg(0)
	version := *expectedVersion
	var checksum string
	if *archive {
		work, err := os.MkdirTemp("", "tgsh-open package ")
		if err != nil {
			fmt.Fprintln(diagnostics, "Offline verification failed:", err)
			return 1
		}
		defer os.RemoveAll(work)
		target := runtime.GOOS + "-" + runtime.GOARCH
		var binary string
		binary, version, checksum, err = stageArchive(path, work, target, version)
		if err != nil {
			fmt.Fprintln(diagnostics, "Package verification failed:", err)
			return 1
		}
		path = binary
		fmt.Fprintf(out, "Package verified for %s: %s  %s\n", target, checksum, filepath.Base(flags.Arg(0)))
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	version, err := verifyBinary(ctx, path, version)
	if err != nil {
		fmt.Fprintln(diagnostics, "Offline verification failed:", err)
		return 1
	}
	fmt.Fprintf(out, "Offline verification passed for %q (doctor, Desktop import, IANA date filtering, missing Poppler, extraction, malformed import).\n", version)
	return 0
}

// stageArchive checks both checksum layers and stages only the executable.
func stageArchive(archivePath, work, target, expectedVersion string) (string, string, string, error) {
	extension, executable := ".tar.gz", "tgsh-open"
	switch target {
	case "linux-amd64", "darwin-amd64", "darwin-arm64":
	case "windows-amd64":
		extension, executable = ".zip", "tgsh-open.exe"
	default:
		return "", "", "", fmt.Errorf("unsupported native target %q", target)
	}
	filename := filepath.Base(archivePath)
	root, ok := strings.CutSuffix(filename, extension)
	version, hasPrefix := strings.CutPrefix(root, "tgsh-open-")
	version, hasTarget := strings.CutSuffix(version, "-"+target)
	if !ok || !hasPrefix || !hasTarget || version == "" {
		return "", "", "", fmt.Errorf("expected a tgsh-open archive for %s", target)
	}
	if expectedVersion != "" && version != expectedVersion {
		return "", "", "", fmt.Errorf("archive version %q, want %q", version, expectedVersion)
	}

	f, err := os.Open(archivePath)
	if err != nil {
		return "", "", "", err
	}
	defer f.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil {
		return "", "", "", err
	}
	checksum := hex.EncodeToString(hash.Sum(nil))
	sidecar, err := os.ReadFile(archivePath + ".sha256")
	if err != nil {
		return "", "", "", err
	}
	if string(sidecar) != checksum+"  "+filename+"\n" {
		return "", "", "", errors.New("archive SHA-256 or checksum filename mismatch")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", "", "", err
	}

	binary := filepath.Join(work, executable)
	sums := make(map[string]string)
	var manifest, provenance []byte
	err = visitArchive(f, extension, func(name string, mode fs.FileMode, contents io.Reader) error {
		name = strings.TrimSuffix(name, "/")
		if !fs.ValidPath(name) || strings.ContainsAny(name, "\\\r\n") || (name != root && !strings.HasPrefix(name, root+"/")) {
			return fmt.Errorf("invalid package path %q", name)
		}
		if mode.IsDir() {
			return nil
		}
		if !mode.IsRegular() || name == root {
			return fmt.Errorf("nonregular package member %q", name)
		}
		name = strings.TrimPrefix(name, root+"/")
		if _, ok := sums[name]; ok {
			return fmt.Errorf("duplicate package member %q", name)
		}

		hash := sha256.New()
		switch name {
		case "PROVENANCE.txt", "SHA256SUMS":
			const maxMetadata = 1 << 20
			data, err := io.ReadAll(io.LimitReader(contents, maxMetadata+1))
			if err != nil {
				return err
			}
			if len(data) > maxMetadata {
				return fmt.Errorf("oversized package member %q", name)
			}
			if name == "SHA256SUMS" {
				manifest = data
			} else {
				provenance = data
			}
			hash.Write(data)
		case executable:
			if extension != ".zip" && mode.Perm()&0100 == 0 {
				return errors.New("packaged executable has no owner execute bit")
			}
			file, err := os.OpenFile(binary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
			if err != nil {
				return err
			}
			_, err = io.Copy(io.MultiWriter(hash, file), contents)
			if err := errors.Join(err, file.Close()); err != nil {
				return err
			}
		default:
			if _, err := io.Copy(hash, contents); err != nil {
				return err
			}
		}
		sums[name] = hex.EncodeToString(hash.Sum(nil))
		return nil
	})
	if err != nil {
		return "", "", "", err
	}
	delete(sums, "SHA256SUMS")
	names := make([]string, 0, len(sums))
	for name := range sums {
		names = append(names, name)
	}
	slices.Sort(names)
	var actual bytes.Buffer
	for _, name := range names {
		fmt.Fprintf(&actual, "%s  ./%s\n", sums[name], name)
	}
	if !bytes.Equal(manifest, actual.Bytes()) {
		return "", "", "", errors.New("package contents do not match SHA256SUMS")
	}

	fields := make(map[string]string)
	for line := range strings.SplitSeq(string(provenance), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			if _, exists := fields[key]; exists {
				return "", "", "", fmt.Errorf("duplicate provenance field %q", key)
			}
			fields[key] = value
		}
	}
	commit := fields["commit"]
	if _, err := hex.DecodeString(commit); err != nil || (len(commit) != 40 && len(commit) != 64) {
		return "", "", "", errors.New("invalid provenance commit")
	}
	recordedVersion := "commit-" + commit
	if !strings.HasPrefix(version, "commit-") {
		recordedVersion = fields["tag"]
	}
	if fields["source"] == "" || fields["version"] != version ||
		fields["goos"]+"-"+fields["goarch"] != target ||
		version != recordedVersion {
		return "", "", "", errors.New("provenance does not match the candidate version and target")
	}
	goLicenseDir := "licenses/go/" + fields["toolchain"]
	for _, name := range []string{executable, "LICENSE", "MODULES.tsv", goLicenseDir + "/LICENSE", goLicenseDir + "/PATENTS"} {
		if _, ok := sums[name]; !ok {
			return "", "", "", fmt.Errorf("missing package member %q", name)
		}
	}
	return binary, version, checksum, nil
}

func visitArchive(file *os.File, extension string, visit func(string, fs.FileMode, io.Reader) error) error {
	if extension == ".zip" {
		info, err := file.Stat()
		if err != nil {
			return err
		}
		archive, err := zip.NewReader(file, info.Size())
		if err != nil {
			return err
		}
		for _, entry := range archive.File {
			contents, err := entry.Open()
			if err != nil {
				return err
			}
			if err := errors.Join(visit(entry.Name, entry.Mode(), contents), contents.Close()); err != nil {
				return err
			}
		}
		return nil
	}
	compressed, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer compressed.Close()
	archive := tar.NewReader(compressed)
	for {
		entry, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		// Hard links can have regular file mode bits in tar headers.
		if entry.Typeflag != tar.TypeReg && entry.Typeflag != tar.TypeDir {
			return fmt.Errorf("unsupported tar member %q", entry.Name)
		}
		if err := visit(entry.Name, entry.FileInfo().Mode(), archive); err != nil {
			return err
		}
	}
}

func verifyBinary(ctx context.Context, path, expectedVersion string) (version string, err error) {
	binary, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(binary)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("candidate %q must be a regular file", binary)
	}

	tempDir, err := filepath.Abs(os.TempDir())
	if err != nil {
		return "", err
	}
	work, err := os.MkdirTemp(tempDir, "tgsh-open verify ")
	if err != nil {
		return "", err
	}
	defer func() {
		if cleanupErr := os.RemoveAll(work); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("remove verification workspace: %w", cleanupErr))
		}
	}()

	home := filepath.Join(work, "empty profile")
	temp := filepath.Join(work, "temp files")
	export := filepath.Join(work, exportDir)
	for _, dir := range []string{home, temp, export} {
		if err := os.Mkdir(dir, 0700); err != nil {
			return "", err
		}
	}
	// Start with an allowlist. os/exec also supplies SYSTEMROOT on Windows.
	env := []string{
		"HOME=" + home, "XDG_CONFIG_HOME=" + home,
		"USERPROFILE=" + home, "APPDATA=" + home, "LOCALAPPDATA=" + home,
		"TMPDIR=" + temp, "TMP=" + temp, "TEMP=" + temp,
	}
	invoke := func(wantExit int, args ...string) ([]byte, string, error) {
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Dir = work
		cmd.Env = env
		cmd.WaitDelay = time.Second
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		stdout, err := cmd.Output()
		if ctx.Err() != nil {
			return nil, "", fmt.Errorf("%q: %w", args, ctx.Err())
		}
		var exitErr *exec.ExitError
		code := 0
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
		} else if err != nil {
			return nil, "", fmt.Errorf("%q: %w", args, err)
		}
		diagnostic := strings.TrimSpace(stderr.String())
		if code != wantExit {
			return nil, "", fmt.Errorf("%q: exit %d, want %d (stderr: %q)", args, code, wantExit, diagnostic)
		}
		return stdout, diagnostic, nil
	}

	stdout, _, err := invoke(0, "--version")
	if err != nil {
		return "", err
	}
	var release struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(stdout, &release); err != nil {
		return "", fmt.Errorf("decode --version output: %w", err)
	}
	if strings.TrimSpace(release.Version) == "" {
		return "", errors.New("--version returned an empty version")
	}
	if expectedVersion != "" && release.Version != expectedVersion {
		return "", fmt.Errorf("--version returned %q, want %q", release.Version, expectedVersion)
	}

	checkDoctor := func(want string, args ...string) error {
		stdout, _, err := invoke(1, append([]string{"doctor", "--account", "default"}, args...)...)
		if err != nil {
			return err
		}
		var doctor struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(stdout, &doctor); err != nil {
			return fmt.Errorf("decode doctor output: %w", err)
		}
		if doctor.Status != want {
			return fmt.Errorf("doctor reported %q, want %s", doctor.Status, want)
		}
		return nil
	}
	if err := checkDoctor("config_missing"); err != nil {
		return "", err
	}
	config := filepath.Join(home, "synthetic config.yaml")
	session := filepath.Join(home, sessionName)
	if err := os.WriteFile(config, []byte("keychain: false\napp_id: 41\n"), 0600); err != nil {
		return "", err
	}
	if err := checkDoctor("session_missing", "--config", config); err != nil {
		return "", err
	}
	if err := os.Mkdir(session, 0700); err != nil {
		return "", err
	}
	if err := checkDoctor("session_unreadable", "--config", config); err != nil {
		return "", err
	}
	if err := os.Remove(session); err != nil {
		return "", err
	}
	if err := os.WriteFile(session, []byte(syntheticSession), 0600); err != nil {
		return "", err
	}
	if err := checkDoctor("session_invalid", "--config", config); err != nil {
		return "", err
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(session, 0000); err != nil {
			return "", err
		}
		// A privileged runner may still read chmod 0000 files.
		file, err := os.Open(session)
		switch {
		case errors.Is(err, os.ErrPermission):
			if err := checkDoctor("session_unreadable", "--config", config); err != nil {
				return "", err
			}
		case err != nil:
			return "", err
		default:
			file.Close()
		}
	}

	input := filepath.Join(export, "result.json")
	source := filepath.Join(export, attachmentName)
	if err := os.WriteFile(input, []byte(desktopJSON), 0600); err != nil {
		return "", err
	}
	if err := os.WriteFile(source, []byte(attachment), 0600); err != nil {
		return "", err
	}
	db := filepath.Join(work, "sample archive é.sqlite")
	stdout, _, err = invoke(0, "archive", "import", "--db", db, "--source", "desktop", input)
	if err != nil {
		return "", err
	}
	var imported struct {
		ChannelID   int64  `json:"channel_id"`
		Source      string `json:"source"`
		Messages    int    `json:"messages"`
		StoredFiles int    `json:"stored_files"`
	}
	if err := json.Unmarshal(stdout, &imported); err != nil {
		return "", fmt.Errorf("decode archive import output: %w", err)
	}
	if imported.ChannelID != 725 || imported.Source != "desktop" || imported.Messages != 1 || imported.StoredFiles != 1 {
		return "", fmt.Errorf("archive import returned %+v, want one Desktop message and one stored file in channel 725", imported)
	}

	// The message at 00:02 UTC on Jan 1 belongs to Dec 31 in New York.
	type searchHit struct {
		ChannelID   int64 `json:"channel_id"`
		MessageID   int64 `json:"message_id"`
		Extractable bool  `json:"extractable"`
	}
	searchDate := func(date string) ([]searchHit, error) {
		stdout, _, err := invoke(0, "archive", "search", "--db", db, "--query", searchQuery,
			"--from", date, "--to", date, "--timezone", searchZone)
		if err != nil {
			return nil, err
		}
		var search struct {
			Matches []searchHit `json:"matches"`
		}
		if err := json.Unmarshal(stdout, &search); err != nil {
			return nil, fmt.Errorf("decode archive search output: %w", err)
		}
		return search.Matches, nil
	}
	matches, err := searchDate("1969-12-31")
	if err != nil {
		return "", err
	}
	if len(matches) != 1 || matches[0] != (searchHit{ChannelID: 725, MessageID: 2, Extractable: true}) {
		return "", fmt.Errorf("archive search returned %+v, want one extractable hit for channel 725 message 2", matches)
	}
	matches, err = searchDate("1970-01-01")
	if err != nil {
		return "", err
	}
	if len(matches) != 0 {
		return "", fmt.Errorf("archive search included the message on the wrong date in %s", searchZone)
	}

	// The fixture has a PDF header so indexing attempts to find the extractor.
	_, diagnostic, err := invoke(1, "archive", "index-pdf", "--db", db)
	if err != nil {
		return "", err
	}
	if !strings.Contains(diagnostic, popplerRequired) {
		return "", fmt.Errorf("archive index-pdf: want missing Poppler diagnostic, got %q", diagnostic)
	}

	// Require extraction from the archive after the original file is gone.
	if err := os.Remove(source); err != nil {
		return "", err
	}
	stdout, _, err = invoke(0, "archive", "extract", "--db", db, "--channel", "725", "--message", "2")
	if err != nil {
		return "", err
	}
	if !bytes.Equal(stdout, []byte(attachment)) {
		return "", fmt.Errorf("archive extract: attachment bytes differ (got %d bytes, want %d)", len(stdout), len(attachment))
	}

	broken := filepath.Join(export, "corrupt result.json")
	if err := os.WriteFile(broken, []byte(`{"messages":[`), 0600); err != nil {
		return "", err
	}
	rejectedDB := filepath.Join(work, "rejected archive.sqlite")
	_, diagnostic, err = invoke(1, "archive", "import", "--db", rejectedDB, "--source", "desktop", broken)
	if err != nil {
		return "", err
	}
	if !strings.Contains(diagnostic, "invalid export JSON") {
		return "", fmt.Errorf("malformed Desktop import: want invalid export JSON diagnostic, got %q", diagnostic)
	}
	if _, err := os.Lstat(rejectedDB); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return "", fmt.Errorf("check malformed import destination: %w", err)
		}
		return "", errors.New("malformed Desktop import created an archive")
	}
	return release.Version, nil
}
