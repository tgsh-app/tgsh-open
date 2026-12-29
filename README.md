# tgsh-open

**English** · [Русский](README.ru.md)

**tgsh-open** is an open-source CLI for saving Telegram history and attachments, searching local archives, and comparing chat lists from your user accounts. It also reads recent messages and supports specific message, folder and membership changes with preview and confirmation. See [the limits](#what-works-today) before using it with your account.

tgsh-open is developed independently by the [project contributors](https://github.com/tgsh-app/tgsh-open), with its own name and branding, without the official Telegram logo. It is not an official Telegram app and has no Telegram endorsement. Network commands use the **Telegram API** and are part of the Telegram ecosystem. Use is subject to the [Telegram API terms](https://core.telegram.org/api/terms), including §§2.1–2.4.

Local inventories, archive import, search, context, extraction, export and PDF indexing work with files on your computer. `collect`, `folders collect/edit`, `messages`, `membership` and `archive fetch/backfill/update/update-folder` connect to Telegram. [`archive execute --online`](docs/reference/README.md#execute-a-single-channel-plan) opens a session only for eligible work. [`archive plan`](docs/reference/README.md#plan-one-channel-offline) and `archive update-folder --plan` stay offline. Help, version, account list, doctor and session profile commands stay local. Local diagnostics do not verify the current Telegram owner.

Channel support covers the documented reads, archiving and membership actions; this is not a full channel viewer. There is no dedicated display of sponsored messages. Takeout is not implemented.

[First offline result](#try-it-with-sample-data) · [Connect an account](#connect-your-own-account) · [Use an agent](#use-with-codex-or-claude-code) · [Command reference](docs/reference/README.md)

For scripts and agents: optional [count, exact keys and compact JSON](docs/reference/output.md) for offline inventory and archive searches. Existing output stays unchanged without the new flags.

## Install or build

**Have a candidate package?** Use the [platform, verification and installation guide](docs/release/README.md). Candidate targets are Linux amd64, Windows amd64 and macOS arm64/amd64. Packages need neither Go nor the SQLite CLI. Public release downloads are not guaranteed; the guide describes local candidate archives and their trusted checksums. Extracted packages contain a binary and `examples/`; their README is the release guide. Installer scripts, source examples and agent skills belong to the source checkout.

**Building from source?** Use Go 1.26 or later. Cloning and uncached dependencies need network access.

```bash
git clone https://github.com/tgsh-app/tgsh-open.git
cd tgsh-open
CGO_ENABLED=0 go build -trimpath -o tgsh-open ./cmd/tgsh-open
./tgsh-open --version
```

`--version` returns JSON: the release builder's version, otherwise the Go module version, otherwise `{"version":"dev"}` for a source build without either.

The Bash examples below run from the checkout root or, for the offline demo, the extracted package root, with `./tgsh-open` beside you. For an installed binary substitute its path or `tgsh-open` on `PATH`; on Windows use `tgsh-open.exe` and adapt shell syntax. Use a local filesystem with locking and hard links. Named time zones need system zoneinfo on Linux/macOS; Windows packages embed it.

## Try it with sample data

No Telegram account, credentials or network are needed after obtaining the binary and sample. In Bash with `mktemp` and `cmp`, import the synthetic export, find a message, then verify the extracted attachment byte for byte:

```bash
(
  set -eu
  umask 077
  demo=$(mktemp -d)
  sample=examples
  if [ -f docs/examples/archive-export/result.json ]; then
    sample=docs/examples/archive-export
  fi
  ./tgsh-open archive import --db "$demo/history.sqlite" --source desktop "$sample/result.json"
  ./tgsh-open archive search --db "$demo/history.sqlite" --channel 725 --query 'sample.txt' --kind document --limit 1
  ./tgsh-open archive extract --db "$demo/history.sqlite" --channel 725 --message 2 > "$demo/sample.txt"
  cmp "$sample/sample.txt" "$demo/sample.txt"
  printf 'Verified attachment: %s\n' "$demo/sample.txt"
)
```

Search returns one `matches` entry with `channel_id: 725`, `message_id: 2`, `filename_match.name: "sample.txt"` and `extractable: true`. Success means `cmp` exits 0 and the script prints `Verified attachment:` with the saved path. Keep that temporary directory to inspect the archive; remove it yourself when finished. If import fails, check the working directory, sample files, write access and hard-link support. Extraction needs a stored attachment, not just its filename.

Request context separately when you need the saved text. For this single-message sample, the command below returns `target.id: 2`, `target.text: "Offline example"` and empty `before`/`after`. Increase the neighbor counts only when the task needs them.

```bash
./tgsh-open archive context --db "$demo/history.sqlite" --channel 725 --message 2 --before 0 --after 0
```

Run it inside the same subshell above, or set `demo` to the saved temporary directory afterward.

To find and compare chats in the checkout's synthetic inventories, see [local inventory commands](docs/reference/README.md#read-saved-inventories).

## Connect your own account

The name **tgsh-open** identifies this CLI. Telegram associates the application name with the selected API `app_id`; it is separate from the device fields sent by tgsh-open: `device_model = tgsh-open (GOARCH)`, `system_version = GOOS`, `app_version =` the executable version, and language codes `en`. `GOARCH` and `GOOS` are the binary's architecture and OS (for example `amd64` and `linux`), not your account name or a detected OS release. The external `tg` client supplies its own identification settings.

QR login creates a new session with your application credentials; external `tg` login saves the selected label's session in its existing configuration; online commands with an existing session reuse that authorization. An application ID identifies an API application, not the Telegram user. A label or local session profile selects files and an expected owner; it does not sign in or switch the owner of a session. Publisher login availability is unconfirmed: `--publisher` alone supplies no credentials and is not a ready sign-in path.

Use one file-backed **user** session per selected account. A label such as `default` selects a session; a tgsh-open session profile saves a local binding to a label, YAML and expected owner. Bot-only sessions and macOS Keychain storage are unsupported. Signing in authorizes an existing Telegram account; it does not register a new one.

### Use an existing file-backed session

For an existing gotd/cli v0.12.1 session, discover the labels and check the chosen one locally:

```bash
./tgsh-open account list
./tgsh-open doctor --account default
```

Both commands read local files. The default YAML is `gotd/gotd.cli.yaml` in your user configuration directory; keep session files beside it. Add `--config FILE` to both commands for another YAML. `account list` may exit 0 while individual sessions need attention; `doctor` exits 0 only for `status: "ready"`. This checks local prerequisites, not Telegram authorization.

Read doctor's separate `privacy` diagnostics for YAML/session modes, owners and parent directories. `ready` can accompany a privacy `warning` or `unknown`; ACLs are not checked, and Windows/NTFS privacy remains unknown. `telegram_owner: "not_checked"` requires `account connect --online` to verify. No paths are disclosed or permissions changed. [Privacy report details](docs/reference/README.md#use-an-existing-file-backed-session).

When ready to connect, use the same label, configuration and proxy. Replace the fictional `101` with your Telegram user ID:

```bash
./tgsh-open account connect --account default --online --expect-owner 101
```

Only `status: "verified"` exits 0 and returns `owner_user_id` as a decimal string. If you do not know the ID, omit `--expect-owner` for the identity check, check the returned owner, and use that ID afterward. Without `--online`, this command stays offline and exits 1 with `online_required` when local checks pass. [Account modes, proxy rules and recovery](docs/reference/README.md#connect-your-own-account).

### Sign in with a new QR session

You need your own [Telegram application ID and hash](https://core.telegram.org/api/obtaining_api_id), plus the official Telegram app already signed in. Prepare a private JSON file with integer `app_id`, string `app_hash` and, for two-step verification, string `password`. Use mode `0600` on Unix or a user-only Windows ACL. Keep credentials out of arguments, history and transcripts.

```bash
cfg="$HOME/.tgsh-open-personal/account.yaml"
./tgsh-open account login --online --config "$cfg" < "$HOME/telegram-app.json"
./tgsh-open doctor --account default --config "$cfg"
```

The destination directory must be new, even if an existing one is empty; its parent must exist. Keep stderr on an ANSI/Unicode terminal large enough for the notice and entire QR. In Telegram open **Settings → Devices → Link Desktop Device** and scan the QR with the intended account. The attempt has a three-minute budget; Ctrl+C cancels it. Success returns `status: "created"`, `account: "default"` and verified `owner_user_id`. Optionally pass `--expect-owner ID` to require a known owner.

The new private directory holds YAML with your application pair and the session file; the optional password is not saved. Keep them together outside repositories and shared storage, and remove temporary credential input. `--publisher` works only in a build configured with embedded credentials; their availability is not promised. A valid personal pair takes priority. If login fails after scanning, inspect Telegram **Devices** and terminate any new authorization; inspect leftover local files before retrying. [Full QR requirements and cleanup](docs/reference/README.md#sign-in-with-a-new-qr-session).

Already have an installed `tg` and its YAML? Start with the offline [`account setup-tg` check](docs/reference/README.md#set-up-with-an-installed-tg). It supports gotd/cli v0.12.1 and one configured label; a login needs explicit `--login`, a trusted executable and a terminal. For scripts and agents, use an existing session: [noninteractive checks](docs/reference/README.md#check-a-session-from-a-script) and [local session profiles](docs/reference/README.md#switch-local-session-profiles).

## Save your own chat list

After verifying the owner, save a private inventory. Replace `101` and, if needed, add `--config FILE` for your YAML, including one created by QR login:

```bash
(
  umask 077
  mkdir -p var
  ./tgsh-open collect --account default --expect-owner 101 > var/chats-default.json
)
```

`collect` connects to Telegram. Exit 0 means the main and archived lists are complete, 2 means a saved partial list, and 1 means failure. Partial lists can omit accessible chats. Keep separate files for different accounts; [search and compare](docs/reference/README.md#read-saved-inventories) them offline.

Already imported several lists into SQLite? [View a chat list at a given time](docs/reference/inventory-at.md) offline.

For saved custom folders as well, use the [offline account overview](docs/reference/account-overview.md). Start with a short summary, select a folder by ID, or write a complete reconciliation file directly:

```bash
./tgsh-open db overview --db var/inventory.sqlite --profile demo
./tgsh-open db overview --db var/inventory.sqlite --profile demo --output compact --folder 2 --limit 5
./tgsh-open db overview --db var/inventory.sqlite --profile demo --output full > var/overview.json
```

The examples are fictional. Reads leave the database unchanged. Inventory and folders can have different observation times; unavailable evidence stays unknown. Full output forbids filters and limits.

## Keep an archive up to date

After account setup, [fetch history](docs/reference/README.md#archive-public-channel-history-offline) to create a separate archive. Then use [`archive update`](docs/reference/README.md#update-an-existing-archive-after-a-pause) to fill unconfirmed days in an existing archive. For example, replace the public broadcast username and owner below and add `--config FILE` when needed:

```bash
mkdir -p var
./tgsh-open archive fetch --db var/history.sqlite --account default --expect-owner 101 \
  --channel @PUBLIC_USERNAME --from 2026-01-01 --to 2026-01-02 --timezone UTC
./tgsh-open archive update --db var/history.sqlite --account default --expect-owner 101 \
  --channel @PUBLIC_USERNAME --from 2026-01-01 --to 2026-01-07 --timezone UTC
```

Both commands connect to Telegram. Check `remaining` and the exit code: update exits 2 when days remain unconfirmed, stops on FloodWait, and can be resumed with the same command after the reported wait. It skips confirmed days; use `fetch` explicitly to recheck later edits. Current/future days and missing or unsupported attachments cannot confirm full coverage. For a saved folder, [inspect an offline plan before updating](docs/reference/README.md#update-archives-for-a-saved-folder); use `summary.status == "complete"` to check full coverage.

To inspect a past observation, open [folder snapshot history](docs/reference/folder-history.md). Back up the inventory database before the first write with this version.

Explain saved membership and gaps offline with `tgsh-open folders explain --db inventory.sqlite --profile example --folder 2`. Add `--peer-type user --peer-id 8` for one exact chat, or `--at` for a saved instant. See [folder explanations](docs/reference/folder-explain.md) for exclusions and unknown evidence.

Explicit `--format-version 2` enables [C1 explanation from retained O1 facts](docs/reference/folder-evidence.md); overview also requires `--output full`. Existing output remains the default.

Compare two saved folder observations with `tgsh-open folders diff --db inventory.sqlite --profile example --from 2026-12-01T10:00:00.000000123Z --to 2026-12-02T10:00:00.000000123Z`. These times are fictional: choose exact `observed_at` values from `folders snapshots`. The [folder diff reference](docs/reference/folder-diff.md) separates renames, positions, ordered pins and rules from observed composition. Stable unread rules can change composition; partial samples do not prove arrival or disappearance.

## Update the executable

Stop running commands and scheduled jobs. Keep the old binary and [back up SQLite databases](docs/release/README.md#back-up-and-restore-your-sqlite-databases), then try the new binary on restored copies. A write may migrate a database; executable rollback alone does not undo that migration.

For a local package, repeat the [verified install procedure](docs/release/README.md#install-update-and-roll-back-a-local-package) with the new archive and trusted checksum; it also describes rollback and the manual macOS flow. For source, select the intended revision in your checkout and repeat the build above. Check `--version` and repeat the offline demo with a fresh temporary database before using your data.

## What works today

- Local JSON inventories, SQLite archives, text/filename search and attachment extraction work offline. Imports support individual public-channel Desktop exports and the documented gotd format, not arbitrary Telegram export layouts.
- Typed `archive fetch` supports accessible channels, groups and ordinary private cloud dialogs. `archive update` and `update-folder` support channels/groups, not private user dialogs. Basic groups need a separate archive per owner. Secret Chats, private Desktop imports, private `archive export` and private `backfill` are unsupported.
- Archiving stores plain text, the largest downloadable photo and the primary document, up to 64 MiB per file; unsupported or unavailable media leave coverage open. PDF text indexing needs Poppler `pdftotext`; image-only scans need OCR, which is not provided.
- `messages recent` reads at most 100 entries. Sending/editing covers one plain-text message in a private dialog, including Saved Messages. Folder edits and membership changes have specific restrictions and require reviewed plans and confirmation; see the [reference](docs/reference/README.md). These plan-based writes require the documented local Unix filesystem conditions.

## Privacy and errors

Local commands work with your files; online commands contact Telegram using the selected account and, when configured, proxy. Read operations such as `collect` and `archive fetch` connect without an `--online` flag; use that flag only for the account commands that support it. Session files grant account access. YAML, inventories, archives, plans and backups may contain credentials, IDs, private text, files or invite links. Store them privately outside public repositories; local storage does not provide encryption. `var/` is gitignored in the checkout, which does not make it safe to share.

Read exit codes together with JSON status; use `next_step` where provided and stderr for diagnostics. Run `doctor` with the same account/configuration/proxy after session errors. For `owner_mismatch`, check the selected owner before retrying. For timeout/connection errors, check network and proxy reachability; for FloodWait, wait the reported interval. On an uncertain write, keep the original plan and repeat its confirmation to check the outcome; review the command's recovery steps before creating another plan. [Detailed account errors](docs/reference/README.md#use-an-existing-file-backed-session) · [Archive coverage and interrupted attempts](docs/reference/README.md#check-which-dates-are-covered).

## Use with Codex or Claude Code

tgsh-open runs on your computer. Online commands connect to Telegram. tgsh-open itself does not send your messages, files or archive to AI providers.

If you run commands through an external AI agent such as Codex or Claude Code, it may send parameters, search results, messages, surrounding messages, chat metadata, errors, PDF excerpts or attachments and other files it opens to its provider. Tool results may reach the provider before the agent answers. Check the agent's settings and file access; local search does not guarantee that the agent runs locally. Retrieve only what the task requires, within the chosen account, source and time range.

Your request authorizes that action within its scope; it does not establish other participants' consent or rights to process their data for AI. Consider confidentiality, the rights of other participants and [§1.5 of the Telegram API terms](https://core.telegram.org/api/terms), including the [content licensing terms](https://telegram.org/tos/content-licensing). A local model does not automatically exempt processing from these terms.

Try the bundled fictional examples first. To keep content under your control, ask for a command template with placeholders and run it yourself without giving the agent the output or access to the archive. Enter secrets yourself in a terminal you control: never send an agent application hashes, QR codes, login codes, passwords, sessions, or credentials in settings or proxy URLs.

From the source checkout, manually copy the whole [`skills/tgsh-open`](skills/tgsh-open/SKILL.md) directory to your agent's skill directory. Keep an existing installed copy if present. Start a new agent session in the checkout with a ready binary on `PATH` or at `./tgsh-open`.

| Agent | Destination | Invoke in chat |
| --- | --- | --- |
| Codex | `~/.agents/skills/tgsh-open` | `$tgsh-open` |
| Claude Code | `~/.claude/skills/tgsh-open` | `/tgsh-open` |

> Search the bundled `docs/contracts/inventory-v1/examples/a-complete.json` for the title «Клуб». Use only local reads and report the matching folder and typed peer ID.

Expected: `main`, `peer_type: "chat"`, `peer_id: "733"`. [Agent examples](skills/tgsh-open/references/examples.md) cover folder archives, PDFs and account selection. The skill uses the CLI's existing limits and permissions. Review plans before authorizing writes. Keep session files, application secrets and private output out of chat and agent logs; what you share with an agent is also subject to that agent's data handling.

## Command reference

The [complete command reference](docs/reference/README.md) contains account modes, flags, JSON fields, exit codes, command limits and recovery steps. Run `./tgsh-open --help`, `./tgsh-open archive --help` or `./tgsh-open archive search --help` for CLI help.

[Inventory v1](docs/contracts/inventory-v1/README.md) · [Incremental archive contract](docs/contracts/archive-incremental-v1/README.md) · [Release guide](docs/release/README.md) · [MIT license](LICENSE)

<details>
<summary>Links to moved sections</summary>

- <a id="check-a-session-from-a-script"></a>[Check a session from a script](docs/reference/README.md#check-a-session-from-a-script)
- <a id="set-up-with-an-installed-tg"></a>[Set up with an installed tg](docs/reference/README.md#set-up-with-an-installed-tg)
- <a id="switch-local-session-profiles"></a>[Switch local session profiles](docs/reference/README.md#switch-local-session-profiles)
- <a id="import-and-read-chat-lists-in-sqlite"></a>[Import and read chat lists in SQLite](docs/reference/README.md#import-and-read-chat-lists-in-sqlite)
- <a id="compare-saved-snapshots"></a>[Compare saved snapshots](docs/reference/README.md#compare-saved-snapshots)
- <a id="collect-custom-telegram-folders"></a>[Collect custom Telegram folders](docs/reference/README.md#collect-custom-telegram-folders)
- <a id="edit-one-chat-in-a-custom-folder"></a>[Edit one chat in a custom folder](docs/reference/README.md#edit-one-chat-in-a-custom-folder)
- <a id="read-recent-messages"></a>[Read recent messages](docs/reference/README.md#read-recent-messages)
- <a id="send-one-text-message"></a>[Send one text message](docs/reference/README.md#send-one-text-message)
- <a id="edit-one-text-message"></a>[Edit one text message](docs/reference/README.md#edit-one-text-message)
- <a id="join-one-channel-or-group"></a>[Join one channel or group](docs/reference/README.md#join-one-channel-or-group)
- <a id="join-by-private-invitation"></a>[Join by private invitation](docs/reference/README.md#join-by-private-invitation)
- <a id="verify-with-the-official-app-and-sqlite"></a>[Verify with the official app and SQLite](docs/reference/README.md#verify-with-the-official-app-and-sqlite)
- <a id="leave-one-channel-or-group"></a>[Leave one channel or group](docs/reference/README.md#leave-one-channel-or-group)
- <a id="archive-public-channel-history-offline"></a>[Archive public channel history offline](docs/reference/README.md#archive-public-channel-history-offline)
- <a id="fetch-by-saved-peer-id"></a>[Fetch by saved peer ID](docs/reference/README.md#fetch-by-saved-peer-id)
- <a id="archive-a-private-dialog"></a>[Archive a private dialog](docs/reference/README.md#archive-a-private-dialog)
- <a id="read-albums-and-recover-selected-files"></a>[Read albums and recover selected files](docs/reference/README.md#read-albums-and-recover-selected-files)
- <a id="import-and-read-local-exports"></a>[Import and read local exports](docs/reference/README.md#import-and-read-local-exports)
- <a id="check-which-dates-are-covered"></a>[Check which dates are covered](docs/reference/README.md#check-which-dates-are-covered)
- <a id="update-an-existing-archive-after-a-pause"></a>[Update an existing archive after a pause](docs/reference/README.md#update-an-existing-archive-after-a-pause)
- <a id="update-archives-for-a-saved-folder"></a>[Update archives for a saved folder](docs/reference/README.md#update-archives-for-a-saved-folder)
- <a id="find-a-post-and-save-its-attachment"></a>[Find a post and save its attachment](docs/reference/README.md#find-a-post-and-save-its-attachment)
- <a id="find-a-phrase-inside-a-saved-pdf"></a>[Find a phrase inside a saved PDF](docs/reference/README.md#find-a-phrase-inside-a-saved-pdf)
- <a id="read-archived-messages-from-a-local-knowledge-base"></a>[Read archived messages from a local knowledge base](docs/reference/README.md#read-archived-messages-from-a-local-knowledge-base)
- <a id="check-whether-the-list-is-complete"></a>[Check whether the list is complete](docs/reference/README.md#check-whether-the-list-is-complete)
- <a id="format-and-license"></a>[Format and license](docs/reference/README.md#format-and-license)

</details>

### Continue a saved archive assignment

`assignment` saves one goal locally in a new private directory. Supply the
independently verified owner and public channel IDs, the session label, the
dates and the time zone in advance and repeat the same values on every
invocation. For files you can repeat `--type photo` and `--type document` in the
same order. This scenario accepts no separate file list. An example with
invented IDs:

```sh
tgsh-open assignment create --dir ./task --db ./archive.sqlite --account sample --expect-owner 101 --channel-id 725 --from 2026-01-01 --to 2026-01-02 --timezone UTC
tgsh-open assignment inspect --dir ./task --db ./archive.sqlite --account sample --expect-owner 101 --channel-id 725 --from 2026-01-01 --to 2026-01-02 --timezone UTC
tgsh-open assignment continue --dir ./task --db ./archive.sqlite --account sample --expect-owner 101 --channel-id 725 --from 2026-01-01 --to 2026-01-02 --timezone UTC --channel sample_channel --config ./gotd.yaml
tgsh-open assignment cancel --dir ./task --db ./archive.sqlite --account sample --expect-owner 101 --channel-id 725 --from 2026-01-01 --to 2026-01-02 --timezone UTC
```

`inspect` shows a local snapshot and does not verify the current Telegram
session. `continue` runs the ordinary `archive update` after verifying the owner
and the allowed channel before writing. The JSON holds the state before and
after plus an available partial update report; on FloodWait the run stops with
its reason and already confirmed progress is preserved. A repeat run skips
confirmed days. Cancellation is recorded locally. The assignment directory and
its output hold private metadata; do not move the directory while an executor
works.

`continue` and `cancel` hold an exclusive lock of the assignment directory from
the entry check through update, reconciliation and the final state write: a
second process is refused with `assignment blocked by competitor` and changes
nothing, and a crashed holder releases the lock with its process so the next
process continues safely from the saved progress. An old `claim.json` is never
taken over, even with an expired heartbeat. A renamed, replaced or copied
assignment directory is refused with `assignment directory changed while
locking`, and no write reaches the substituted path. On Windows the lock is an
exclusive NTFS lock of the private `.assignment-lock` file inside the directory
and needs a local NTFS volume; on Unix it is a kernel lock on the directory
itself.
