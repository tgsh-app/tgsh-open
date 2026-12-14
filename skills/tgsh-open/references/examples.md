# tgsh-open scenarios

[Русский](examples.ru.md)

tgsh-open itself does not send messages, files or archives to AI providers; online commands use the Telegram API. When Codex, Claude Code or another external agent runs commands, its provider may receive parameters, results, errors and files it reads, including message text, neighbors, chat metadata, paths, captions, PDF excerpts and attachments. Tool results may reach the provider before your reply. Local search does not guarantee a local agent. Check the agent's settings and file access. For content kept under the user's control, offer a command template with placeholders for the user to run without sharing output or archive access.

The user's request authorizes the specified action within its account, source and time range. It does not establish other participants' consent or rights to process their data for AI. Respect confidentiality, other participants' rights, [Telegram API §1.5](https://core.telegram.org/api/terms) and the [content licensing terms](https://telegram.org/tos/content-licensing); a local model provides no automatic exemption. Use fictional material for demos, public examples and reproducible tests. Real personal tasks remain available within the user's authorized scope and applicable terms.

Use an existing `tgsh-open` binary on `PATH` or substitute `./tgsh-open` in the commands. The IDs and names below are fictional. Resolve file paths locally and keep generated files and account details out of Git. Read the exit code before interpreting JSON. An existing explicit request authorizes the same action, scope and target. Show planned changes and proceed with authorized reads, local writes and extraction. Ask when consent is missing or the scope changes. Telegram mutations require a preview and explicit approval of the exact change and target. Never print commands with secrets.

Bundled example paths are relative to the repository root. A separately installed skill uses the same CLI help and workflows with locally chosen files.

## Request only the next step's data

> Count the fictional local matches first, then return at most three exact keys. Only show short text if I need it to choose a source. Work offline.

```bash
tgsh-open search --title 'Клуб' --output count docs/contracts/inventory-v1/examples/a-complete.json
tgsh-open search --title 'Клуб' --output keys --limit 3 docs/contracts/inventory-v1/examples/a-complete.json
tgsh-open search --title 'Клуб' --output compact --limit 3 --snippet-chars 40 docs/contracts/inventory-v1/examples/a-complete.json
# With an existing local archive:
tgsh-open archive search --db history.sqlite --query 'Example' --output count
tgsh-open archive search --db history.sqlite --query 'Example' --output keys --limit 3
tgsh-open archive search-pdf --db history.sqlite --query 'Example' --output compact --limit 3 --snippet-chars 40
```

All three modes return JSON. Inspect `total`, `returned`, `has_more`, `source_status`, PDF `scope.index_status` and each fragment's `truncated`. Count returns no rows. Preserve inventory owner, peer type, string ID and folder; copy an archive match's exact `observation_key` to `archive context/extract --observation`, using the same database. Numeric archive IDs remain integers; use an exact JSON parser. Keys omit source content, filenames, paths and labels, but IDs and match existence can disclose information. A partial/unknown source or absent PDF index cannot establish absence from Telegram. Error detail is suppressed for these output requests; file access is unchanged. For live `messages recent`, retain its existing explicit `--limit 1..100`; it has no new output mode or total-history count. Omit new options for the old output format.

## First run with bundled data

> From the repository root, search the bundled inventory for «Клуб». Use only local reads. Then import the bundled channel export into a fresh temporary directory outside the checkout, find its attachment by filename and extract it there. Do not fetch neighboring messages unless I request context. Work offline.

```bash
tgsh-open search --help
tgsh-open search --title 'Клуб' docs/contracts/inventory-v1/examples/a-complete.json
```

In the JSON, `observation.complete` is true and the hit in `matches` has `folder: "main"`, `peer_type: "chat"` and `peer_id: "733"`. This example needs neither Telegram nor Poppler.

