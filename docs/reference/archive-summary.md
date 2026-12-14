# Local archive summary

`archive coverage --summary` returns content-free JSON for one channel and an inclusive window of local calendar days. It reads an existing archive in SQLite read-only mode, in one snapshot, without migrations or Telegram requests. Gaps never trigger a fetch. No session or inventory database is needed.

```sh
tgsh-open archive coverage --summary --db history.sqlite \
  --peer-type channel --peer-id 725 \
  --from 2026-01-01 --to 2026-01-03 --timezone Asia/Novosibirsk

tgsh-open archive coverage --summary --db history.sqlite \
  --peer-type channel --peer-id 725 --account example --owner 101 \
  --from 2026-01-01 --to 2026-01-03 --timezone Asia/Novosibirsk
```

Use the exact positive decimal channel ID. IDs are parsed as signed 64-bit integers and returned as decimal **strings**, including values above 2^53. Leading zeros, floating point notation, usernames, basic groups and private dialogs are rejected. `--channel` and `--dialog` cannot be combined with summary mode. Both typed flags require `--summary`.

Without `--summary`, the existing `archive coverage` flags, output and behavior are unchanged. Ordinary coverage already provides interval evidence and attempts. `show` and `export` include publication content; search counters require a query. None provides these window totals and deduplicated available file versions without selecting publication content. Summary adds only that local projection.

## Independent scopes

`local` always describes the selected channel's copies in the entire database. It is unchanged by `--account` and `--owner`. It does not assert that a particular account observed these messages or files.

`coverage.scope` is `archive` when neither account nor owner is supplied. Any single recorded account/owner scope can confirm a day. Partial intervals from different scopes cannot jointly confirm a day.

Supply `--account` and `--owner` together to select `coverage.scope = "account_owner"`. Coverage is then filtered by the exact stored pair. The owner is returned as `coverage.owner_id`; the caller-supplied account label is not echoed. Without this selection, `owner_id` is `null`. Imports have no verified owner, even if their account label matches. A Desktop import can confirm `local.imported_days` while every selected owner's day remains `need_check`.

The observation feed records per-row owner bindings, but not account bindings. Coverage records cannot prove ownership of individual message versions. This command therefore never reports message or file counts for an account/owner pair. Run independent selections separately when comparing pairs; local totals remain database totals.

## JSON contract, version 1

The root has `format = "tgsh-open.archive-summary"`, `version = 1`, `peer = {"type":"channel","id":"725"}`, `from`, `to`, `timezone`, `start_utc`, `end_utc`, `as_of_utc`, `local` and `coverage`. UTC values are integer Unix seconds; intervals are half-open `[start_utc, end_utc)`. Bounds follow local midnights, including DST and skipped civil dates, using the existing archive calendar and its signed 32-bit Telegram timestamp range.

`as_of_utc` is the local clock at the start of the command. Confirmation is capped at this instant. Live coverage is also capped at the attempt's start, using the existing coverage rules. An open current day or future day cannot become fully confirmed. Clock and time-zone data affect these boundaries; this is no new network observation.

`local.peer_status` is `present` if the channel key exists locally, otherwise `absent`. An absent channel yields zero counts, empty files and unconfirmed days. A present channel can also have zero messages in the window. An unreadable, missing, foreign or unsupported database is an error, not a zero-valued summary.

`local.counts` contains integer counters:

| Key | Meaning |
| --- | --- |
| `messages` | Distinct message IDs with at least one observation dated inside the window. |
| `observations` | Stored observation rows in that window, including metadata variants and different sources. |
| `stored_observations` | Rows with recorded file status `stored`, including broken blob references. |
| `omitted_observations` | Attachment rows excluded by export settings or with no exported file path. |
| `missing_observations` | Attachment rows recorded as unavailable or missing from the import. |
| `unsupported_observations` | Rows with a recorded unsupported attachment type. |
| `no_file_observations` | Rows without a file attachment, excluding unsupported attachments. |
| `missing_blob_observations` | Subset of stored rows whose referenced blob is absent. |
| `available_messages` | Distinct message IDs with a stored attachment and a present blob. |
| `available_variants` | Distinct `(message ID, SHA-256)` pairs with available bytes. |
| `available_files` | Distinct available SHA-256 values across those pairs. |
| `available_bytes` | Sum of actual blob lengths, once per available SHA-256. |

For example, one post with two observations is one message. Two metadata versions referencing the same SHA are two observations and one available variant. The same SHA attached to two posts is two variants and one file. Two different hashes on one post are two available variants and files. A zero-byte file is available. The unavailable observation remains counted even when another source supplies bytes for that message.

