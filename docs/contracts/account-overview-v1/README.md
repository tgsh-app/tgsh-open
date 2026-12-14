# Account overview v1 · draft

**English** · [Русский](README.ru.md)

A local reader can use one file to inspect a single account at a chosen time, including the main list, archive and custom folders. This **output** is available through the [offline account overview](../../reference/account-overview.md): `tgsh-open db overview --db inventory.sqlite --profile demo --output full`. Add `--as-of TIME` for an inclusive UTC cutoff. Full output rejects filters and limits. Existing [Inventory v1 input](../inventory-v1/README.md) and [two-profile comparison](../../reference/inventory-summary.md) remain unchanged.

[JSON Schema](schema.json) checks the structure. Apply the semantic rules below as well. Use only a complete, unfiltered export for reconciliation. Counts, paginated output and filtered views are separate presentations. The file contains private identifiers even without titles. It does not contain messages, names, credentials, invitation links or local paths.

## Reading the file

- One UTF-8 JSON object, unique field names, exact format, version and source. Reject unknown fields, incompatible versions, duplicate keys within a collection and truncated input. A complete file can describe a partial observation.
- `owner_user_id` identifies the verified owner of the saved observations. Use `(owner_user_id, peer_type, peer_id)`. Peer IDs and owner IDs follow Inventory v1, from 1 through 9223372036854775807 as decimal strings without signs or leading zeros. A user and a basic group can have the same digits. A channel can have unknown subtype. Visibility alone does not establish membership, rights or ownership.
- All timestamps are RFC 3339 UTC ending in Z. Compare instants at their full precision. Start ≤ finish ≤ `as_of` ≤ `generated_at`. Only observations finished at or before the cutoff qualify. Each block has its own observation time. No implicit freshness guarantee or live check.
- `inventory` or `folders` can be null when unavailable. At least one must be present. No file if neither is available. An empty complete array is positive evidence of an empty set. Null does not make that claim.

## Dialogs

`last_attempt` is the latest retained observation by finish time within the cutoff. `last_complete` is the latest complete observation within it, or null. Select the latter by default, otherwise the former. An exact selection can pick an older attempt and must never silently fall back. The two latest pointers remain relative to the cutoff. They contain metadata only. Times that identify the same observation must have identical metadata. Newer failures remain visible.

Use the [Inventory v1](../inventory-v1/README.md) placement rules and reason codes. Both lists must be complete with no conflict for a complete observation. A partial list needs a reason. No rows can be attributed to a list marked `not_started`. In a partial move one key may appear in both lists. Emit one entry with two placements and count it once. In that case at least one list must report `inconsistent`.

`dialogs` contains every retained key of the selected observation. A null array means the historical keys are unavailable. A missing key implies absence from that observation only when the observation is complete and the array is available. Otherwise absence is unknown. A null `kind` means no subtype evidence for that observation. The value `unknown` records an explicitly unknown subtype. Do not copy current attributes into a past observation.

## Custom folders

Select the latest retained folder snapshot at or before the cutoff independently of the dialog selection. Report its actual `observed_at`. `scan` describes its own lookup of dialogs, or null when no scan was recorded. Do not fill missing entries from a different snapshot.

- Folder IDs are positive integers scoped to the owner. `position` is the zero-based position among custom folders, excluding the default tab. IDs and positions must each be unique. For a duplicate ID put every ambiguous occurrence in `unmapped_count`. This counter also includes unsupported or invalid folder records. It counts records, not peers. Never synthesize IDs. Known folders can remain useful.
- Include all enabled category and exclusion flags. Preserve the order of pinned keys. Include and exclude lists are sets. A pinned key can also be explicitly included. Emit one member per key. A known exclusion wins, then pinned, then explicit inclusion, then category. `members` is the observed result from this snapshot. A category match alone does not identify which input changed.
- `unresolved` lists identifiable, unexcluded explicit or pinned keys missing from a trustworthy member evaluation. When the rule itself cannot be evaluated, retain a machine-readable reason such as `unsupported_rule_peer` and do not invent a missing key. Unknown conditions, an incomplete required scan or unresolved references keep the affected folder partial. Retain the proven subset. A partial folder has at least one distinct reason. A complete folder has no reasons or unresolved references.
- `folders.complete` requires zero unmapped records and all items complete. Folder totals use sets of keys across folders. Do not conclude that a dialog is outside every folder when its inclusion remains uncertain. Compare definitions, observed members and observation times separately.

## Fictional examples and expected results

| File | Expected reading |
|---|---|
| [Account](examples/account.json) | Four keys at 09:00:10 UTC. A later archive read failed. Folder 2 has five explicit keys, four observed members and one unresolved user. The pinned user counts once. One channel also belongs to folder 3. |
| [Partial only](examples/partial.json) | One observed key. No complete observation available. Missing keys remain unknown. |
| [Legacy](examples/legacy.json) | Exact selection of an older complete observation whose keys were not retained. The newer summary cannot supply them. |
| [Empty](examples/empty.json) | Both complete lists are empty. No custom folders were observed in a complete snapshot. |
