# Incremental archive export v1

[Русская версия](README.ru.md)

`archive export-incremental` reads one scope from an existing local SQLite archive. Start without a cursor, apply the returned page to your knowledge base, then save `next_cursor`. At the next poll, pass it back with `--cursor`. The [Python consumer](../../examples/archive-export/consume_incremental.py) stores each page, verified files, and its checkpoint in one SQLite transaction using the standard library.

## Select a scope

| Command flags | Observations included |
| --- | --- |
| `--channel 725 --unattributed` | Ownerless observations for this channel or supergroup. Includes Desktop and gotd imports, legacy channel rows, and earlier backfills recorded without a verified owner. An import's `--account` label is coverage metadata. |
| `--channel 725 --owner 101` | Observations published by a fetch or live attachment backfill for this channel and verified Telegram owner. Account labels for the same owner share this scope. |
| `--channel -725 --owner 101` | Observations published for this basic group and verified owner. The signed ID comes from the archive. Basic group message IDs are account-local. |
| `--dialog user:101:725` | Observations in this private dialog, whose ID already includes the owner. |

Use the archive ID from import or fetch. Keep a separate checkpoint and consumer state per archive and scope. The same exact channel observation can appear in several scopes if independently imported or published there. Its exact key stays the same.

A live `archive backfill` publishes a late attachment to the verified owner's cursor. If the archive already contains a file for the message, backfill can skip the Telegram read and download once a stored observation exists for that owner. Otherwise, it reads the exact message and downloads its attachment under the verified session, even when the archive can reuse the matching bytes. The new sighting belongs only to that owner. Older ownerless observations retain their original scope, including after a successful reread.

## JSON page

| Field | Contract |
| --- | --- |
| `format`, `version` | `tgsh-open.archive-incremental` and integer `1`. |
| `database_id` | Persistent opaque identifier created when the incremental schema is initialized. |
| `scope` | One of `channel_id` (signed decimal string) or `dialog_id` (full typed string), plus `owner_id` (decimal string or JSON `null` for unattributed). |
| `observations` | Array ordered by the first committed sighting of each exact observation within this scope. Historical bootstrap rows have a fixed initial order. |
| `next_cursor` | Opaque string for use with this database and scope, valid after the consumer commits the entire page. |
| `has_more` | Boolean. True when the snapshot used for this page contains further observations in this scope. |

Each observation has an opaque `key`, decimal string `message_id`, saved `digest`, `source` (`gotd` or `desktop`), integer `date` in Unix seconds, and `text`. The optional archive observation fields are `media`, `grouped_id`, `attachment`, and private-message `provenance`. Attachment states are `stored`, `omitted`, `missing`, and `unsupported`. A `stored` attachment includes its `sha256`. `attachment.path` is source metadata.

Use `archive context --db FILE --observation KEY --before 0 --after 0` to reopen the exact version, and `archive extract --db FILE --observation KEY` to get its stored bytes. Exact extraction verifies SHA-256 before writing. A consumer can compare the returned bytes with the hash in the page. These are the same keys used by the snapshot and exact archive commands. With nonzero neighbor counts, `context` uses its usual archive-wide context for the selected peer, which for channels can include observations outside the feed's owner scope.

## Resume and retry

- `--limit` counts observations, defaults to 100, and accepts 1–1000. Lower the limit for very large rows. Change it between polls if needed.
- The position follows archive commits. A post discovered later can appear after newer posts. New digests for a message ID and newly stored attachments arrive as separate observations. Keep both sources and different digests as separate evidence. Arrival order does not determine edit chronology or preference.
- Apply records idempotently by `(database_id, scope, key)`. Atomically save the records and cursor when possible. If a read, file verification, or write fails, retry from the last committed cursor. A retry can also include observations committed since the failed read.
- Continue while `has_more` is true. When false, save the cursor and poll again whenever you want to check for new observations. At the end with no new data the command returns `observations: []`, `has_more: false`, and the same cursor. A newly opened empty scope gets a valid starting cursor.
- The feed contains observations only. Empty or partial source lists, failed attempts, and an empty page carry no evidence of deletion. Coverage remains available separately with `archive coverage` and the date-based v1 snapshot.
- An invalid position or a cursor from another database or scope exits with code 1. Renames and consistent SQLite copies preserve identity and existing positions. A backup can resume a cursor if it contains that exact position. A cursor beyond the backup or from a divergent position is rejected, even if a different write has reused its sequence. Keep one archive lineage per consumer and use a fresh checkpoint or the matching earlier one when intentionally switching to a restored state.

## Initialize an older archive

New archives have the incremental schema. The first committed archive history write with this release upgrades older archives to schema v7. Ordinary reads of v6 keep its schema. The upgrade preserves the feed identity and cursors and creates no historical file inventories. To initialize without an import or a fetch, use `--bootstrap` on the first read, with a writable archive file. Bootstrap takes a single write transaction for the whole archive and starts at the beginning of the selected scope. Ordinary incremental reads are read-only and report when initialization is needed. The snapshot command can still read older archives. Use this release or newer to open the migrated file.

Bootstrap preserves stored keys, observations, files, and coverage. It seeds existing positive channel IDs into their unattributed scopes and existing private observations into their typed dialog scopes. Initial rows are ordered by archive ID, message ID, gotd before Desktop, then digest. Historical coverage does not attribute individual observations. Existing basic group observations remain available through the usual archive commands and enter the incremental owner scope only if published again by a verified fetch. Verified fetches after the upgrade can also add a sighting to an owner scope for an already-known channel digest.

## Try it locally

Use a built binary and a fresh directory. The supplied synthetic export contains a single message with a stored attachment.

```bash
demo=$(mktemp -d)
sample=docs/examples/archive-export
./tgsh-open archive import --db "$demo/archive.sqlite" --source desktop "$sample/result.json"
"$sample/consume_incremental.py" ./tgsh-open "$demo/archive.sqlite" "$demo/kb.sqlite" \
  --channel 725 --unattributed --limit 1
"$sample/consume_incremental.py" ./tgsh-open "$demo/archive.sqlite" "$demo/kb.sqlite" \
  --channel 725 --unattributed --limit 1
```

The first run reports `{"observations_added": 1}`. The second reports `{"observations_added": 0}`. Replay the import to check deduplication. Import another observation into the same archive and run the same consumer command to read it from the saved checkpoint.
