# Inventory intersection and observation times

[Русский](inventory-summary.ru.md)

All commands below are offline. Reading an existing inventory database neither changes data/schema nor opens a Telegram session. Use an already built binary. These examples use fictional profiles and identifiers.

The documented CLI already provides typed intersection through `db compare`, observation history through `db snapshots`, and owner/latest-attempt/latest-complete metadata through `db show`. Ordinary `db compare` defaults to the latest complete snapshot on each side, even after a later failed attempt. `db show --output keys` omits `kind` and latest-attempt timestamps, has a row limit, and cannot return partial-only membership. Default output may contain profile labels and dialog names. These are the gaps addressed by the optional projection:

```sh
tgsh-open db compare --db inventory.sqlite --first sample-a --second sample-b --summary > summary.json
```

No flags means the existing behavior and JSON remain unchanged. `--summary` is available only on `db compare`; it adds no online mode, import, refresh, session lookup, dependencies, TTL or schema migration. Both profiles must already exist in the same inventory database. Separate database files are outside this interface.

## Selection and evidence

Each side selects its latest complete observation, matching ordinary `db compare`. With **no complete observation**, summary mode selects the latest partial attempt instead. `--first-at` and `--second-at` select exact `finished_at` strings as in ordinary comparison; no fallback applies to explicit timestamps:

```sh
tgsh-open db compare --db inventory.sqlite --first sample-a --second sample-b \
  --summary --first-at 2026-12-10T10:00:10Z
```

`last_attempt` is always the most recently finished imported observation, independently of selection. A fresh partial/read_error attempt therefore stays visible beside an older selected complete snapshot. Failed attempts never imported into this database are unknowable. Import order does not determine observation age: an older observation imported later cannot replace a newer finish time.

The output describes historical **dialog visibility**, including forbidden rows. An intersection means that both selected inventories actually recorded the same typed key. It does not establish simultaneous observations, a current subscription, current access, message availability or independent accounts. No offline command can verify these against Telegram. Repeating a read against unchanged local inputs produces the same output while Telegram is unavailable.

## JSON version 1

The envelope is `format: "tgsh-open.inventory-summary"`, `version: 1`, `first`, `second`, `same_owner`, `peers`. Unknown future versions must be handled explicitly by consumers.

| Key | Meaning |
| --- | --- |
| `first/second.owner_user_id` | Exact decimal string from the profile binding, checked against every stored observation summary for that profile. Labels never identify owners. |
| `same_owner` | Owner IDs are equal. Such a comparison supplies no evidence about two independent accounts. The same profile may be selected twice, including at different times. Existing imports reject two profile labels bound to the same owner. |
| `selected` | Observation whose retained typed keys are compared. |
| `last_attempt` | Latest imported observation, including partial/failed reads of either folder. |
| `last_complete` | Latest complete observation, or `null` if there is none. |
| observation `started_at`, `finished_at` | Stored observation times; there is no wall-clock-derived age or freshness verdict. Subtract from an explicit reference time to calculate age. |
| observation `complete` | Both main and archive reads completed without placement conflicts. |
| observation `main`, `archive` | Each has `status: complete|partial`; partial includes `reason: limit|read_error|not_started|inconsistent`. These are dialog-list folders, not custom Telegram folders. |
| observation `membership_available` | Typed dialog rows were retained. This is inventory row availability, not Telegram membership. `false` is possible for historical v2/v3 summaries. |
| `last_successful_read.main/archive` | Latest finish time among stored observations with that folder's status `complete`, or `null`. Includes folder success in an otherwise partial observation. It is not a per-dialog or message read time and need not equal `selected.finished_at`. |
| `peers` | Entire union of retained typed keys on the selected sides, with no row limit. Always an array, including `[]`. Keys missing from both retained sets cannot be enumerated. |
| peer `peer_type`, `peer_id` | Identity pair: `user|chat|channel` plus exact positive decimal **string** ID. `channel` covers broadcast channels and supergroups. Identical numbers in different types are separate peers. Never convert IDs to float. |
| peer `first/second.presence` | `observed`: recorded in selected rows. `absent`: not recorded in a selected complete observation whose rows are available. `unknown`: not recorded and selected observation is partial or rows are unavailable. `absent` only describes that observation, never present-day membership. |
| peer `first/second.kind` | String kind from the published latest complete view for that exact selected observation, otherwise `null`. Both type and kind are present as keys. Kind values follow Inventory v1: `broadcast`, `supergroup`, `group`, `dm`, `bot`, `unknown`. A `null` kind cannot be treated as broadcast. |
| peer `first/second.stored_forbidden` | `true`: stored prohibition flag; `false`: stored explicit false; `null`: no usable stored flag. Independent of presence. This view may carry an optional flag forward from an older observation, so its exact evidence time is unavailable. Neither true nor false establishes current permissions. |

The existing schema retains only typed keys and placements for historical/partial observations. Their `kind` and `stored_forbidden` are `null`; summary never borrows details from a different selected snapshot. Even the latest published view cannot prove when a carried permission flag was last checked. Recovering those details requires original observations outside this interface; this command never reimports or modifies them.

`peers` is sorted by `peer_type` lexically, then by decimal ID length and lexically within equal lengths (numeric order for canonical positive IDs). There is one row per typed key, including conflicting placements in partial observations. Neither names nor `kind` affect matching or sorting.

