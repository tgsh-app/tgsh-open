# Folder evidence storage (O1)

[Русский](folder-evidence-storage.ru.md)

The O1 storage contract below is unchanged. [O2 offline explanation and explicit v2 export](folder-evidence.md) now consume these inputs without changing collection, storage or public v1.

O1 retains inputs for future offline explanation and export (O2), following the
[accepted contract](../contracts/folder-evidence-v2/README.md). It adds no CLI,
exchange document or evaluator. Public v1 JSON, C1 and existing rule calculation
remain unchanged.

The synthetic `TestFolderEvidenceLossInV1Projection` reproduces the loss: count 1
and a manual mark with count 0 yield identical v1 membership; scanned nonmembers
disappear. `TestFolderEvidenceLegacyJSONReader` and
`TestFolderEvidenceStorageReplayAndOldReader` freeze the pre-O1 decoding operation
and show that an additive storage field leaves its result unchanged. They test
source compatibility, without running an old client binary.

## Storage and provenance

SQLite stays at v5. No new table, column, index or migration is needed. The optional
`folder_evidence` object lives in `folder_snapshot_history.snapshot_json`, beside
the original rules and members. Its internal `version: 1` is independent of public
v1 and the proposed v2 exchange envelope.

`Snapshot.Evidence` has `json:"-"`; only inventorydb's storage wrapper serializes
it. Internal callers receive it from `ShowFolders`, `ShowFoldersAt` and
`ShowCompleteFoldersBefore`. O2 can read an exact selected snapshot through
`ShowFoldersAt` and must explicitly adapt and validate it for v2. Public show,
explain, diff and account-overview keep their existing projections and precision.

The parent records owner, `source: gotd`, `origin: scan`, `link: same_scan`,
`started_at`, `rule_at`, `observed_at` and `scope`. Owner, source and folder time
identify the observation. `rule_at` dates the filter response; the parent's
`observed_at` dates scan completion and scope. Each fact has its own `listed_at`
and `observed_at`, using the same clock reading as mute evaluation. Optional
field-time `overrides` preserve fields obtained from another page of this scan.
All fields share its source and origin. These are collection times, not server
event times or proof of simultaneous state. The collector records `same_scan`
from common capture provenance, never matching clocks alone.

## Facts and unknown values

`facts` has one row per valid scanned `(peer_type, peer_id)`, including nonmembers,
shared by all folders. User, basic group and channel namespaces remain distinct.
Each row contains nullable category, archive placement, mute, unread message
count, manual unread mark and presence of an unread mention. Category supports
`contact`, `non_contact`, `direct`, `group`, `broadcast` and `bot`. All six fields
are serialized: null, false and zero remain distinct.

Missing mute settings stay unknown. Only the mute boolean at collection is saved,
never an expiry to recalculate later. Negative unavailable counters become null;
the mark bit is independent of the counter. A basic group without supporting
metadata has unknown retained category, while v1 keeps its existing behavior.
Known unequal page values become null with a sticky `conflicts` entry. Later
pages cannot restore them. Absence alone does not contradict a known value from
the same scan. Cross-list and explicit folder-ID contradictions make archive
placement unknown.

Both lists must complete for `scope: complete`; failed/inconsistent coverage is
`partial`. Without a requested dialog scan, scope is `unavailable` and facts are
empty. A complete empty scan is distinct. Unsupported constructors acquire no
invented typed keys; scan completeness keeps the collector's existing semantics.
No titles, usernames, messages, phones, access hashes, credentials or sessions are
added to evidence. Original snapshot display fields remain unchanged.

## History and replay

V4 reads still use `folder_snapshots`. Reading v4 or v5 never migrates or writes.
An observation without the extension returns `Evidence == nil`: O2 must mark
missing facts `not_retained`, without inferring them from membership or joining
another folder scan, inventory or owner. Existing v4-to-v5 upgrades on writes are
unchanged; O1 adds none.

Save validates owner, version, source, times, scope, keys and conflicts. The parent
time must match the snapshot; all rule/fact/override times lie within its capture
window. Evidence-aware reads also validate the stored observation key. Canonical
fact/conflict/override order makes identical replay idempotent. Different facts
at the same time conflict even if membership is unchanged. A replay stripped by
an old reader cannot erase evidence; it conflicts. A later old-writer observation
may lack facts. Exact historical selection never borrows later state.

## Stand checks

Only synthetic fixtures and local fake RPC responses are used:

```sh
GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go test ./internal/folderinventory ./internal/inventorydb ./internal/collector -run FolderEvidence -count=1
GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go test ./internal/folderinventory ./internal/inventorydb ./internal/collector ./cmd/tgsh-open
git diff --check
```

Tests cover loss, old/new decoding, decision-vector input distinctions, typed keys,
nonmembers, scopes, conflicts and field times, privacy, replay, owner/time bounds,
v4/v5 reads without changed database bytes, independent observations and C1.

A separate compatibility check on synthetic databases used the CLI built from
`4396903` and the candidate. The candidate read v4 and v5 fixtures with identical
`folders show` and `folders explain` output. Both binaries read the new v5
observation with matching output, including `folders snapshots`. File checksums
were unchanged by the reads. Replaying a scan kept one row. Changing the facts
at the same instant was rejected without replacing the row.
