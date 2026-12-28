//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package assignment

import (
	"context"
	"errors"
	"os"
	"testing"
)

func TestWithExclusive(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	called := false
	err := WithExclusive(t.Context(), dir, func() error {
		err := WithExclusive(t.Context(), dir, func() error { called = true; return nil })
		if !errors.Is(err, ErrCompetitor) || called {
			t.Fatalf("competitor: called=%v err=%v", called, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := WithExclusive(t.Context(), dir, func() error { called = true; return nil }); err != nil || !called {
		t.Fatalf("released: called=%v err=%v", called, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	called = false
	if err := WithExclusive(ctx, dir, func() error { called = true; return nil }); !errors.Is(err, context.Canceled) || called {
		t.Fatalf("cancelled: called=%v err=%v", called, err)
	}
}
