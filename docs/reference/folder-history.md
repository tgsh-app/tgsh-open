# Custom folder snapshot history

**English** · [Русский](folder-history.ru.md)

`folders snapshots` and `folders show` read the local inventory database offline. They do not connect to Telegram, resolve session profiles, migrate the schema or change saved data. Examples below use fictional labels and identifiers with an already built binary.

```sh
tgsh-open folders snapshots --db inventory.sqlite --profile example
tgsh-open folders show --db inventory.sqlite --profile example
tgsh-open folders show --db inventory.sqlite --profile example --at 2026-12-01T10:00:00.000000123Z
```

Without `--at`, `show` returns the latest accepted snapshot, **including a partial snapshot**. Its JSON remains the existing `profile`, `owner_user_id`, `observed_at`, `complete`, optional `dialog_scan`, and `folders` object. Successful reads return exit 0 even for a partial snapshot; invalid arguments, unknown profiles and unavailable observations return exit 1 without a JSON result.

`--at` selects an exact saved observation instant. Use an `observed_at` from `snapshots`. RFC 3339 timestamps accept fractional seconds up to nanosecond precision and equivalent timezone offsets. A missing instant fails without choosing an earlier, later or complete snapshot. The zero time is invalid. Folder history is independent of dialog inventory observation times.

## Available observations

The list contains only accepted observations, in ascending acceptance order, scoped to one bound owner:

```json
{
  "profile": "example",
  "owner_user_id": "101",
  "snapshots": [
    {
      "observed_at": "2026-12-01T10:00:00.000000123Z",
      "order": 1,
      "complete": true,
      "rules_version": null
    },
    {
      "observed_at": "2026-12-01T10:05:00Z",
      "order": 2,
      "complete": false,
      "rules_version": "folder-rules-v1"
    }
  ]
}
```

`order` starts at 1 per profile and advances once per accepted new observation. Rejected saves and identical replays consume no order number. `rules_version` identifies the evaluation semantics recorded for newly saved observations. `folder-rules-v1` denotes the existing folder evaluator; it is not a Telegram API version or a per-folder revision counter. A migrated legacy observation has `null`: no evaluator version was recorded at the time. Replaying it does not fill that unknown value. Each snapshot independently retains its actual folder rule definitions.

An existing profile with no folder observation returns `snapshots: []`. `folders show` then fails. An unknown profile fails rather than returning an empty list. A verified, complete observation with `folders: []` is evidence that no custom folders were observed. A failed collection with no observation creates neither a snapshot nor a profile binding; older observations remain available. A partial empty result is not proof of an empty account.

The profile binding supplies `owner_user_id`. Different owners have separate histories even at the same timestamp; folder IDs and typed peer IDs must be interpreted within the owner. The existing checks reject a changed owner for a bound profile and a second label for the same owner. Neither profile labels nor equal numeric peer IDs imply equal identities across owners or peer types.

## What is retained

Each accepted observation stores its original JSON, with its own completeness, scan statuses and reasons, folder array order, rule flags, pinned/include/exclude lists and their order, and observed members with their evidence and available attributes. Reading does not evaluate rules again, borrow current attributes, combine observations, fill unknown booleans or replace a partial member set with an older complete set. Changes to a caller's in-memory snapshot after saving cannot rewrite history.

The save rules remain the existing rules:

| Incoming observation relative to the latest one | Result |
| --- | --- |
| Newer time | Append one snapshot, including a partial result. |
| Same time and identical serialized result | Successful replay; no extra row. |
| Same time and different serialized result | Conflict; no changes. |
| Older time, even if it matches a retained historical snapshot | Refusal; no changes. |

`folders collect` still returns exit 0 for a complete accepted observation and 2 for a partial one. Collection errors return 1; an error without a usable observation is never converted into an empty snapshot. No retention limit or pruning is introduced, so the file grows with accepted observations.

For offline consumers, `inventorydb.ShowCompleteFoldersBefore` separately finds the latest complete folder snapshot **strictly before** a supplied time. A zero cutoff requests the latest complete snapshot across history. It returns an error when none is retained. `ShowFoldersAt` reads exactly one timestamp; `ShowFolders` retains the ordinary latest-result behavior. These helpers do not change the default CLI selection. A previous full result can provide historical context but cannot fill unknown membership in the latest partial result.

This command does not produce the proposed [account overview v1](../contracts/account-overview-v1/README.md), analyze changes in composition or implement a diff. The stored arrays preserve the evidence a future reader needs without fabricating past observations.

## Schema compatibility and recovery

| Inventory schema | Offline reads | First successful normal write |
| --- | --- | --- |
| 2 | Bound owners remain readable; no folder snapshots exist. | Upgrade dialog membership as before, then create folder history. No folder past is invented. |
| 3 | Expose the one retained folder snapshot, if present. | Upgrade dialog membership as before, then copy that folder snapshot once. |
| 4 | Expose the one retained folder snapshot, if present; use existing dialog membership. | Copy that folder snapshot once; retain dialog membership. |
| 5 | Read retained history, latest snapshots and exact observations. | Append to history; do not write the old folder table. |

New databases use schema 5. Migration is part of the same transaction as the requested write, whether `folders collect` saves an observation or `db import` imports/replays a valid inventory. A failed write rolls back both the migration and its data changes, including any new owner binding. A later valid retry can migrate normally. With no saved dialogs, a folder-only profile still works; folder collection does not synthesize a dialog inventory.

Only the single legacy folder row can be copied. Its timestamp and JSON remain unchanged, its order is 1, and its evaluator version remains unknown. Completeness is copied, not upgraded. Missing observations before it cannot be recovered. The old folder table is removed during migration; subsequent writes use history exclusively. Existing `db show`/comparison behavior and the latest snapshot consumed by `archive update-folder --plan` are preserved. `folders edit` has no inventory database input: its normal preview still observes current rules through its existing session workflow, not historical rules.

A binary supporting only schemas 2–4 refuses schema 5 for both reading and writing. It cannot safely share the migrated file. No reverse migration is supplied.

Before the first write with the new binary, stop writers and keep a private backup made with SQLite's backup facility, or copy a fully closed, clean database with its permissions preserved. Do not copy an active database or discard recovery journals. For a closed clean file, for example:

```sh
cp -p inventory.sqlite inventory.before-history.sqlite
# A normal offline import can perform the upgrade:
tgsh-open db import --db inventory.sqlite --profile example inventory-example.json
```

To return to the previous binary, stop writers, keep the migrated file separately, and restore the **pre-upgrade** backup to a separate path:

```sh
cp -p inventory.before-history.sqlite inventory-restored.sqlite
tgsh-open folders show --db inventory-restored.sqlite --profile example
```

Use the older binary with the restored path. Observations accepted after that backup remain only in the migrated file; they do not appear in the restored copy. Do not merely lower `PRAGMA user_version` or recreate a writable legacy table.

## Offline regression checks

The Go tests cover versions 2/3/4 with and without folder observations, full/partial snapshots, missing dialogs, byte-preserving reads, exact selection, owners, replay/conflict/stale saves, migration rollback, insertion failure and retry. CLI tests use synthetic collection callbacks and local files for `db import`, history reads and `archive update-folder --plan`. Existing folder edit tests use synthetic RPCs for normal preview/confirmation; folder edit is independent of this database migration.

Recommended checks in the test environment: `go test ./internal/inventorydb ./cmd/tgsh-open`, then the existing folder consumer and edit tests in `./internal/archivefetch` and `./internal/collector`. No live Telegram session is needed for these regressions.
