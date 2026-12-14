# Compare saved folder observations

**English** · [Русский](folder-diff.ru.md)

`folders diff` compares two exact retained folder snapshots of **one profile** offline. It reads both in one read-only transaction, without Telegram, session resolution, collection, migration or changes to database contents. All labels, times and IDs below are fictional; choose actual `observed_at` values from your local history.

```sh
tgsh-open folders snapshots --db inventory.sqlite --profile example
tgsh-open folders diff --db inventory.sqlite --profile example \
  --from 2026-12-01T10:00:00.000000123Z --to 2026-12-02T10:00:00.000000123Z
```

Both `--from` and `--to` are required RFC 3339 instants with at most nine fractional digits. Equivalent timezone offsets select the same instant. No rounding, latest-complete selection, nearest-time match or fallback is performed. Either direction is allowed. Selecting the same instant twice produces no changes in comparable fields, even for a partial snapshot; unavailable evidence stays unavailable.

Folder IDs belong to the verified `owner_user_id` of the selected profile. Names are attributes: renaming folder 2 preserves ID 2. There is no second-profile selector. Different or unknown owners cannot be compared. Peer identity includes its type: `user:7`, `chat:7` and `channel:7` are distinct. Neither ID implies current account membership, ownership of a chat or permissions.

## Reading the JSON

| Field | Meaning |
| --- | --- |
| `profile`, `owner_user_id` | One local label and its verified owner. |
| `from`, `to` | Actual `observed_at`, saved `complete`, own `dialog_scan` or null, `folders_state`, `unmapped_count`, and recorded `rules_version` or null for legacy data. |
| `definitions` | One comparison per unique positive folder ID in either snapshot, ordered by ID. Endpoints contain `state`, zero-based `position`, `kind`, available `title` and `rules`. `changes` contains `field`, `before`, `after`; `unavailable_fields` names fields that cannot be compared. |
| `membership` | A separate comparison per folder ID, in the same order. Endpoints contain `state`, distinct known-key `count` or null, and `reasons`. Key arrays separate `added`, `removed`, `unknown_in_from` and `unknown_in_to`. `rule_links` contains only direct saved rule evidence. |

Comparison rows are present even when unchanged. Count changes from `definitions[].changes` and membership key arrays, not from the number of rows. Changes in status, availability or observation metadata are shown in the endpoints; they are not rule edits. Member titles, usernames, subtype, archive placement and evidence annotations are not membership-key changes.

`folders_state` is `complete`, `partial` or `unavailable`. A null/missing saved folder array is unavailable; a complete `folders: []` confirms that no custom folders were observed. Definition endpoint states are `present`, `not_observed` (absent from a complete usable list), `unknown` (missing from a partial list), or `list_unavailable`. Only `present` ↔ `not_observed` produces an `observation` change. This describes saved visibility, not proof of a Telegram deletion or creation. Incomplete evidence never produces that conclusion.

`position` follows saved custom-folder array order, excluding the default tab. Pinned references compare typed keys **in order**. Include and exclude references compare sets, ignoring order and duplicates. All eight category/exclusion flags compare individually. For a known ordinary or shared folder, an empty title remains a saved value. Unknown filters have null title and rules; their zero-value flags do not become known disabled rules. Unsupported references remain visible in endpoint rules, while the affected reference field is listed as unavailable.

## Composition and evidence limits

A membership endpoint is `complete` only for an available supported folder with complete member evaluation and no known impediment. `count: 0` with `complete` is confirmed empty. `partial` retains its proven subset, even when that subset is empty. `unavailable` with `count: null` means member rows were not retained or the filter is unsupported. Missing folders carry their definition state and an explicit `folder_…` reason. They are never substituted with an empty member array.

For a key saved on only one side, `added` requires a complete composition on the **from** side; `removed` requires one on the **to** side. Otherwise it goes to `unknown_in_from` or `unknown_in_to`. A chat observed after a partial first sample is therefore not called new. A key missing from a partial second sample is not called removed or excluded. Known keys shared by both samples remain comparable. A new or no-longer-observed folder has no comparable composition on the missing side; consult the definition block for the folder transition.

Reasons include saved folder reasons and, when needed, `member_rows_unavailable`, `unsupported_filter`, `unsupported_rule_peer`, `incomplete_dialog_scan`, `invalid_member_key`, or `membership_not_complete`. A dynamic folder needs its own complete main and archive scan to support absence claims. A partial unrelated folder does not invalidate a complete individual folder's composition, but a partial overall folder list prevents folder absence claims. Invalid peer keys are never synthesized; valid keys remain available as a partial subset.

`rule_links` entries contain a typed key and `evidence`. A proven membership addition can link to `new_pinned_reference` or `new_include_reference` only when that reference was added and the saved member evidence matches. A proven removal can link to `new_explicit_exclusion` only when that exclusion was added. These links establish an explicit shared fact between the two blocks; they do not prove a human action or explain every changed input. Other correlations produce no link.

For example, an unchanged `groups: true, exclude_read: true` rule can gain `chat:7` when it becomes unread. Only the composition block changes; `rule_links` stays empty. Read, mention, mute and contact inputs were not retained per chat, so the exact cause cannot be reconstructed. Reordering two pins changes `pinned` even when members are identical. Changing include order alone changes nothing. No facts are borrowed from dialog inventory, another observation, another folder's current state or another owner.

## Unsupported and legacy data

Duplicate positive folder IDs fail explicitly as ambiguous, on either side. Invalid/nonpositive IDs are counted in `unmapped_count` without invented identity. Unsupported positive-ID filters are also counted, retain their ID, kind and position, and expose unavailable title/rules/composition. Unmapped records prevent confirming folder absence. Shared folders support saved explicit rules. Unknown filters and unknown references cannot be treated as empty shared/ordinary folders.

Schema 5 reads retained history. Schemas 3 and 4 retain at most one folder snapshot, readable without migration; a same-instant comparison is possible, but an unavailable second instant fails. Schema 2 has no folder snapshot rows and explains that limitation. A missing observation is an error, a missing folder array is unavailable, missing historical member rows are unavailable, and a retained empty array is available. These states remain distinct. Unknown evaluator versions remain null; the diff does not reevaluate either snapshot.

Exit 0 means the comparison was read, including partial or incomparable evidence. Exit 1 covers invalid arguments, a missing database/profile/exact observation, ambiguous IDs and read/output errors. Selection errors emit no JSON and reads create no database file. Existing `folders show`, `snapshots`, `explain`, `collect`, `edit`, dialog commands and archive planning keep their behavior. The [proposed account overview contract](../contracts/account-overview-v1/README.md), Inventory v1 import and database schema are unchanged.

Recommended offline checks (not required to read a diff):

```sh
go test ./internal/folderinventory ./internal/inventorydb ./cmd/tgsh-open
go test ./internal/archivefetch ./internal/collector
```

The tests use fictional local snapshots and synthetic collectors. See also [saved folder explanations](folder-explain.md) and [folder history](folder-history.md).