For the attachment walkthrough, consult `tgsh-open archive import --help`, `tgsh-open archive search --help` and `tgsh-open archive extract --help`. Use a POSIX shell with `mktemp` and `cmp`. The destination filesystem needs hard-link support. The request above authorizes creating a temporary directory, importing the example and extracting its attachment. Show that plan and run from the repository root.

```bash
demo=$(mktemp -d)
sample=docs/examples/archive-export
tgsh-open archive import --db "$demo/history.sqlite" --source desktop "$sample/result.json"
```

The import JSON has `channel_id: 725`, `messages: 1` and `stored_files: 1`. Search the resulting archive offline.

```bash
tgsh-open archive search --db "$demo/history.sqlite" --channel 725 --query 'sample.txt' --kind document --limit 1
```

The one hit has `channel_id: 725`, `message_id: 2`, `filename_match.name: "sample.txt"` and `extractable: true`. These archive/message IDs select the attachment in this single-observation fixture. No full archive listing is needed. Extract it to `$demo/sample.txt` as requested and compare the bytes. `set -C` guards against clobbering an existing regular file.

```bash
(set -C; tgsh-open archive extract --db "$demo/history.sqlite" --channel 725 --message 2 > "$demo/sample.txt") &&
  cmp "$sample/sample.txt" "$demo/sample.txt"
```

The bundled attachment is a text file. Use the PDF scenario for content indexing.

Request context separately:

> Show the saved text for the exact result, channel 725, message 2. Do not open neighbors.

```bash
tgsh-open archive context --db "$demo/history.sqlite" --channel 725 --message 2 --before 0 --after 0
```

Expect `target.id: 2`, `target.text: "Offline example"` and empty `before`/`after`. If the user later asks for neighbors, choose explicit `--before` and `--after` counts within that request. Search by filename selects a message; PDF search below returns an `observation_key` for an exact version. An empty PDF search does not prove that the document lacks the phrase: the index may be incomplete.

## Inspect saved inventory and folders offline

Use `db show --db FILE --profile NAME --as-of UTC` to inspect a [past inventory](../../../docs/reference/inventory-at.md). Check selected and last_attempt. For an exact snapshot pass `--at` with a finished_at from `db snapshots`. Omit output volume flags.

> Summarize the fictional demo profile and its saved folders offline. Show at most five uncertain keys. Save the complete reconciliation file without assembling pages.

With an existing local inventory database, use the [account overview](../../../docs/reference/account-overview.md):

```bash
tgsh-open db overview --db inventory.sqlite --profile demo
tgsh-open db overview --db inventory.sqlite --profile demo --output compact --problem unknown-folders --limit 5
tgsh-open db overview --db inventory.sqlite --profile demo --output compact --folder 2 --limit 5
tgsh-open db overview --db inventory.sqlite --profile demo --output full > overview.json
```

Choose a saved numeric folder ID for inspection; duplicate titles do not identify a folder. A key can occur in several folders but counts once in the unique total. Missing evidence is separate from known absence. Check each block's time, completeness and summary truncation. Full output follows account-overview v1, forbids filters and limits, and requires exit 0 before use. Summary counts cover the full selected observations even when detail is filtered. No network, session or database write is needed; folder snapshots must already exist.

## Archive the history of a custom Telegram folder

> Preview saving history from the custom folder «Reading», ID 4, for April 14–15, 2026 UTC. Show the saved owner, member types and coverage gaps before asking to read Telegram and update the local archive.

A custom folder is a Telegram chat filter. Saving its history writes to a local SQLite archive. Telegram's built-in Archived Chats placement is separate. Start with an existing saved folder snapshot. The bundled chat-list inventory JSON shows main and archived placements and supplies no custom folder snapshot.

Check `tgsh-open folders show --help`, `tgsh-open folders collect --help` and `tgsh-open archive update-folder --help`. In the following commands, `inventory_db` and `archive_db` are the chosen, distinct SQLite paths, and `config` is the chosen local gotd/cli YAML for a later live run.

