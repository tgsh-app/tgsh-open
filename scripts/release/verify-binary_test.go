package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const candidatePrefix = "offline candidate "

func TestVerifyBinary(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		options []string
		wantErr string
	}{
		{mode: "valid", options: []string{"-expected-version", "v1.2.3"}},
		{mode: "wrong version", options: []string{"-expected-version", "v9.9.9"}, wantErr: `--version returned "v1.2.3", want "v9.9.9"`},
		{mode: "wrong doctor status", wantErr: `doctor reported "config_invalid", want config_missing`},
		{mode: "wrong session status", wantErr: `doctor reported "session_invalid", want session_unreadable`},
		{mode: "wrong match", wantErr: "want one extractable hit"},
		{mode: "ignores dates", wantErr: "included the message on the wrong date"},
		{mode: "wrong Poppler error", wantErr: "want missing Poppler diagnostic"},
		{mode: "wrong bytes", wantErr: "attachment bytes differ"},
		{mode: "accept corrupt", wantErr: "exit 0, want 1"},
		{mode: "publish corrupt", wantErr: "malformed Desktop import created an archive"},
		{mode: "slow", options: []string{"-timeout", "100ms"}, wantErr: "context deadline exceeded"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			root := t.TempDir()
			binDir := filepath.Join(root, "candidate binaries")
			scratch := filepath.Join(root, "test scratch")
			for _, dir := range []string{binDir, scratch} {
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			name := candidatePrefix + tc.mode + ".exe"
			copyTestExecutable(t, filepath.Join(binDir, name))
			for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
				t.Setenv(key, scratch)
			}
			for _, key := range []string{"APP_ID", "APP_HASH", "TG_PROXY", "HTTPS_PROXY"} {
				t.Setenv(key, "synthetic parent value")
			}
			t.Chdir(root)
			args := append(slices.Clone(tc.options), filepath.Join("candidate binaries", name))
			var out, diagnostics bytes.Buffer
			code := run(t.Context(), args, &out, &diagnostics)
			if tc.wantErr == "" {
				if code != 0 || !strings.Contains(out.String(), `passed for "v1.2.3"`) || diagnostics.Len() != 0 {
					t.Errorf("exit %d, stdout %q, stderr %q", code, &out, &diagnostics)
				}
			} else if code != 1 || out.Len() != 0 || !strings.Contains(diagnostics.String(), tc.wantErr) {
				t.Errorf("exit %d, stdout %q, stderr %q, want failure containing %q", code, &out, &diagnostics, tc.wantErr)
			}
			if entries, err := os.ReadDir(scratch); err != nil || len(entries) != 0 {
				t.Errorf("verification workspace was left behind: %v, %v", entries, err)
			}
			if entries, err := os.ReadDir(binDir); err != nil || len(entries) != 1 || entries[0].Name() != name {
				t.Errorf("candidate directory changed: %v, %v", entries, err)
			}
		})
	}
}

func copyTestExecutable(t *testing.T, dest string) {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0700)
	if err != nil {
		t.Fatal(err)
	}
	_, copyErr := io.Copy(dst, src)
	if err := errors.Join(copyErr, dst.Close()); err != nil {
		t.Fatal(err)
	}
}

// Reuse the Go test executable as an offline, shell-free CLI stand-in.
func TestMain(m *testing.M) {
	name := filepath.Base(os.Args[0])
	if strings.HasPrefix(name, candidatePrefix) {
		mode := strings.TrimSuffix(strings.TrimPrefix(name, candidatePrefix), ".exe")
		code, err := offlineCandidate(mode, os.Args[1:])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(code)
	}
	os.Exit(m.Run())
}

