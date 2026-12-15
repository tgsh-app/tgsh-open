# Explain a saved folder

**English** · [Русский](folder-explain.ru.md)

This page describes the default v1 output. For C1 decisions from O1 facts, explicitly select `--format-version 2`; see [offline folder evidence](folder-evidence.md) for commands, fields and limitations.

`folders explain` reads local folder evidence offline. It never contacts Telegram, resolves a session profile, collects a replacement list, migrates the database or changes saved data. All examples below are fictional.

```sh
tgsh-open folders explain --db inventory.sqlite --profile example --folder 2
tgsh-open folders snapshots --db inventory.sqlite --profile example
tgsh-open folders explain --db inventory.sqlite --profile example --folder 2 --at 2026-12-01T10:00:00.000000123Z
tgsh-open folders explain --db inventory.sqlite --profile example --folder 2 --peer-type user --peer-id 8
```

Use a unique positive folder ID from `folders show`. An unrecognized Telegram filter can be saved without a usable ID (zero). Inspect its constructor and reasons in `folders show`. In that case `explain` cannot select the filter. If a saved unsupported filter has a unique positive ID, the explanation reports `unsupported_filter`.

Without `--at`, the command selects the latest saved folder snapshot, including a partial one. `--at` requires an exact saved instant, as in [`folders show`](folder-history.md). Equivalent timezone offsets are accepted, with at most nine fractional digits; zero, excessive precision and unavailable instants fail without fallback. A missing database, profile, snapshot or folder is an error. Duplicate folder IDs are ambiguous and fail. A complete snapshot with no folders does not supply the requested folder.

The optional chat selector requires both `--peer-type user|chat|channel` and a positive decimal `--peer-id` without leading zeros, no larger than 9223372036854775807. It does not accept a title, username, signed Telegram ID or substring. `user:7` and `chat:7` are different keys. Folder IDs and peer keys belong to the result's `owner_user_id`, obtained from the selected database profile. No data from another owner or time is used.

## Reading the JSON

| Field | Meaning |
| --- | --- |
| `profile`, `owner_user_id` | The selected local label and its bound owner. |
| `observed_at`, `snapshot_complete`, `dialog_scan` | The selected snapshot's actual time, completeness and own scan, or null when no scan was retained. |
| `folder` | Saved ID, title, kind, constructor if present, all rule flags and ordered reference arrays, status, reasons and observed members with saved evidence. |
| `member_count` | Unique retained member keys, including the proven subset of a partial result. |
| `references` | One outcome per raw pinned/include/exclude entry, in that order. Each has `rule`, the original `peer`, `outcome` and `reasons`. Unsupported references keep their constructor without an invented key. |
| `unresolved` | Distinct identifiable pinned/include keys without an exclusion or matching member, only when the filter and exclusions permit evaluation. |
| `unknown_conditions` | Saved folder reasons plus detected unsupported references/filter, incomplete required scan and unresolved explicit references. These codes describe the folder, not a proven cause for every absent chat. |
| `unavailable_inputs` | Inputs the stored format cannot supply for enabled rules: contact, read, mention and mute state as applicable. This is a storage limitation even when the saved evaluation was complete. |
| `peer` | Optional exact chat explanation: typed key, `outcome`, saved member `evidence` when present, and `reasons`. |

Pins and includes can refer to the same target: reference entries remain visible but the member is counted once. Member evidence remains `pinned`, `include` or `category` as saved. The command does not reevaluate membership or synthesize new members. A known explicit exclusion wins over pins and includes and is never listed as an unresolved reference.

| Outcome | Interpretation |
| --- | --- |
| `member` | Present in the saved member subset with its recorded basis. This does not establish current membership or permissions. |
| `excluded` | Confirmed explicit exclusion, or a retained archived placement with `exclude_archived` enabled. |
| `not_matched` | No inclusion rule applies, or the available category evidence fails a known enabled-category rule. |
| `unknown` | Insufficient evidence to explain this chat; reasons identify unavailable facts or unsupported conditions. |
| `unresolved` | Reference outcome only: an identifiable unexcluded explicit target has no saved member match. Its chat explanation is `unknown`. |