```bash
tgsh-open folders show --db "$inventory_db" --profile reading
```

Check `owner_user_id`, `observed_at`, `complete` and the chosen entry in `folders` (`id`, `title`, `status`, `members`). If a snapshot is missing or needs refresh, preview a separate network read that will save a snapshot to the exact inventory DB and profile from the chosen session. Use `folders collect` with that DB, profile, explicit account, config and expected owner when the request covers collection. Otherwise ask to expand the scope. Its exit `2` means a partial snapshot was saved. Report that result and stop. For an offline-only request, stop at the missing or stale prerequisite.

Use the saved folder ID, verify the expected owner against the user's choice and set the intended session label explicitly. This preview reads local evidence even when the archive file is absent.

```bash
tgsh-open archive update-folder --plan --inventory-db "$inventory_db" --profile reading \
  --folder 4 --db "$archive_db" --account example --expect-owner 101 \
  --from 2026-04-14 --to 2026-04-15 --timezone UTC
```

Check `mode: "plan"`, `owner_user_id: "101"`, `owner_verified: false`, `snapshot`, `folder`, `window`, `results[].coverage.days` and `summary.status`. Plan exit `0` means the preview succeeded. Coverage concerns the saved snapshot. Channels (including supergroups) and basic groups can be eligible. Private one-to-one dialogs are marked `unsupported`. A private channel is still a channel and requires access through the chosen account.

Show the resolved paths, session and config, owner, folder ID and title, typed members, inclusive dates and zone, and planned Telegram reads and local writes. This example's preview-only request requires approval before the live update. An existing explicit request to update that exact archive from those sources already provides consent. With that consent and the same snapshot and scope, run once.

```bash
tgsh-open archive update-folder --inventory-db "$inventory_db" --profile reading \
  --folder 4 --db "$archive_db" --account example --config "$config" --expect-owner 101 \
  --from 2026-04-14 --to 2026-04-15 --timezone UTC
```

This command has no `--confirm` flag. Removing `--plan` starts the live operation. Check `mode: "update"`, `owner_verified` and `summary.status`. Full coverage is `complete`. Exit `0` can also occur with unsupported sources. Exit `2` can indicate a partial snapshot or remaining eligible days. Exit `1` indicates an error or interruption. Report any gaps and committed progress. Stop on FloodWait, which can appear as `summary.status: "flood_wait"`. Resume only within the existing request after resolving the cause and any reported wait; ask if the scope changes. Never retry a Telegram mutation with an uncertain outcome.

For saved folder definitions and contents, use `folders snapshots` with the same `--db` and `--profile`. Pass an exact `observed_at` to `folders show --at`. The latest snapshot can be partial.

To [explain the saved folder and gaps](../../../docs/reference/folder-explain.md) offline:

```sh
tgsh-open folders explain --db inventory.sqlite --profile example --folder 2
tgsh-open folders explain --db inventory.sqlite --profile example --folder 2 --peer-type user --peer-id 8
```

Use the selected inventory database and profile; these labels and IDs are fictional. Add `--at OBSERVED_AT` for one exact saved snapshot. Report `member_count`, reference outcomes and the selected chat outcome. `excluded`, `not_matched` and `unknown` have different meanings. An unresolved reference is not proof of disappearance; four known members remain known in a partial result. Name the missing inputs in `reasons` and `unavailable_inputs`; do not fill them from another time or owner, or collect a new list for an offline explanation.

### Compare folder observations offline

> Compare two saved observations of the example profile. Show renames, positions and pin order separately from composition. Explain which differences remain unknown.

See the [folder diff reference](../../../docs/reference/folder-diff.md). These times are fictional; use exact `observed_at` values from the first command:

```sh
tgsh-open folders snapshots --db inventory.sqlite --profile example
tgsh-open folders diff --db inventory.sqlite --profile example \
  --from 2026-12-01T10:00:00.000000123Z --to 2026-12-02T10:00:00.000000123Z
```

