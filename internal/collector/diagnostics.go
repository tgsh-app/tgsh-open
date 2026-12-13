package collector

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/gotd/td/tgerr"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
)

// FailureStage supplies a fixed fallback when an error has no known category.
type FailureStage uint8

const (
	ArgumentsFailure FailureStage = iota
	ProfileFailure
	StartupFailure
	IdentityFailure
	ReadFailure
	ConnectionFailure
	StorageFailure
	OutputFailure
	ClockFailure
)

type collectionFailure struct {
	category string
	action   string
	wait     *int64
}

func (e *collectionFailure) Error() string {
	if e.wait != nil {
		return fmt.Sprintf("%s: retry_after_seconds=%d; %s", e.category, *e.wait, e.action)
	}
	return e.category + ": " + e.action
}

// SafeError discards untrusted error text and retains only an allowlisted
// category, retry delay and action. The original error is never exposed by Unwrap.
func SafeError(err error, stage FailureStage) error {
	if err == nil {
		return nil
	}
	var safe *collectionFailure
	if errors.As(err, &safe) {
		return safe
	}
	if wait, ok := floodWait(err); ok {
		return &collectionFailure{"flood_wait", "Wait at least retry_after_seconds before collecting again.", &wait}
	}
	switch {
	case errors.Is(err, gotdconfig.ErrOwnerMismatch):
		return &collectionFailure{category: "owner_mismatch", action: "Check the selected session, profile binding and --expect-owner before collecting again."}
	case errors.Is(err, context.DeadlineExceeded):
		return &collectionFailure{category: "timeout", action: "Check connectivity and proxy settings; increase --timeout if needed."}
	case errors.Is(err, context.Canceled):
		return &collectionFailure{category: "interrupted", action: "Collect again when ready."}
	case tgerr.Is(err, "SESSION_REVOKED", "SESSION_EXPIRED", "AUTH_KEY_UNREGISTERED", "AUTH_KEY_INVALID", "AUTH_KEY_DUPLICATED"):
		return &collectionFailure{category: "session_revoked", action: "Choose an authorized user session or sign in again."}
	}
	var network net.Error
	if errors.As(err, &network) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		// Local file/output errors retain the action for their operation.
		if stage == IdentityFailure || stage == ReadFailure || stage == ConnectionFailure {
			stage = ConnectionFailure
		}
	}
	e := &collectionFailure{}
	switch stage {
	case ArgumentsFailure:
		e.category, e.action = "invalid_arguments", "Check flags with tgsh-open collect --help or tgsh-open folders collect --help; --expect-owner must be a positive decimal inventory ID."
	case ProfileFailure:
		e.category, e.action = "profile_failed", "Check --session-profile and local profile settings, or select --account and --config explicitly."
	case StartupFailure:
		e.category, e.action = "startup_failed", "Run tgsh-open doctor with the same --account, --config and proxy settings; check configuration and session access."
	case IdentityFailure:
		e.category, e.action = "identity_failed", "Check the selected user session with tgsh-open account connect --online before collecting again."
	case ReadFailure:
		e.category, e.action = "read_failed", "Check session access and connectivity before collecting again."
	case StorageFailure:
		e.category, e.action = "storage_failed", "Check --db, --profile, database version and local file permissions."
	case OutputFailure:
		e.category, e.action = "output_failed", "Check the output destination and available space before collecting again."
	case ClockFailure:
		e.category, e.action = "clock_changed", "Correct the system clock before collecting again."
	default:
		e.category, e.action = "connection_failed", "Check network and proxy connectivity before collecting again."
	}
	return e
}

func writeFolderDiagnostic(out io.Writer, name string, result folderResult) {
	fmt.Fprintf(out, "%s: partial/%s (%s rows); collect again for a complete observation.\n", name, result.folder.Reason, result.folder.Count)
	if result.err != nil {
		fmt.Fprintf(out, "%s: %s\n", name, SafeError(result.err, ReadFailure))
	}
}

// Use the longest delay if pinned and ordinary reads both report FloodWait.
func floodWait(err error) (int64, bool) {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var longest int64
		found := false
		for _, child := range joined.Unwrap() {
			if wait, ok := floodWait(child); ok {
				if wait > longest {
					longest = wait
				}
				found = true
			}
		}
		return longest, found
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok {
		return floodWait(wrapped.Unwrap())
	}
	if wait, ok := tgerr.AsFloodWait(err); ok && wait >= 0 {
		return int64(wait / time.Second), true
	}
	return 0, false
}
