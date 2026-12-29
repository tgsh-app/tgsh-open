//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !windows

package assignment

import (
	"context"
	"errors"
)

var ErrCompetitor = errors.New("assignment blocked by competitor")

// WithExclusive refuses execution on platforms without the locking protocol.
func WithExclusive(context.Context, string, func() error) error {
	return errors.New("assignment locking is unsupported on this platform")
}