Read `definitions[].changes` and `membership` separately. A pin reorder changes the definition even with identical members. A stable dynamic unread rule can yield a different composition without an edit; claim a link only when `rule_links` supplies direct evidence. Report `unknown_in_from`/`unknown_in_to` as unknown, not arrivals, exclusions or disappearance. Missing observations fail; unavailable lists, unavailable member rows, partial subsets and confirmed empty sets remain distinct. Do not select another time or owner or collect replacements.

## Find a PDF and extract the matching version

> Find `report.pdf` in the local archive for channel 725. Search for “annual reporting threshold” inside the PDF as well. Use the existing cache and show the matching observation. Describe any further indexing or extraction needed.

Start with an existing archive containing a stored, text-bearing PDF. To prepare independent sample data, place a synthetic PDF named `report.pdf` next to a local `result.json` outside the checkout. Put “annual reporting threshold” in the PDF body. The Desktop import JSON for this example is below. When sample preparation is requested, show the import plan and use `archive import --db "$archive_db" --source desktop "$sample_dir/result.json"`, with the chosen new SQLite path and local sample directory. Set `archive_db` to the archive's absolute path.

```json
{
  "name": "Example channel",
  "type": "public_channel",
  "id": 725,
  "messages": [
    {
      "id": 42,
      "type": "message",
      "date_unixtime": "123",
      "text": "Attachment",
      "file": "report.pdf"
    }
  ]
}
```

Consult `tgsh-open archive search --help`, `tgsh-open archive index-pdf --help`, `tgsh-open archive search-pdf --help`, `tgsh-open archive context --help` and `tgsh-open archive extract --help`.

```bash
tgsh-open archive search --db "$archive_db" --channel 725 --query 'report.pdf' --kind document
tgsh-open archive search-pdf --db "$archive_db" --channel 725 --query 'annual reporting threshold'
```

`archive search` searches message text, captions and attachment names. Check `matches[].filename_match.name`, `filename_match.status` and `extractable` for the file selected by message ID. A filename match may refer to a different observation than the preferred attachment. `archive search-pdf` searches cached PDF text. Both commands return `{"matches":[]}` when there are no hits. An empty PDF search can also mean the cache is absent or the file could not be indexed.

If indexing is needed, preview a write to the exact archive DB. `index-pdf` scans PDF candidates across that entire database, including stored private PDFs if present. The cache-only request above needs consent to this expansion. If the user already requested indexing that database, proceed. Poppler's `pdftotext` must be on `PATH` for text extraction.

```bash
tgsh-open archive index-pdf --db "$archive_db"
```

Inspect `files[].sha256` and `files[].status`. `indexed` means searchable text, `no_text` can indicate an image-only scan, and `invalid_pdf` indicates a failed PDF format check or invalid PDF. This feature has no OCR. Search, context and raw extraction work offline without Poppler.

Use `--channel ID` with a positive channel ID or negative basic-group archive ID. To search a private one-to-one dialog, use `--dialog user:OWNER:PEER` in place of `--channel`, with the exact `dialog_id` previously returned by `archive fetch`. Default searches cover channels and groups. Private results require an explicit dialog.

After indexing, search the cache with the same `search-pdf` command as above. Pick the hit using its `channel_id` or `dialog_id`, `message_id`, `snippet` and `observation_key`. Set `key` locally to that exact observation key and verify the selected revision with `context`. Preview saving that observation's raw attachment bytes from the chosen archive to the exact new local path `out_pdf`. Proceed if extraction to that destination was requested, otherwise ask for the missing authorization.

```bash
tgsh-open archive context --db "$archive_db" --observation "$key" --before 0 --after 0
```

```bash
(set -C; tgsh-open archive extract --db "$archive_db" --observation "$key" > "$out_pdf")
```

## Inspect and select an existing account

> Check the saved session profile `example-b` locally. Show which profile is current and preview selecting `example-b`. Wait before changing the current selection or using Telegram.

