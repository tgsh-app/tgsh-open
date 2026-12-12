package main

import (
	"io"
	"path/filepath"
	"strings"
	"testing"
)

func TestCollectExpectOwner(t *testing.T) {
	args := []string{"collect", "--account", "default", "--config", filepath.Join(t.TempDir(), "missing.yaml")}
	for _, ownerArgs := range [][]string{{"--expect-owner="}, {"--expect-owner", ""}} {
		code, err := run(t.Context(), append(args, ownerArgs...), io.Discard, io.Discard)
		if code != 1 || err == nil || !strings.Contains(err.Error(), "--expect-owner must be a positive decimal inventory ID") {
			t.Errorf("collect with %q returned (%d, %v), want an invalid owner error", ownerArgs, code, err)
		}
	}
	code, err := run(t.Context(), args, io.Discard, io.Discard)
	if code != 1 || err == nil || !strings.HasPrefix(err.Error(), "startup_failed:") {
		t.Errorf("collect without --expect-owner returned (%d, %v), want a missing config error", code, err)
	}
}