func offlineCandidate(mode string, args []string) (int, error) {
	home := os.Getenv("HOME")
	work := filepath.Dir(home)
	workingDir, cwdErr := os.Stat(".")
	workspace, workErr := os.Stat(work)
	if !filepath.IsAbs(home) || cwdErr != nil || workErr != nil || !os.SameFile(workingDir, workspace) {
		return 3, errors.New("candidate is missing an isolated working directory")
	}
	for _, key := range []string{"XDG_CONFIG_HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA"} {
		if os.Getenv(key) != home {
			return 3, fmt.Errorf("%s is outside the isolated profile", key)
		}
	}
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		if path := os.Getenv(key); filepath.Dir(path) != work {
			return 3, fmt.Errorf("%s is outside the workspace", key)
		}
	}
	for _, key := range []string{"APP_ID", "APP_HASH", "TG_PROXY", "HTTPS_PROXY", "PATH"} {
		if _, present := os.LookupEnv(key); present {
			return 3, fmt.Errorf("inherited %s", key)
		}
	}

	switch {
	case slices.Equal(args, []string{"--version"}):
		if mode == "slow" {
			time.Sleep(3 * time.Second)
		}
		fmt.Fprintln(os.Stdout, `{"version":"v1.2.3"}`)
		return 0, nil
	case slices.Equal(args, []string{"doctor", "--account", "default"}):
		if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
			return 3, fmt.Errorf("candidate profile is not empty: %v, %v", entries, err)
		}
		status := "config_missing"
		if mode == "wrong doctor status" {
			status = "config_invalid"
		}
		fmt.Fprintf(os.Stdout, "{\"status\":%q}\n", status)
		return 1, nil
	case slices.Equal(args, []string{"doctor", "--account", "default", "--config", filepath.Join(home, "synthetic config.yaml")}):
		session := filepath.Join(home, sessionName)
		status := "session_invalid"
		switch info, err := os.Stat(session); {
		case errors.Is(err, os.ErrNotExist):
			status = "session_missing"
		case err != nil:
			return 3, err
		case info.IsDir():
			if mode != "wrong session status" {
				status = "session_unreadable"
			}
		default:
			data, err := os.ReadFile(session)
			if errors.Is(err, os.ErrPermission) {
				status = "session_unreadable"
			} else if err != nil || string(data) != syntheticSession {
				return 3, fmt.Errorf("unexpected session fixture: %q, %v", data, err)
			}
		}
		fmt.Fprintf(os.Stdout, "{\"status\":%q}\n", status)
		return 1, nil
	}

	if len(args) < 4 || args[0] != "archive" || args[2] != "--db" ||
		filepath.Dir(args[3]) != work || !strings.Contains(filepath.Base(args[3]), " ") {
		return 3, fmt.Errorf("unexpected archive arguments: %q", args)
	}
	db := args[3]
	switch args[1] {
	case "import":
		if len(args) != 7 || args[4] != "--source" || args[5] != "desktop" ||
			filepath.Dir(filepath.Dir(args[6])) != work || !strings.Contains(filepath.Dir(args[6]), " ") {
			return 3, fmt.Errorf("unexpected import arguments: %q", args)
		}
		data, err := os.ReadFile(args[6])
		if err != nil {
			return 3, err
		}
		if !json.Valid(data) {
			if mode == "accept corrupt" {
				return 0, nil
			}
			if mode == "publish corrupt" {
				if err := os.WriteFile(db, nil, 0600); err != nil {
					return 3, err
				}
			}
			return 1, errors.New("invalid export JSON")
		}
		payload, err := os.ReadFile(filepath.Join(filepath.Dir(args[6]), attachmentName))
		if err != nil {
			return 3, err
		}
		if err := os.WriteFile(db, payload, 0600); err != nil {
			return 3, err
		}
		fmt.Fprintln(os.Stdout, `{"channel_id":725,"source":"desktop","messages":1,"stored_files":1}`)
		return 0, nil
	case "search":
		if len(args) != 12 || !slices.Equal(args[4:], []string{
			"--query", searchQuery, "--from", args[7], "--to", args[7], "--timezone", searchZone,
		}) || (args[7] != "1969-12-31" && args[7] != "1970-01-01") {
			return 3, fmt.Errorf("unexpected search arguments: %q", args)
		}
		if _, err := os.Stat(db); err != nil {
			return 3, err
		}
		if args[7] == "1970-01-01" && mode != "ignores dates" {
			fmt.Fprintln(os.Stdout, `{"matches":[]}`)
			return 0, nil
		}
		message := 2
		if mode == "wrong match" {
			message = 3
		}
		fmt.Fprintf(os.Stdout, `{"matches":[{"channel_id":725,"message_id":%d,"extractable":true}]}`, message)
		return 0, nil
	case "index-pdf":
		if len(args) != 4 {
			return 3, fmt.Errorf("unexpected index-pdf arguments: %q", args)
		}
		payload, err := os.ReadFile(db)
		if err != nil || !bytes.HasPrefix(payload, []byte("%PDF-")) {
			return 3, fmt.Errorf("missing PDF header in fixture: %v", err)
		}
		if mode == "wrong Poppler error" {
			return 1, errors.New("unrelated indexing error")
		}
		return 1, errors.New(popplerRequired)
	case "extract":
		if !slices.Equal(args[4:], []string{"--channel", "725", "--message", "2"}) {
			return 3, fmt.Errorf("unexpected extract arguments: %q", args)
		}
		if _, err := os.Stat(filepath.Join(work, exportDir, attachmentName)); !errors.Is(err, os.ErrNotExist) {
			return 3, errors.New("source attachment is still accessible")
		}
		payload, err := os.ReadFile(db)
		if err != nil {
			return 3, err
		}
		if mode == "wrong bytes" {
			payload[0] ^= 0xff
		}
		_, err = os.Stdout.Write(payload)
		return 0, err
	}
	return 3, fmt.Errorf("unexpected arguments: %q", args)
}