For example, folder 2 can explicitly include `user:7`, `chat:7`, `channel:42`, `channel:43`, and `user:8`, with `user:7` also pinned. Four saved members give `member_count: 4`; only `user:8` is unresolved. The pin counts once. An incomplete archive or a partial folder keeps those four members. If `user:8` is explicitly excluded, its reference outcome becomes `excluded` and it leaves `unresolved`. This does not mean the chat disappeared from Telegram.

## Limits of the evidence

An unsupported filter yields `unsupported_filter`; its rule meaning is unknown. A shared folder (`shared`) supports the saved explicit rules. An unknown exclusion reference yields `unsupported_exclusion_peer` for unproven candidates: it could name any of them, so they are not called missing. Already retained members remain visible. Unknown pins/includes similarly prevent a definitive mismatch for an otherwise unproven chat.

For a selected absent chat, a typed basic-group key establishes the group category. A retained member's `kind` can establish a bot, ordinary user, supergroup or broadcast category; an ordinary user's contact status is not stored. Kind and archive placement may be read from other folder members **in the same snapshot**, with conflicting or missing values kept unknown. Category matches never manufacture members. The command does not read the dialog inventory or an archive database to fill these gaps.

| Reason | Missing evidence or proven rule |
| --- | --- |
| `explicit_exclude`, `exclude_archived` | A known explicit rule or retained archived placement confirms exclusion. |
| `no_inclusion_rule`, `category_not_enabled` | Known rules cannot include this key. This does not prove absence from the account. |
| `unobserved_explicit_peer`, `dialog_observation_not_retained` | No matching member was saved. The snapshot cannot explain why the dialog lookup did not supply it. |
| `contact_status_not_retained` | No contact/non-contact flag was saved; `dm` does not supply it. |
| `user_category_not_retained`, `channel_kind_not_retained` | The necessary user or channel subtype was not retained. |
| `archive_placement_not_retained` | No consistent archive placement for this key in this snapshot. |
| `read_state_not_retained`, `mention_state_not_retained`, `mute_state_not_retained` | Per-chat evaluator inputs were not saved. A read or mute exclusion cannot be confirmed. |
| `incomplete_dialog_scan` | Main/archive scan missing or incomplete; an absent candidate may simply be unobserved. |
| `unsupported_filter`, `unsupported_inclusion_peer`, `unsupported_exclusion_peer`, `unsupported_rule_peer` | Unsupported saved rule data prevents a conclusion. |

A complete scan does not restore discarded per-chat inputs. Saved folder-level reasons such as `unknown_category` do not identify which excluded chat caused them. The output preserves these limits instead of assigning that reason to a selected chat. Snapshot times describe an observation, not an atomic live Telegram state. No change analysis or folder diff is performed; this output does not implement or modify the proposed [account overview contract](../contracts/account-overview-v1/README.md).

## Compatibility and checks

Schema 5 reads its retained history. Schemas 3 and 4 expose only the single retained folder snapshot, without migration. Schema 2 has no folder snapshot and returns an error. Unknown historical conditions remain unknown. Existing `folders show`, `snapshots`, `collect`, `edit` and folder archive planning keep their default behavior.

Exit 0 means the explanation was read, even if the snapshot is partial or a chat outcome is unknown. Invalid arguments, missing data and read/output errors return 1; input and selection errors emit no JSON. Reads create no database file.

Recommended offline checks: `go test ./internal/folderinventory ./internal/inventorydb ./cmd/tgsh-open`, followed by the existing consumers in `./internal/archivefetch` and `./internal/collector`. Tests use fictional local snapshots and synthetic collectors; no live Telegram session is required.
