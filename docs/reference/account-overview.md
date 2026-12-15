# Offline account overview

**English** · [Русский](account-overview.ru.md)

This page describes the default v1 overview and summaries. Explicit `--output full --format-version 2` exports the full v1 in `base` plus C1 evidence; see [offline folder evidence](folder-evidence.md) for selection, schema validation and limitations.

`db overview` reads one saved owner's dialog inventory and custom folders from an existing SQLite file. It uses one read-only transaction, without a session, Telegram connection, external executable, migration or database changes. Existing `db show`, [inventory-at](inventory-at.md), comparison, import and folder commands keep their behavior.

## Commands

All labels, IDs and times below are fictional. Use an existing local database and its profile label.

```sh
tgsh-open db overview --db inventory.sqlite --profile demo
tgsh-open db overview --db inventory.sqlite --profile demo --output count
tgsh-open db overview --db inventory.sqlite --profile demo --output compact --folder 2 --limit 5
tgsh-open db overview --db inventory.sqlite --profile demo --output compact --peer-type user --peer-id 800 --limit 1
tgsh-open db overview --db inventory.sqlite --profile demo --output compact --problem unknown-folders --limit 5
tgsh-open db overview --db inventory.sqlite --profile demo --as-of 2026-01-01T12:00:00Z --output full > overview.json
```

The final command directly produces the entire [account-overview v1 reconciliation file](../contracts/account-overview-v1/README.md). Check exit 0 before using the redirected file. A shell can create an empty destination even when a command fails. There is no manual assembly or pagination of this export.

## Selection and completeness

`--db FILE` and `--profile LABEL` are required. The label selects exactly one stored owner, never a session or another owner's records. `--as-of TIME` is an inclusive cutoff in RFC 3339 UTC ending in `Z`. Offsets, repeated or empty cutoffs, and a cutoff later than generation time fail. Without it, `as_of` equals `generated_at`. Fractional seconds are compared at full precision.

The inventory uses `ReadInventoryAtTx` semantics: select the latest complete observation within the cutoff, otherwise the latest attempt. `last_attempt` still exposes a newer failed attempt, and `last_complete` is null if none exists. The folder block independently selects the latest snapshot at or before the cutoff, including a partial snapshot. It uses that snapshot's actual `observed_at` and its own nullable dialog `scan`. A dialog traversal and a separate folder collection can have different times. Their sets describe those observations, not simultaneous live Telegram state.

- An unavailable block is null. A profile containing only folders succeeds with `inventory=null`; an inventory without a saved folder snapshot succeeds with `folders=null`. If neither block is available, exit 1 and no document.
- `dialogs=null` means historical keys were not retained. Counts and absence based on those keys remain unknown. A complete empty array confirms an empty set; a partial empty array does not.
- A partial inventory is an available subset. Missing keys remain unknown. A key seen in both main and archive is emitted once with both placements, and counted once in the unique total. It contributes once to each placement count.
- `kind=null` means no subtype evidence tied to the selected inventory observation. `kind="unknown"` means explicitly recorded unknown. Folder members or newer observations never supply a missing inventory kind or placement.
- Folder selection uses positive numeric IDs. Duplicate titles are harmless. Every occurrence of a duplicate ID, unsupported folder or invalid folder record contributes to `unmapped_count`; no replacement ID is invented. Selecting an unavailable or ambiguous ID fails.
- Rules and retained members come from one folder snapshot. Known exclusions win over pinned, explicit inclusion and category evidence. Unresolved explicit keys stay separate from observed members. Unsupported rule references retain a reason without invented keys. Partial folders preserve their proven subset.

Schemas 2, 3, 4 and 5 are read without writing. Schema 2 has no custom folders; schemas 3/4 retain only one folder snapshot. Older inventory observations can lack historical keys. The reader does not reconstruct missing history or reevaluate category rules using current inventory attributes. Visibility does not establish current membership, rights or ownership.

## Presentations and filters

| Option | Meaning |
| --- | --- |
| `--output text` | Default short English summary with observation metadata, counts and bounded dialog/folder detail. It shows how to select a key or folder. |
| `--output count` | Summary JSON without detail rows. Rejects `--limit`. |
| `--output compact` | Summary JSON with bounded detail rows, without titles or usernames. |
| `--output full` | Entire unfiltered account-overview v1 object with `truncated=false`. Rejects all filters and any explicit `--limit`, including zero. |
| `--limit N` | Bounds dialog rows and folder rows independently, default 20, range 0..1000. Zero omits both collections. Applies to text/compact only. |
| `--kind KIND` | `dm`, `bot`, `group`, `broadcast`, `supergroup`, `unknown` or `unavailable` (null evidence). |
| `--folder ID` | Selects that folder's observed members and unresolved explicit keys. Never selects by title. |
| `--placement VALUE` | `main`, `archive`, `conflict` (both), or `unknown` (no inventory placement evidence). |
| `--peer-type TYPE --peer-id ID` | Exact typed key: `user`, `chat` or `channel` and a positive decimal string ID. Both flags are required together. |
| `--problem VALUE` | `unknown-kind`, `placement-conflict`, `folder-partial`, `unresolved`, `outside-folders`, `outside-explicit`, `unknown-folders` or `unknown-explicit`. |

