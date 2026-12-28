//go:build linux

package assignment

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"testing"
)

func TestExclusiveStoppedProcess(t *testing.T) {
	if dir := os.Getenv("ASSIGNMENT_LOCK_TEST_DIR"); dir != "" {
		err := WithExclusive(t.Context(), dir, func() error {
			fmt.Println("locked")
			_, err := bufio.NewReader(os.Stdin).ReadByte()
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestExclusiveStoppedProcess$")
	cmd.Env = append(os.Environ(), "ASSIGNMENT_LOCK_TEST_DIR="+dir)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "locked\n" {
		t.Fatalf("child: %q %v", line, err)
	}
	if err = cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	if err = WithExclusive(t.Context(), dir, func() error { t.Fatal("competitor executed"); return nil }); !errors.Is(err, ErrCompetitor) {
		t.Fatalf("stopped holder: %v", err)
	}
	if err = cmd.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	if _, err = input.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err = cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if err = WithExclusive(t.Context(), dir, func() error { return nil }); err != nil {
		t.Fatalf("after exit: %v", err)
	}
}