Use `tgsh-open profile --help`, `tgsh-open doctor --help` and `tgsh-open account connect --help`. With an existing saved binding, start with these offline reads.

```bash
tgsh-open profile list
tgsh-open doctor --session-profile example-b
tgsh-open account connect --session-profile example-b </dev/null
```

`profile list` returns `current` and `profiles`. A binding has `account`, `config` and `expected_owner`. For an existing YAML without a named session profile, use `account list --config "$config"` to discover labels, then `doctor --account example --config "$config"` for the chosen label. `account list` returns a top-level `status` and `accounts[]` with `label` and `status`. `doctor` returns `status: "ready"` on exit `0` when the files pass local checks. Successful offline `account connect` preflight returns `status: "online_required"` and exit `1`. Neither result verifies identity.

For a one-off check keep using `--session-profile example-b`. To persist a change, preview setting `current` from the exact observed selection to `example-b`, showing the selected account label, config and expected owner locally. After consent for that change, run the following. Read the returned `current` to verify it. If the user already explicitly requested selecting that profile, proceed without asking again.

```bash
tgsh-open profile use example-b
```

When an online identity read of that binding is authorized, run `tgsh-open account connect --session-profile example-b --expect-owner 202 --online`, using the actual approved owner in place of the fictional `202`. Exit `0` with `status: "verified"` includes `owner_user_id`. Stop on `owner_mismatch` or `flood_wait`. Treat `next_step` as explanatory output. An explicit `--account` with its YAML bypasses the selected profile. Selections via `profile add`, `profile use` and `profile disconnect` write local bindings or selection. `profile disconnect` keeps the session and Telegram authorization intact. Use the matching command's `--help` before proposing a change.

With no usable session, stay offline or point the user to `tgsh-open account login --help`. Public QR login requires their own app ID and API hash supplied privately to the CLI, a new destination and their interactive terminal. `account setup-tg --help` describes a separate flow for an installed `tg` and existing gotd/cli YAML. Keep sign-in and secrets under the user's control.

## Telegram preview and confirmation

> Show how to preview sending the exact text “Offline example” to Saved Messages for fictional owner 101 using account `example`. Stop after showing the preview. This is a documentation example.

These commands illustrate an online workflow. Consult `tgsh-open messages send --help` before using it. In a real authorized preview, `config` names the existing local YAML, `text_file` contains exactly the approved UTF-8 text, and `send_plan` names a new directory on a local Unix filesystem outside Git.

```bash
tgsh-open messages send --account example --config "$config" --expect-owner 101 \
  --peer-type user --peer-id 101 --plan "$send_plan" < "$text_file"
```

The preview checks the owner and dialog through Telegram and saves a local plan. It returns exit `0` with `status: "preview"`. Review `account`, `owner_user_id: "101"`, `peer: {"type":"user","id":"101"}`, `saved_messages: true`, `text` and `confirmation`. Show the exact text and target to the user. For this preview-only request, wait for an explicit instruction to send that text to that target. An earlier explicit send request covering the same account, owner, recipient and text already supplies consent.

For confirmation, read `confirmation` from the local preview result into `confirmation`. Keep the same plan directory and target. The following command performs the send once that exact mutation is authorized.

```bash
tgsh-open messages send --account example --config "$config" --expect-owner 101 \
  --peer-type user --peer-id 101 --plan "$send_plan" --confirm "$confirmation"
```

This value is a local plan digest. The agent reads it locally without asking the user to share any hash or credentials. Verify `status: "confirmed"` and `message_id`. Exit `2` means `uncertain`, exit `1` means refusal or error. Stop on uncertainty, mismatch, interruption or FloodWait and report the evidence. Keep the plan intact. A repeated confirmation after an attempt only checks its result, but any follow-up check must be requested or approved. Never automatically retry or make a new plan to resend an ambiguous message. This command supports one private user dialog and one text of up to 4096 UTF-8 characters.
