# tgsh-open v0.1.0-rc.3

**English** · [Русский](notes.ru.md) · [Package guide](README.md)

## Resume or cancel a saved assignment on Windows

Windows users can now run `assignment continue` and `assignment cancel`. Use a
private directory on a local NTFS volume. Keep the directory in place and keep
its `.assignment-lock` file. No change is required on Linux or macOS.

- Only one process can update an assignment. A competing command reports
  `assignment blocked by competitor` and leaves progress unchanged.
- Windows releases the lock when the process exits, including after a crash.
  Use `assignment inspect` to check the saved state, then repeat the command
  with the same account, channel, dates and options. Confirmed work is preserved.
- Windows checks the owner and access list of the directory and its records.
  A lock file with multiple hard links is refused. After first use the lock
  file records the directory ID, so a copy retaining that file in a different
  directory cannot take over the assignment.
- A legacy `claim.json` still blocks execution even if its heartbeat is stale.
  Do not remove it to force a takeover.

## Platforms and scope

Packages target Linux x64, Windows x64, and macOS on Intel and Apple silicon.
This change covers local locking and recovery. The assignment tests use
synthetic data and simulated interruptions, including FloodWait. They do not
establish live Telegram connectivity. The earlier rc.2 packages are unchanged.
