# Saved archive assignment diagnosis

`Diagnose` reads `assignment.json` from a private `planfile` directory and
checks it against an independently verified current session and one read-only
`archivedb.PlanHistory` snapshot. It returns the saved goal, state, session,
completed and remaining windows, the archive plan, and a status and reason.
The caller must protect this private output. No Telegram account or network is
used by diagnosis.

The versioned `Record` is the format shared with the continuation executor.
`Goal.Types`, `Goal.Files`, `Completed`, and `Remaining` must be present even
when empty. `Digests` binds the goal parameters and ordered file list to the
session. Owner and peer are positive channel IDs; account and build are exact
values. The caller supplies those values independently, including digests of
its current parameters and files. Windows are half-open UTC seconds, aligned to
local civil-day boundaries, and together partition the entire goal. Completed
windows must be covered by archive evidence. Remaining windows must not overlap
already covered history. File progress is accepted only when each completed civil day's
scoped archive catalog is verified; later days may still be open. Ambiguity is unavailable, not a repair.

An optional private `claim.json` uses `Claim` and binds its heartbeat to the
SHA-256 digest returned by `planfile.Write`/`Create` for the exact assignment
record. A heartbeat less than the caller's positive timeout old is blocked;
one older is stale. Future, malformed, or mismatched claims are unavailable.
`running` coverage is never a claim. Use a trustworthy shared clock and a
consistent timeout between executors.

A diagnostic result is only a snapshot, never permission to execute: a claim,
record, session, or archive can change immediately after the read. The executor
must acquire an exclusive claim, fence stale claim holders, revalidate all inputs
under its concurrency protocol, and maintain heartbeats before performing work.
In particular, stale detection alone cannot stop a paused former holder from
resuming. The executor uses a directory lock held through continuation and cancellation;
it refuses all legacy claims, including stale ones, rather than taking them over.
The lock is taken before any entry check and released only after update,
reconciliation and the final state write, so a second executor is refused with
`ErrCompetitor` without touching the directory, the record or saved progress.
On Unix it is a kernel lock on the assignment directory itself. On Windows the
same protocol keeps opening that directory for its record reads and replaces, so
the lock is an exclusive mandatory NTFS byte-range lock on the private
`.assignment-lock` file inside the directory, held beside an open handle of the
directory on a local NTFS volume: while a holder runs, the directory cannot be
renamed, replaced or removed. The lock file records the identity of the
directory it belongs to on first use. A renamed, replaced or copied assignment
directory, or a path that stops naming the locked directory during execution, is
refused with `assignment directory changed while locking`, so a path substitution
cannot run beside the original or redirect its writes. A holder that crashes or
is stopped loses the lock with its handle and the next executor continues from
the saved record: confirmed progress survives, and unsaved work is never
reported as done.
The operator CLI supplies an independently specified goal and expected identity;
archive update verifies the actual owner and channel before writing.
