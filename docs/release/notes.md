# Next release notes

**English** · [Русский](notes.ru.md) · [Package guide](README.md) · [Release runbook](runbook.md)

These notes describe the next, unreleased version. The historical release
`rc.2` and everything published with it stay unchanged; do not edit them from
this file.

## Saved archive assignment on Windows

`assignment continue` and `assignment cancel` now run on Windows under a real
exclusive lock of the assignment directory on a local NTFS volume, beside the
existing Unix protocol. The public contract is unchanged: `ErrCompetitor`,
`WithExclusive` and the `continue`/`cancel` behavior keep their meaning, and
Unix and other platforms are untouched.

- The lock is held from the entry check through update, reconciliation and the
  final state write. A second executor receives `assignment blocked by
  competitor` and changes no record, directory or progress.
- On Unix the lock is still a kernel lock on the assignment directory itself.
  On Windows the same protocol keeps opening that directory for its record
  reads and replaces, so the lock is an exclusive mandatory NTFS byte-range
  lock on a private `.assignment-lock` file inside the directory, held beside
  an open handle of the directory. A holder that crashes or is killed releases
  the lock with its process, and the next executor continues from the saved
  record.
- Confirmed progress survives FloodWait, interruptions, retries and
  cancellation; unsaved work is never reported as done. A legacy `claim.json`
  is never taken over, even with an expired heartbeat.
- Path substitution cannot bypass the lock. While the lock is held the
  assignment directory cannot be renamed, replaced or removed, and a renamed,
  replaced or copied directory is refused with `assignment directory changed
  while locking`. The lock file records the identity of the directory it
  belongs to on first use, and no write reaches a substituted path.

## Private plan records on Windows

`internal/planfile` privacy checks are now per platform. Go's Windows mode bits
cannot describe NTFS ACL protection, so Windows reachability is the DACL of the
opened object: the plan directory is created with a protected DACL for the
current user and both the directory and its records must grant access to that
user alone. Unix and other platforms keep the mode bit checks unchanged.
Directory flushes after a record publication use a writable handle on Windows,
where the directory handle of `os.Root` cannot be flushed. When that retry
handle cannot be opened, `SyncDir` now reports the real `CreateFile` error
instead of swallowing it: only the same two volume limitations the first flush
reported stay tolerated, and every other failure, including a lost or renamed
directory, is returned to the caller.

## Windows tests and CI

Six named offline tests in `internal/assignment/lock_windows_test.go` cover two
real processes and competition, crash, release and repeat, path replacement,
context cancellation and progress retention, legacy claims and the Unix
protocol semantics: `TestWindowsExclusiveTwoProcesses`,
`TestWindowsExclusiveCrashRelease`, `TestWindowsExclusivePathReplacement`,
`TestWindowsExclusiveContextCancel`, `TestWindowsExclusiveLegacyClaim`,
`TestWindowsExclusiveUnixParity`. The same names are in the fixed dictionary of
`scripts/ci/windows-native.ps1` with its actual-execution check, and its
existing output protection and checks are preserved. The Windows-required set
also includes four named `internal/planfile` tests that pin the Windows DACL
contract and the `SyncDir` error behavior: `TestMkdirPrivateOwnerAndInheritance`
and `TestMkdirPrivateRefusesOtherUsers` confirm the owner and inherited ACEs of
the private directory and its records and refuse a shared DACL;
`TestSyncDirToleratesVolumeLimits` keeps the tolerated volume limitations and
`TestSyncDirReportsRealCreateFileFailure` is the negative case that failed
before the `SyncDir` fix.

## Known limitations

A build for Windows is a compilation result, not a native check. The native
Windows run of the named tests is claimed separately by the release operator on
the target OS. A copied assignment directory taken before its first run carries
no recorded identity yet and is indistinguishable from a new directory; after
the first run it is refused as described above.

## Documentation

CLI help, the protocol description in `internal/assignment/README.md`, the
command reference and both READMEs describe the same locking behavior in
Russian and English. Target test command:

```sh
go test ./internal/assignment ./cmd/tgsh-open ./internal/planfile -count=1
```
