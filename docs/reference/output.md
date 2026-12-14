# Choose how much output to return

[Русский](output.ru.md)

Offline `list`, `search`, `db show`, `archive search` and `archive search-pdf` accept the same optional interface:

```text
--output count|keys|compact
--limit N             # keys/compact: 1..500, default 50
--snippet-chars N     # compact only: 1..1000, default 80
```

These modes all return JSON. `compact` means a smaller selection of fields and bounded text, not a different serialization. No model, RAG, network request, confirmation or account selection is involved. Without these flags, existing JSON, order, exit codes and limits stay unchanged. `archive extract` still returns raw bytes.

## Start with the next step

All examples use fictional identifiers and local files. Put flags before the inventory filename, as with existing inventory searches.

```sh
# Is there anything to inspect? Counts all local matches, not just 50.
tgsh-open list --output count inventory.json
tgsh-open search --title 'Example' --output count inventory.json
tgsh-open db show --db inventory.sqlite --profile demo --output count
tgsh-open archive search --db history.sqlite --query 'Example' --output count
tgsh-open archive search-pdf --db history.sqlite --query 'Example' --output count

# Select exact identifiers without content.
tgsh-open search --title 'Example' --output keys --limit 5 inventory.json
tgsh-open archive search --db history.sqlite --channel 725 --query 'Example' --output keys --limit 5
tgsh-open archive search-pdf --db history.sqlite --dialog user:301:725 --query 'Example' --output keys --limit 5

# Read small fragments only when needed.
tgsh-open list --output compact --limit 5 --snippet-chars 60 inventory.json
tgsh-open archive search --db history.sqlite --query 'Example' --output compact --limit 5 --snippet-chars 60
tgsh-open archive search-pdf --db history.sqlite --query 'Example' --output compact --limit 5 --snippet-chars 60

# Retain the same database/file and account scope when opening a result.
# Copy observation_key from text_match, filename_match or pdf_match.
tgsh-open archive context --db history.sqlite --observation "$key" --before 0 --after 0
tgsh-open archive extract --db history.sqlite --observation "$key" > attachment.bin
```

`--limit` without `--output` remains the existing archive search limit (1..500, default 50). Inventory commands accept `--limit` only with `keys` or `compact`. Explicit `--limit` with `count`, or `--snippet-chars` with any other mode, is an error, even if set to its default. Empty or unknown output modes, zero, negative, oversized and non-integer limits are errors. There is no `--output full`: omit output options to use the original format.

## JSON contract

The new envelope has `format: "tgsh-open.output"`, `version: 1`, `mode`, `scope`, `source_status`, `total`, `returned`, `has_more`, and `items` (always an array).

| Field | Meaning |
| --- | --- |
| `total` | Exact number of matches in the local search scope before the row limit. Inventory counts folder placements, message search counts posts, PDF search counts observations. |
| `returned` | Number of rows in `items`. Count mode returns 0 rows and `has_more: false`, even when total is positive. |
| `has_more` | In keys/compact, true exactly when matching rows were omitted by the row limit. This is a prefix limit, without offset or continuation token. Narrow the query or increase the limit to see more. |
| `source_status` | Inventory: `complete` or `partial` using snapshot completeness, including placement conflicts. `db show`: published complete inventory, or `unavailable` if none exists. Archives: `unknown`; a complete local scan does not establish complete Telegram history. |
| `scope` | Scope kind plus safe source/identity metadata, never the filename, database path, query, profile or account label. Keep the input source separately. |

Zero matches in a complete inventory is an empty result. Zero in a partial inventory does not establish absence. `db show` reads the last **published complete** inventory, just as before; `scope.finished_at` identifies that snapshot and `scope.latest_attempt_complete` describes the latest attempt. When no complete inventory exists, items are empty and status is `unavailable`. Inventory scope also carries `owner_user_id`, `source`, `finished_at`, `main_status` and `archive_status`; reasons and placement-conflict identifiers are omitted. `inventory_db` denotes the persisted inventory view, not a new account.

Archive scope carries an explicit channel/dialog filter when supplied. Unfiltered searches still include numeric channel and basic-group IDs only; private dialogs require explicit `--dialog user:OWNER:PEER`. PDF scope also has `index_status: "absent"|"present"`. Absent means there is no cache table. Present does **not** mean every document was indexed: totals cover only observations with cached, indexed text. Unindexed, invalid, scanned/no-text, unsupported, missing and restricted PDFs can be absent from matches. Search never creates the index or runs Poppler. Reduced searches do not load or verify attachment blobs; later extraction may fail if bytes are missing or corrupt.

Inventory keys contain only `peer_type`, string `peer_id` and `folder`, bound to the owner and snapshot in scope. To reopen, search the same inventory file by `--id`, then retain the matching peer type and folder. Numeric peer IDs alone are not unique across peer types or owners.

