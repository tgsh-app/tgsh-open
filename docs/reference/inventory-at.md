# Inventory at a time

**English** · [Русский](inventory-at.ru.md)

`db show --as-of` reads one owner's saved dialog inventory at an inclusive UTC cutoff. `--at` selects an exact saved attempt. Reads are offline and use one SQLite read transaction, without migration or changes to the database. Existing `db show` without these flags, `db diff`, and `db compare --summary` retain their behavior.

## Commands

```sh
tgsh-open db snapshots --db inventory.sqlite --profile demo
tgsh-open db show --db inventory.sqlite --profile demo --as-of 2026-01-01T10:00:10Z
tgsh-open db show --db inventory.sqlite --profile demo --at 2026-01-01T10:00:10Z
tgsh-open db show --db inventory.sqlite --profile demo --as-of 2026-01-01T12:00:00Z --at 2026-01-01T10:00:10Z
```

All examples are fictional. Use `finished_at` values from `db snapshots` for exact selections. Times must be RFC 3339 UTC ending in `Z`. Offsets, including `+00:00`, are rejected. Fractional seconds are compared at their full stored precision; equivalent instants such as `.1Z` and `.100Z` identify the same observation.

- `--as-of TIME`: only observations finished at or before `TIME` qualify. Select the latest complete observation, or the latest attempt if no complete observation exists within the cutoff.
- `--at TIME`: select that exact finish instant, without fallback. With no `--as-of`, the cutoff is `generated_at`.
- Both flags: select the exact attempt within the explicit cutoff. `last_attempt` and `last_complete` still refer to the cutoff, even when the exact selection is older.
- A cutoff after `generated_at`, an exact time after the cutoff, repeated selection flags, and an unavailable exact instant are errors. No output document is produced.
- These flags cannot be combined with `--output`, `--limit`, or `--snippet-chars`. The inventory projection contains the entire retained set.

Without either selection flag, the established current `db show` output remains available, including its existing optional attribute carry-forward behavior.

## Output and uncertainty

The output follows the [account-overview v1](../contracts/account-overview-v1/README.md) envelope with `format="account-overview"`, `version=1`, `source="gotd"`, the verified `owner_user_id`, the actual cutoff and generation time, and `truncated=false`. It contains the `inventory` block and `folders=null`. This is an inventory projection, not a full custom-folder overview.

`selected`, `last_attempt`, and nullable `last_complete` contain observation times, completeness and main/archive scan statuses. A complete scan has `reason=null`. Metadata for the same observation is identical in each pointer. A newer failed attempt remains visible even when the selected complete set is older.

Each dialog has only `key`, `lists`, and nullable `kind`. A key is the typed pair `(peer_type, peer_id)`, scoped by the envelope's owner. Decimal IDs remain strings. Titles, usernames, profile labels, roles, optional permission flags, messages and local paths are not part of this projection.

| State | Meaning |
|---|---|
| `dialogs=null` | Historical keys were not retained. Size, presence and absence are unknown, even when the selected summary is complete. Today's list cannot supply the missing keys. |
| `dialogs=[]`, selected complete | A confirmed empty inventory for that observation. |
| Available dialogs, selected partial | Only the observed subset. Missing keys remain unknown, including when the subset is empty. Check each list's scan status. |
| `kind=null` | No retained subtype evidence tied to the selected observation. |
| `kind="unknown"` | That observation explicitly recorded an unknown subtype. |

Only complete imports publish dialog attributes. The reader can use `kind` from a stored row whose observation key exactly matches the selected complete observation; publishing replaces this required field. Such a row may survive for a peer absent from later complete observations. A newer row cannot fill an older kind. Historical membership and partial attempts may therefore have `kind=null`. Optional fields in the current view can be carried from earlier observations without provenance; they are omitted rather than presented as confirmed at the selected time. The projection makes no claim about current membership, role or access.

A key seen in both main and archive during a partial move is emitted once with `lists=["main","archive"]`. The saved summary records the conflict separately; the projection represents it as `reason="inconsistent"` on the partial archive scan, or on the partial main scan when archive is complete. This replaces that scan's original partial reason in the projection. No placement is arbitrarily chosen, and the key is counted once. Rows attributed to `not_started`, mismatched owners, invalid metadata and inconsistent retained membership are rejected.

If no complete observation exists within the cutoff, the command succeeds with the available selected attempt and prints an English warning to stderr. Unavailable historical keys also produce a warning. A selected partial attempt remains identifiable through `complete=false`. Before the first qualifying observation there is **no data**: exit 1, no overview JSON. Unknown profiles and missing exact observations also fail. An empty complete inventory succeeds with exit 0.

## Fictional timeline

Assume two complete observations with a failed attempt between them:

| Finished at (UTC) | Retained observation |
|---|---|
| `2026-01-01T09:00:10Z` | Complete: channel `41` in main; user `52` in archive. |
| `2026-01-01T10:00:10Z` | Partial: main observed channel `41`; archive read failed. |
| `2026-01-01T11:00:10Z` | Complete: channel `41` in archive; user `63` in main. |

A cutoff at 09:00:10 selects the first complete set and its attempt. At 10:00:10 it still selects that set, with the failed attempt in `last_attempt`. At 11:00:10 it selects the new complete set. An exact `--at 2026-01-01T10:00:10Z` selects only the intermediate attempt's retained channel; missing users are unknown. A cutoff before 09:00:10 fails with no data. If only the partial observation existed, it would be selected with a warning and `last_complete=null`.

## Storage compatibility and reuse

Schemas 2, 3 and 4 are read without migration. Schema 4 retains per-observation typed keys and placements. Older schemas can supply keys for the globally latest complete inventory only; an older complete observation or a partial attempt may have only a summary. Selection at an earlier cutoff does not turn today's keys into historical evidence. No reconstruction from summary counts or `known_dialogs` is attempted for unavailable membership.

`internal/inventorydb.InventoryAt` opens the local database read-only. `ReadInventoryAtTx` accepts a caller-owned SQLite read transaction, selector and shared generation time so a later overview can read other blocks in that same transaction. It performs only SELECTs and does not commit or roll back the caller's transaction. `ErrNoInventoryAt` distinguishes a cutoff without observations from an available empty set. This reader does not call a two-sided comparison to obtain one inventory.
