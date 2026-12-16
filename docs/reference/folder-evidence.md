# Offline folder evidence (O2)

[Русский](folder-evidence.ru.md)

O2 evaluates the unchanged [C1 contract](../contracts/folder-evidence-v2/README.md)
against the [O1 inputs](folder-evidence-storage.md) of one saved folder observation.
It works with an existing local database and no Telegram session, network, import,
external executable or migration. No database or collection behavior changes.
Default output and every v1 projection keep their original precision and fields.

All labels, keys and times below are synthetic:

```sh
tgsh-open folders snapshots --db inventory.sqlite --profile demo
tgsh-open folders explain --db inventory.sqlite --profile demo --folder 2 --at 2026-01-01T10:00:00Z --format-version 2
tgsh-open folders explain --db inventory.sqlite --profile demo --folder 2 --at 2026-01-01T10:00:00Z --format-version 2 --peer-type chat --peer-id 7
tgsh-open db overview --db inventory.sqlite --profile demo --as-of 2026-01-01T12:00:00Z --output full --format-version 2 > overview-v2.json
```

Only explicit `--format-version 2` enables the new format. `--format-version 1`
and omission retain existing output. Other, empty or repeated versions fail.
Overview accepts the version option only with `--output full`; filters and any
explicit `--limit` remain forbidden. A failed request emits no JSON. Check the
exit code before consuming a redirected file, which the shell may create empty.

The overview is exactly the [v2 envelope](../contracts/folder-evidence-v2/overview.schema.json):
`format`, `version`, `base`, `evidence`. `base` is the entire unchanged v1 overview,
not a filtered subset. `evidence` follows [schema.json](../contracts/folder-evidence-v2/schema.json).
Both are read in one transaction. Inventory selection is unchanged; facts come
only from the independently selected folder observation at or before `--as-of`.
The owner, source and exact folder observation time bind those facts. The reader
never fills holes from another profile, another scan, inventory or a later card.
Even equal clocks do not make separately collected inputs the same scan.

The v2 explanation is a separate `folder-explanation` document, not the overview
envelope. It includes the schema-shaped `evidence` for the whole observation and
`rules` and `details` for the selected folder. The portable rules preserve flags
and the ordered typed references, so the selected explanation is self-contained. With no peer selector, details cover every
listed key and valid explicit reference, plus retained legacy member keys. With
a selector, details contain that exact key only. `user/7`, `chat/7` and `channel/7`
are distinct. Rule pins keep their original order in the overview's base.

Each detail reports `outcome` (`member`, `excluded`, `not_matched`, `unknown`),
C1 `reasons`, decisive `missing` state fields, separately lost `not_retained`
fields, nullable `fact`, `reported_member`, and
`listing`. The latter distinguishes `present`, `absent` (a complete list lacks
this key), `unobserved` (partial coverage), `unavailable` and `not_retained`.
`reported_member` preserves the old result without treating it as proof of flags.
A standalone nonreference query outside the list has reason `not_listed`; it is
not added to the exported facts or to the folder's unknown candidates.

Explicit exclusion wins over a pin or inclusion and records `conflict` when
both apply. Unseen pinned/included keys remain unresolved; historical cards are
not consulted. Listed pins and inclusions require no dynamic state. Categories
are alternatives: a known non-bot direct dialog needs no contact split when
both direct categories are enabled; bots need the bot flag. A typed group key
alone does not supply missing group metadata. Unknown rules stay unknown.

With exclude-read, a positive message count, manual unread mark or unread mention
passes; exclusion requires zero and both observed negatives. Zero and false
remain observations, not missing values. With exclude-muted, an unmuted dialog
passes, as does a mention outside archive. A muted dialog fails when no mention
or archive is proven; otherwise only decisive missing fields are listed. A
proven dynamic exclusion wins despite other missing inputs. Conflicting state
fields remain null and identify their conflict. The evaluator does not recalculate
mute expiration or interpret a mention as a message count.