Archive rows preserve numeric `channel_id` (negative for basic groups) or string `dialog_id`, and numeric `message_id`. Message rows have `text_match` and/or `filename_match`; PDF rows have `pdf_match`. Each match contains an exact string `observation_key`, numeric `owner_ids` array, and boolean `unattributed`. These keys are accepted by `archive context/extract --observation`. They preserve the matching source and observation digest, including when a different observation would be preferred by a plain message lookup. If both text and filename matched, each retains its own first matching observation in the existing source/digest order. Keys do not enumerate every version of a message.

Private owner bindings come from the owner-scoped dialog key. Numeric archive matches use verified per-observation bindings when the archive has them; `unattributed: true` means some attribution is unknown, including imports or older archives. An owner list may be empty or include several owners; account labels are deliberately excluded. No owner is inferred from filenames, profile labels, or channel names. Older archives are read without migration. Counts aggregate the selected local scope and do not enumerate owners; they are not per-account counts unless the scope itself guarantees that, as for a private dialog.

Keep exact integer types: inventory IDs remain strings; archive numeric IDs and owner IDs remain JSON integers. Python's standard JSON decoder preserves them; JavaScript consumers need an integer-preserving parser for values outside the safe integer range. Observation keys remain exact strings and can be copied without numeric conversion.

Compact inventory rows add only a `title` fragment, when present. Compact archive matches add a `snippet` fragment for the matching message text, filename or cached PDF text. Every fragment is `{ "text": "…", "truncated": true|false }`. Whitespace is collapsed to one space. Limits count Unicode code points, including ellipses, rather than bytes, grapheme clusters, tokens or display columns. Combining marks or joined emoji may be split. Snippets near text matches retain some preceding context; a match longer than the budget may itself be clipped. Each fragment and each row limit is applied before JSON is returned. `has_more` describes omitted rows; fragment `truncated` describes omitted text. Compact output may intentionally reveal titles, captions, filenames and PDF excerpts.

## Disclosure boundary and cost

Count and keys use dedicated field projections. They do not return message text, titles, usernames, captions, filenames, paths, links, PDF excerpts or account/profile labels. Successful requests emit only JSON on stdout and no diagnostics or application logs. For requests using `--output`, CLI failures use exit code 1 and the fixed stderr message `output request failed; check flags and local source`, without the underlying parser, file, SQLite or writer error. No result is published after a read failure. This trades error detail for less disclosure; consult help or diagnose locally under the user's control. Success, including zero/partial/limited results, exits 0: inspect the metadata as well as the exit code.

This controls the command's output, not access to the data. IDs, owner bindings, observation digests, counts, timestamps and match existence can disclose information. Keys can enable retrieval of full content. Query arguments, shell history, external tool logging, infrastructure errors, previously returned data and agents reading the files independently remain outside this protection. File and session permissions are unchanged. No total byte/token budget or bound on source reading is promised: exact totals require a full local scan; inventory parsing still reads the full file/view, and owner lists can grow. Limiting rows can reduce output substantially but does not guarantee a particular saving for every query.

## Why recent is separate

`messages recent` is a live Telegram read with an existing required `--limit 1..100`, account verification and lookup behavior. It cannot provide an exact total-history count from a bounded read. It has no new output mode; its full observation, confirmation rules, account selection and network behavior are unchanged. Use its explicit small limit only for an authorized live read. The new interface also does not extend to collect, compare, folder lists, exports, context, extraction or mutations.

## Reproduce the size comparison and tests

On a build/test host with the required Go toolchain and dependencies already cached, use an already built binary (the test command disables downloads):

```sh
python3 scripts/compare-output-size.py ./tgsh-open
GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go test ./internal/outputview ./internal/archivedb ./internal/inventorydb ./cmd/tgsh-open
```

The script generates 200 fictional inventory rows and archive messages with long Unicode text and one artificial cached PDF. It invokes only offline import and reads, creates synthetic cache rows without Poppler, and reports actual stdout bytes, totals and returned rows for default/count/keys/compact across all five commands. Keys/compact use 5 rows and compact uses 40 code points; archive defaults still return at most 50. It also checks that count/keys contain no synthetic content markers, stderr is empty and raw extraction is unchanged. Output sizes include JSON whitespace and a final newline, not tokens or model cost. Temporary data is removed automatically. No live data, credentials, Telegram, network or AI calls are needed.

Focused `TestOutput*` tests cover CLI wiring, unchanged default JSON and binary extraction, count/page distinction, partial/unavailable inventories, missing PDF index, exact keys and large IDs, owner isolation, Unicode, limits, invalid combinations, sanitized failures, stderr/logs and older archives. Build, run the focused tests and existing regression suite on the coordinator's test hosts; no live-dialog stand test is required by this feature.