## Whole intersection, then one exact broadcast

Keep `summary.json` as the evidence envelope. These optional Python standard-library examples print only the smaller selection; they do not replace the envelope's completeness and time checks. Python reads the IDs as strings. No extra runtime dependency is introduced into tgsh-open.

```sh
python3 - <<'PY'
import json
with open('summary.json', encoding='utf-8') as f:
    d = json.load(f)
assert (d['format'], d['version']) == ('tgsh-open.inventory-summary', 1)
assert not d['same_owner'], 'same_owner'
common = [p for p in d['peers']
          if p['first']['presence'] == p['second']['presence'] == 'observed']
print(json.dumps([{'peer_type': p['peer_type'], 'peer_id': p['peer_id'],
                   'first_kind': p['first']['kind'], 'second_kind': p['second']['kind']}
                  for p in common], ensure_ascii=False))
PY

python3 - <<'PY'
import json
with open('summary.json', encoding='utf-8') as f:
    d = json.load(f)
assert (d['format'], d['version']) == ('tgsh-open.inventory-summary', 1)
assert not d['same_owner'], 'same_owner'
peer_id = '1000123456'  # Exact string; no numeric or name lookup.
print(json.dumps([p for p in d['peers']
                  if p['peer_type'] == 'channel' and p['peer_id'] == peer_id
                  and all(p[s]['presence'] == 'observed' and p[s]['kind'] == 'broadcast'
                          for s in ('first', 'second'))], ensure_ascii=False))
PY
```

For the supplied full A/B observations, the intersection is `channel:1000123456`, with `broadcast` on both sides despite different titles. `chat:733` and `user:733` are distinct. After the partial A attempt, default selection still describes full A, while `first.last_attempt.archive` reports `partial/read_error` at `2026-12-10T10:00:10Z`. Explicit partial A retains the common key but has `first.kind: null`; unseen B-only keys are `unknown` in A. A missing broadcast selection in that case means insufficient kind evidence, not proof of absence.

The first selection prints:

```json
[{"peer_type":"channel","peer_id":"1000123456","first_kind":"broadcast","second_kind":"broadcast"}]
```

## Control inputs and checks

On a test host only, create a **new disposable database** from the existing fictional fixtures. Import writes this disposable file; the summary reads do not write it. Do not run these imports against an existing user database.

```sh
tmpdir=$(mktemp -d)
db="$tmpdir/inventory.sqlite"
examples=docs/contracts/inventory-v1/examples
tgsh-open db import --db "$db" --profile sample-a --bind-owner 101 "$examples/a-complete.json"
tgsh-open db import --db "$db" --profile sample-b --bind-owner 202 "$examples/b-complete.json"
tgsh-open db compare --db "$db" --first sample-a --second sample-b --summary
tgsh-open db import --db "$db" --profile sample-a "$examples/a-partial.json"
tgsh-open db compare --db "$db" --first sample-a --second sample-b --summary
tgsh-open db compare --db "$db" --first sample-a --second sample-b --summary \
  --first-at 2026-12-10T10:00:10Z

partialdb="$tmpdir/partial-only.sqlite"
tgsh-open db import --db "$partialdb" --profile sample-a --bind-owner 101 "$examples/a-partial.json"
tgsh-open db import --db "$partialdb" --profile sample-b --bind-owner 202 "$examples/b-complete.json"
tgsh-open db compare --db "$partialdb" --first sample-a --second sample-b --summary
```

Synthetic `TestInventorySummary*` tests cover two full observations, a later partial attempt, partial-only/both-partial profiles, complete empty lists, renamed peers, cross-type numeric collisions, duplicate placements, owner aliases, mismatched owner binding, stale imports, forbidden/false/unknown flags, exact IDs above 2^53, old summary-only databases, historical kinds, deterministic repeated reads, unchanged database bytes, unchanged default CLI, fixed errors and writer failure.

For a host with Go 1.26 and dependencies already cached, these commands do not allow toolchain/module downloads:

```sh
GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go test ./internal/inventorydb ./cmd/tgsh-open -run '^TestInventorySummary' -count=1
GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go test ./internal/inventorydb ./cmd/tgsh-open -run '^(TestCompareProfilesWithExplicitPartial|TestDBSnapshotComparisonCommands|TestSnapshotMembershipMigrations)$' -count=1
```

## Disclosure and operational limits

Successful summary requests emit only JSON and no diagnostics, with exit code 0 even for partial/unknown/empty results. Inspect metadata. The projection contains no labels, names, titles, usernames, dialog text, paths or arbitrary source/error content. It uses dedicated SQLite projections and never reads dialog text fields. IDs, owner IDs, kinds, timestamps, flags and existence still disclose information. There is no total output-size bound: the complete local union is intentional.

Requests containing the summary option, including malformed values, fail with exit code 1 and fixed error `inventory summary request failed; check flags and local source`. No partial database result is returned after a read failure. A failing writer can leave an incomplete JSON prefix; discard stdout on any nonzero exit. `--summary=false` retains ordinary successful JSON; an explicitly supplied summary option still sanitizes errors. Help exits 0 without reading the database. Diagnose locally under your control with ordinary commands when detailed errors are needed.

This boundary covers this command's output, not arguments, shell history, external logging, independently reading the source, or previously disclosed data. No current Telegram claims can be made from an old observation, however recent it appears; choose your own reference time and required evidence without inventing a TTL.