Scope coverage, rule knowledge and result completeness remain separate. Dynamic
folders need complete main and archive lists. Explicit-only decisions can be
complete in partial scope. Unresolved references, material conflicts, unknown
rules or missing necessary times prevent completeness. Nonmembers are retained
once as scan facts; exclusions and category misses are reproducible without
another full list per folder. `history` is empty.

Old v4/v5 snapshots without O1 have no retained scan key set or state facts:
`scope=unavailable`, `scope_at=null`, `link=unknown`, empty facts, and incomplete
folder results with `not_retained`. Original membership remains in `base` (and
in explanation `reported_member`); no state or listing time is inferred from it.
A missing folder observation has unavailable scope and all evidence collections
empty. Neither case means an observed empty scan. A confirmed complete empty
O1 scan retains `scope=complete` and an empty facts array.

V2 refuses ambiguous/nonpositive folder IDs and confirmed C1 decisions that
contradict retained membership. It does not repair storage or silently downgrade
to v1; use the existing v1 commands to inspect such observations. Unknown
C1 decisions can coexist with reported v1 members. Collection times are not
atomic server state, and the evidence proves no person's action or current rights.
No cross-product comparison or identity mapping is performed.

## How a folder can be complete when the scan is partial

Consider a folder with a pinned channel `channel/7` and an explicitly included user `user/7`. The archive scan is partial. Select a single observation by time and folder ID as in the commands above. Inspect `details` in the explanation, then `evidence.folders` and the rules in `base.folders.items` in the overview.

| Observation | Interpretation |
|---|---|
| Both keys are present and there are no other conditions | A folder can have `complete=true` with `scope=partial`. This proves the local explicit list. Account coverage and agreement with another source require separate checks |
| Seven seconds later only the channel is observed | The user has `listing=unobserved` and `outcome=unknown`. Look for `explicit_outside_scope` on the key and `unresolved_reference` on the folder. Neither the earlier listing nor the channel with the same number resolves the user |
| A pinned channel is also excluded | Exclusion wins and the `conflict` reason remains. Check pin order separately from the member set |
| A folder selects unread channels | A zero count without mark and mention evidence cannot establish exclusion. A later unread mention can establish inclusion with an unknown count. The dynamic folder remains incomplete when the scan is partial |

[The two-snapshot check](../../cmd/tgsh-open/folder_evidence_scope_test.go) reads the observations out of order and checks that the file stays unchanged. In the [paired cases](../contracts/folder-evidence-cases/README.md) the consumer of both documents must check the owner, folder identity and cross-source mapping. Neither a single key's state nor a matching number establishes this mapping.

## Local stand checks

No dependencies are added. Go tests load the three existing local schemas with
date-time checks and register both relative references locally:

```sh
GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go test ./internal/folderinventory ./internal/inventorydb ./cmd/tgsh-open -run 'Evidence|C1' -count=1
GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go test ./internal/folderinventory ./internal/inventorydb ./internal/collector ./internal/archivefetch ./cmd/tgsh-open
git diff --check
```

On a stand with `check-jsonschema` already installed, structural validation of an
export uses the checked-in schemas and their local relative references:

```sh
check-jsonschema --schemafile docs/contracts/folder-evidence-v2/overview.schema.json overview-v2.json
```

This checks both `base` and `evidence`; use a validator with Draft 2020-12 and
format assertions enabled. Schema validation alone does not establish semantic
owner/time binding, identifier range, scan-key equality or decision correctness.
Go coverage also exercises both contract examples, every decision vector, legacy
reads, no observation, typed keys, privacy, future/foreign fact isolation, unchanged
v1, database byte preservation and repeated requests with a fixed generation time.
Real CLI overview runs retain their actual `generated_at`; a fixed `--as-of` fixes
selection, not generation metadata. An exact explanation is repeatable without a
wall clock or live lookup.