Only observations with their **own** `date` in the window count. Another version of that message outside the window cannot supply bytes to these totals. Message counts for adjacent windows need not be additive when variants have different dates. No service distinguishes deleted messages or proves that a missing file is absent from Telegram.

`local.available_files` lists `{sha256, bytes, messages, observations}`, sorted by SHA-256 ascending. `messages` and `observations` count references to that file inside the window. Actual lengths come from SQLite `length(BLOB)`, not declared attachment sizes. No blob payload, text, channel name, filename, path, account label, MIME metadata or arbitrary media description is selected for output. No publication text or filename is selected for counting.

`local.imported_days`, `coverage.days` and `coverage.network_days` use the same day shape:

| Key | Meaning |
| --- | --- |
| `date`, `start_utc`, `end_utc` | Local date and its UTC bounds, ordered by date ascending. |
| `window_state` | `closed`, `open` (contains `as_of_utc`), `future`, or `skipped` (zero-duration civil date). |
| `status` | `confirmed` for a whole day proved by one scope; `partial` for some confirmed overlap; `need_check` without confirmed overlap; `skipped` for a skipped date. |
| `recorded` | At least one record has a known interval overlapping the day. This can be an incomplete import, failed or running attempt and does not imply confirmation. |

`local.imported_days` uses database-wide import and legacy coverage metadata, including declared import attestations. It does not infer import periods from message dates. `coverage.days` uses all evidence in the selected coverage scope. `coverage.network_days` uses only verified live records in that scope. Only `complete` and `empty` records with an attributable account and a valid confirmed interval establish coverage. `empty` confirms the read interval without claiming stored messages. Saved imports and legacy metadata alone do not establish completeness.

`local.import_records` counts import/legacy coverage records. `coverage.records` counts selected coverage records. Both contain `total`, `complete`, `empty`, `saved`, `failed`, `cancelled`, `running`, `absent`, `access_denied`, `unknown_outcome`, `unknown_interval`. All outcome counters partition `total`; `unknown_interval` is an additional subset. Failed and cancelled attempts are interruptions; running attempts are unfinished. Known intervals must overlap the requested window. Unknown intervals are included separately regardless of window and never assigned to a day or counted as proof of coverage. These are coverage-record counts, not message observations or posts.

`coverage.network_access` is always `unknown`: channel coverage schemas do not persist a definitive absent/access-denied outcome. Local absence is not a network absence, a gap is not a prohibition, and a past confirmation does not establish current access. The reserved outcome counters `absent` and `access_denied` are zero for supported channel records; their zeros do not mean access is allowed. No unavailable-file status implies account access denial.

Arrays are always arrays, including empty results. Ordering and counters are reproducible for the same database snapshot, time-zone data and clock instant; `as_of_utc` and current-window coverage naturally change with time. There is no pagination or silent truncation. Work scales with the channel's observation metadata, coverage records, requested days and distinct available hashes. All supported archive schema versions can be read without upgrading them; older rows retain their unknown attribution and interval information.

## Extraction and integrity

Summary availability means a referenced blob exists locally. It does **not** hash all files, verify blob contents or fetch replacements. For a known message, use the existing extraction command and compare its output with the expected SHA-256:

```sh
tgsh-open archive extract --db history.sqlite --channel 725 --message 42 > attachment.bin
sha256sum attachment.bin
```

The ordinary extractor chooses a stored version by its existing source/digest order. For an exact version, obtain its key through the existing `archive export` command, then use `archive extract --db history.sqlite --observation KEY > attachment.bin`. Export contains publication content and should stay in the local layer that needs it. Exact extraction verifies SHA-256 before writing bytes and errors on a mismatch. Summary file entries intentionally contain no message content or per-version extraction key. No new extraction behavior is introduced.

Success, including gaps or local absence, exits 0. Validation and database errors use the existing nonzero error behavior; no partial JSON summary is emitted on error. A successful summary is not a completeness or integrity audit.

## Focused checks

The synthetic tests cover deduplication, alternate bytes from another source, missing/omitted/unsupported files, read-only legacy schemas, exact IDs, account/owner separation, interrupted attempts, open and partial days, DST, skipped dates, and normal/exact extraction with independent SHA-256 comparison and corruption rejection.

```sh
GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go test ./internal/archivedb -run '^TestArchiveSummary' -count=1
GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go test ./cmd/tgsh-open -run '^TestArchiveCoverageSummary' -count=1
```

These commands require the project's Go toolchain and dependencies to be available locally.