Filters combine with AND and affect dialog detail and `matched`, not whole-observation counters. `--folder` also selects the folder counter row. Other filters leave the folder counter list unchanged. `folder-partial` selects observed members of partial folders; `unresolved` selects known unresolved keys. A zero match count makes no claim about missing keys outside the retained evidence. `--at` and `--snippet-chars` are not overview options. Use `db show --at` for an exact inventory-only selection.

## Summary JSON

Summary presentations have their own `format="account-overview-summary"`, `version=1`; they are not reconciliation files, even when no rows are omitted. `owner_user_id`, `as_of`, `generated_at`, `inventory` metadata and `folders` metadata declare the observation scope. `filters` records the detail selection and effective limit. `scope` describes the count and detail domains.

Counters always cover the selected observations before filters:

- `inventory_unique`, `main`, `archive`, `placement_conflicts`, `kinds` and `kind_unavailable` cover retained selected inventory keys. `kinds.unknown` and `kind_unavailable` distinguish explicit unknown from absent subtype evidence. These fields are null when keys are unavailable, rather than zero.
- `folder_unique` is the union of observed folder member keys. `overlapping` counts keys in more than one folder. A member of three folders contributes one to each of these counters. Both are null without a folder block.
- `observed_unique` is the union of observed inventory keys and folder members, excluding unresolved-only references. Folder membership totals can differ from inventory totals because their observations have different times.
- `outside_folders`, `unknown_folders`, `outside_explicit` and `unknown_explicit` cover retained **inventory keys only**. They are null when inventory keys are unavailable. With an unavailable folder block, all retained inventory keys are unclassifiable.

For `outside_folders`, observed membership proves inclusion. An unobserved member is outside only when the folder block is complete. A partial or unmapped folder keeps that key in `unknown_folders`, even if other folders are known. This conservative classification never puts uncertainty into the outside count.

`outside_explicit` concerns pinned/include **definitions after known exclusions**, not category membership. Valid explicit references prove inclusion independently of whether a member was observed. A missing explicit reference proves outside only when no unmapped records or unsupported rule peers could hide an inclusion or exclusion. Otherwise use `unknown_explicit`. A partial member scan alone does not invalidate identifiable definitions. Category members can be outside explicit inclusions.

`details` contains unique typed keys from inventory, observed folder members and unresolved references. `inventory` is `observed`, `absent` (a complete available selected inventory lacks this key), or `unknown`. `lists` and `kind` always belong to the selected inventory. `folder_ids` and `unresolved_folder_ids` keep observed membership and unresolved references separate. `outside_folders` and `outside_explicit` are `yes`, `no` or `unknown`; for keys outside the inventory domain they remain unknown. `problems` lists applicable detail groups.

`matched` is the number of unique keys after filters; `returned` is the number actually emitted. `folder_matched` and the length of `folder_counts` give the corresponding folder totals. `truncated` is true if either detail collection omits rows. Count mode therefore reports truncation whenever detail exists. Counts and metadata remain complete for their declared scope. The full reconciliation file rejects presentation options and never includes these extra counters.

## Fictional checks

Three inventory keys, one present in folders 2, 3 and 4: `inventory_unique=3`, `folder_unique=1`, `overlapping=1`. With complete folders the other two keys are outside. With a partial folder block they are unclassifiable, so `outside_folders=0`, `unknown_folders=2`. A complete empty folder snapshot places all three inventory keys outside; a missing folder block leaves all three unknown.

A complete inventory at 09:00 and failed attempt at 10:00 select the 09:00 keys while exposing the failure in `last_attempt`. A folder snapshot at 09:30 is selected independently. A profile with only a complete empty folder snapshot has no inventory counts and zero folder members. A second owner's exclusive keys never appear in the first owner's output.

Go coverage is in `internal/inventorydb/overview_test.go` and `cmd/tgsh-open/db_overview_test.go`, including validation against the unchanged local JSON Schema, legacy reads, byte preservation, selection precision, overlap, ambiguity, filters and full-export option rejection. Suggested checks: `go test ./internal/inventorydb` and `go test ./cmd/tgsh-open`.
