# Command reference

Optional [output volume controls](output.md): `--output count|keys|compact`, `--limit`, `--snippet-chars` for offline inventory and archive searches.

**English** · [Русский](README.ru.md) · [Getting started](../../README.md)

Detailed behavior, examples, output fields and recovery steps for the current CLI. Run checkout examples from the repository root with an existing `./tgsh-open` binary. Paths such as `docs/contracts/` and `skills/` belong to the checkout; an extracted release package has `examples/` instead and does not include the skill. For an installed executable, substitute its path or `tgsh-open` on `PATH`. Bash examples use a POSIX environment unless a narrower requirement is stated.

tgsh-open is developed independently by the [project contributors](https://github.com/tgsh-app/tgsh-open), with its own name and branding, without the official Telegram logo. It is not an official Telegram app and has no Telegram endorsement. Network commands use the **Telegram API** and are part of the Telegram ecosystem. Use is subject to the [Telegram API terms](https://core.telegram.org/api/terms), including §§2.1–2.4.

Local inventories, archive import, search, context, extraction, export and PDF indexing work with files on your computer. `collect`, `folders collect/edit`, `messages`, `membership` and `archive fetch/backfill/update/update-folder` connect to Telegram. [`archive execute --online`](#execute-a-single-channel-plan) opens a session only for eligible work. [`archive plan`](#plan-one-channel-offline) and `archive update-folder --plan` stay offline. Help, version, account list, doctor and session profile commands stay local. Local diagnostics do not verify the current Telegram owner.

Channel support covers the documented reads, archiving and membership actions; this is not a full channel viewer. There is no dedicated display of sponsored messages. Takeout is not implemented.

## Find a command

Run `./tgsh-open --help` for all commands, `./tgsh-open archive --help` for a group, or `./tgsh-open archive search --help` for one command. Put flags before positional filenames. Results are JSON except help, the default `db overview` text summary and `archive extract` (raw bytes); errors normally go to stderr. Account preflight and connect return JSON status reports. Exit codes are command-specific below.

| Task | Commands and details |
| --- | --- |
| Check the executable | `--version`: release builder version, otherwise Go module version, otherwise `{"version":"dev"}`; see [installation and updates](../../README.md#install-or-build). |
| Select or create a session | [`account list`, `doctor`, `account connect`, `account login`, `account setup-tg`](#connect-your-own-account) |
| Name a session locally | [`profile add`, `list`, `use`, `disconnect`](#switch-local-session-profiles) |
| Save and read inventories | [`collect`](#save-your-own-chat-list); [`list`, `search`, `compare`](#read-saved-inventories) |
| Store and compare snapshots | [`db import`, `show`, `snapshots`, `compare`, `diff`](#import-and-read-chat-lists-in-sqlite) |
| Inspect and change folders | [`folders collect`, `show`, `edit`](#collect-custom-telegram-folders) |
| Explain saved folder membership and gaps offline | [`folders explain`](folder-explain.md): rules, references, exclusions, unknown facts and exact chat selection. |
| Compare two saved folder observations offline | [`folders diff`](folder-diff.md): exact times in one profile, definition changes, ordered pins and observed composition with partial evidence kept unknown. |
| Read and change messages | [`messages recent`](#read-recent-messages), [`send`](#send-one-text-message), [`edit`](#edit-one-text-message) |
| Change participation | [`membership join`, `join-invite`](#join-one-channel-or-group), [`leave`](#leave-one-channel-or-group) |
| Populate an archive | [`archive fetch`, `backfill`, `import`](#archive-public-channel-history-offline) |
| Check and refresh history | [`archive coverage`](#check-which-dates-are-covered), [`plan`](#plan-one-channel-offline), [`update`](#update-an-existing-archive-after-a-pause), [`update-folder`](#update-archives-for-a-saved-folder) |
| Save and continue an assignment | [`assignment create`, `inspect`, `continue`, `cancel`](#continue-a-saved-archive-assignment) |
| Read local history and files | [`archive show`](#import-and-read-local-exports), [`search`, `context`, `extract`](#find-a-post-and-save-its-attachment), [`index-pdf`, `search-pdf`](#find-a-phrase-inside-a-saved-pdf) |
| Export observations | [`archive export`, `export-incremental`](#read-archived-messages-from-a-local-knowledge-base) |

## Read saved inventories

These commands read local JSON without a session or network. The examples are synthetic checkout data.

```bash
examples=docs/contracts/inventory-v1/examples
./tgsh-open list "$examples/a-complete.json"
./tgsh-open search --title 'Клуб' "$examples/a-complete.json"
./tgsh-open search --id 733 "$examples/a-complete.json"
./tgsh-open compare "$examples/a-complete.json" "$examples/b-complete.json"
```

Title search finds `main`, `peer_type: "chat"`, `peer_id: "733"`. Use exactly one of `--title SUBSTRING` or `--id ID`. IDs can occur in different peer types. Comparison matches by type and ID: `common` has one shared channel; `only_first` and `only_second` have two peers each. Partial snapshots can leave absence unknown; read completeness before treating a missing peer as absent. See the [Inventory v1 contract](../contracts/inventory-v1/README.md).

## Connect your own account

The name **tgsh-open** identifies this CLI. Telegram associates the application name with the selected API `app_id`; it is separate from the device fields sent by tgsh-open: `device_model = tgsh-open (GOARCH)`, `system_version = GOOS`, `app_version =` the executable version, and language codes `en`. `GOARCH` and `GOOS` are the binary's architecture and OS (for example `amd64` and `linux`), not your account name or a detected OS release. The external `tg` client supplies its own identification settings.

QR login creates a new session with your application credentials; external `tg` login saves the selected label's session in its existing configuration; online commands with an existing session reuse that authorization. An application ID identifies an API application, not the Telegram user. A label or local session profile selects files and an expected owner; it does not sign in or switch the owner of a session. Publisher login availability is unconfirmed: `--publisher` alone supplies no credentials and is not a ready sign-in path.

- **Already have a file-backed gotd/cli user session?** Run `account list` and `doctor` first. Use `account connect --online` when you want to verify the owner, and optionally save the verified binding with `profile add`.
- **Need a session?** Use [QR login with your own application credentials](#sign-in-with-a-new-qr-session), or start with an [offline setup check for an installed tg](#set-up-with-an-installed-tg) if you already have its YAML. Both sign-in flows require a terminal and an explicit flag that allows network access.
- **Running a script or agent?** Use [offline checks with an existing session](#check-a-session-from-a-script) or [try the bundled sample data](../../README.md#try-it-with-sample-data) without a Telegram account.

### Sign in with a new QR session

Get your own [Telegram application credentials](https://core.telegram.org/api/obtaining_api_id). You also need the official Telegram app already signed in to the account you want to use.

Prepare one JSON object (at most 4096 bytes) with a positive 32-bit integer `app_id` and a 32-character hexadecimal string `app_hash`. Unknown fields are rejected. If you use Telegram two-step verification, include the cloud password as a JSON string named `password`. Feed the JSON through a private file or a pipe from a trusted secret source. Keep a file readable only by you (`0600` on Unix, a user-only ACL on Windows), and keep credentials out of shell arguments, shell history and terminal transcripts.

```bash
cfg="$HOME/.tgsh-open-personal/account.yaml"
./tgsh-open account login --online --config "$cfg" < "$HOME/telegram-app.json"
```

Choose a new directory inside a parent you control. The parent must already exist, and the filesystem must support hard links. The command creates a private directory (`0700` on Unix, an ACL for the current Windows user) and the two private files (`0600` on Unix, inheriting the directory ACL on Windows). An existing destination directory is refused, even if empty. On Windows use a filesystem with persistent ACLs, such as NTFS. For file redirection, run the command in `cmd.exe` if your shell does not support redirecting stdin.

Keep stderr attached to an interactive terminal with ANSI and Unicode support and enough space for the notice and entire QR code. In Telegram, open **Settings → Devices → Link Desktop Device** and scan the code. The code refreshes when it expires. The command has a three-minute budget, and Ctrl+C cancels it. If you already know the Telegram user ID, pass `--expect-owner ID` to require a match. Otherwise, scan with the intended account and check the returned `owner_user_id`. The command verifies the user in Telegram before saving the session and prints JSON with `status: "created"`, `account: "default"`, and the verified ID.

Personal sign-in saves your application pair in the new YAML. Keep the YAML and session file together, outside repositories and shared storage. The optional password is used only for sign-in and is never saved to YAML. Remove any temporary credentials file you prepared as input. Native QR sign-in works without installing `tg`.

Public builds require your own application pair. The `--publisher` option can select embedded credentials in a build configured with them; their availability is not promised. In such a build it accepts `{}` or password-only JSON. Supplying either application field requires a complete valid personal pair, which always takes precedence. [Private candidate build](../release/README.md#build-a-private-publisher-candidate)

Login connects directly when `TG_PROXY` is unset or empty. To use a SOCKS proxy, set `TG_PROXY` to a `socks5://` or `socks5h://` URL with a host and numeric port. An invalid setting stops login before it connects or creates the destination. With a valid setting, all connection attempts use that proxy. The saved YAML omits the supplied proxy details. Keep `TG_PROXY` set for subsequent online commands that need the proxy, such as `account connect --online` and `collect`.

To check the saved session and optionally give it a local profile name, substitute the returned ID below for the fictional `101`.

```bash
./tgsh-open doctor --account default --config "$cfg"
./tgsh-open account connect --account default --config "$cfg" --online --expect-owner 101
./tgsh-open profile add personal --account default --config "$cfg" --expect-owner 101
```

The login command rolls back its local files on a normal failure. If it fails or is interrupted after you scan the code, review **Settings → Devices** in Telegram and terminate the new authorization if it appeared. A forced stop can leave part of the newly created directory on disk. Check it before removing its contents or choose a fresh destination for a retry.

### Use an existing file-backed session

If you already have a file-backed user session from gotd/cli v0.12.1, list its labels, then pass the label you want to `doctor`.

```bash
./tgsh-open account list
./tgsh-open doctor --account default
```

Both commands only read local files. They look for `gotd/gotd.cli.yaml` in the user configuration directory. For a different YAML file, pass `--config FILE` to both commands. Keep the session files beside the YAML.

`account list` returns `default` for the top-level YAML profile, followed by safe named labels in lexical order. The list exits `0` with `status: "ok"` even when individual sessions need attention. Invalid arguments and configuration errors exit `1` with an empty `accounts` array.

```json
{"status":"ok","accounts":[{"label":"default","status":"ready"},{"label":"example","status":"session_missing"}]}
```

`doctor` returns `status` and `next_step` for the chosen label. It exits `0` for `ready` and `1` when the usability check needs attention. These existing fields and exit meanings are unchanged: they check the session format, application ID and syntax of the selected proxy. Read the additive `privacy` and `telegram_owner` fields separately. Proxy reachability and Telegram authorization require an online check.

After session selection, `telegram_owner` is always `not_checked`, including for saved profiles. `ready` confirms local usability only; it does not confirm private storage or the Telegram owner. Invalid arguments or profile selection failures retain the original two-field report.

`privacy` contains `status`, separate `config` (YAML) and `session` reports, and a `next_step` for manual review. Its status is `warning` if either file has a mode or ownership warning, otherwise `unknown`. A warning does not change the top-level status or exit code. Each file report includes:

| Field | Meaning |
| --- | --- |
| `mode`, `parent_mode` | File and immediate parent permission bits as octal strings; omitted on unchecked platforms or unavailable metadata. |
| `owner`, `parent_owner` | `current_user`, `other_user`, or `unknown`, relative to the effective OS user; no names or IDs are returned. |
| `mode_reachability` | `restricted_by_parent` when a current-user-owned directory along the inspected path has no group/other search bits; `not_restricted_by_parent` when no such barrier was found; `unknown` for incomplete metadata, uncertain ownership or symlinks. This describes mode bits along this path, not actual access. |
| `acl` | Always `not_checked`. POSIX ACLs and Windows DACLs are not inspected. |
| `status`, `diagnostics` | `warning` or `unknown`, with fixed diagnostic codes described below. |

For files and parent directories owned by the current user, with complete Unix metadata and no other restrictive ancestor or symlink:

| File mode | Parent mode | File privacy status | `mode_reachability` |
| --- | --- | --- | --- |
| `0600` | `0700` | `unknown` | `restricted_by_parent` |
| `0644` | `0700` | `warning` | `restricted_by_parent` |
| `0600` | `0755` | `unknown` | `not_restricted_by_parent` |
| `0644` | `0755` | `warning` | `not_restricted_by_parent` |

Broad file permissions produce `file_group_or_other_permissions` even behind a private parent. That warning does not establish that another user can reach the file. `file_owner_mismatch` and `parent_owner_mismatch` flag different owners. All ancestors are inspected: `directory_owner_mismatch` flags owners other than the current user or system root, and `directory_group_or_other_writable` flags group/other write bits without the sticky bit. Sticky directories protect existing entries; their write bits alone do not trigger this warning.

`acl_unchecked`, `platform_unchecked`, `owner_unchecked`, `symlink_unchecked` and `metadata_unavailable` describe gaps. Even `0600` inside `0700` remains `unknown` because ACLs and other access mechanisms have not been verified. On Windows, including NTFS, mode and owner checks are unsupported and privacy is `unknown`; Go's mode bits do not establish DACL protection. These are metadata snapshots of the selected path, not a check of other hard links, backups, privileged access or later changes. Review ownership, file and directory permissions and ACLs locally. `doctor` does not print paths or change permissions.

Use `account connect` for a single read-only identity check with Telegram. Pass the gotd/cli label explicitly or use a [local session profile](#switch-local-session-profiles). Add `--online` to allow the request and optionally pass the expected Telegram user ID in positive decimal form. The example uses a fictional ID.

```bash
./tgsh-open account connect --account default --online --expect-owner 101
```

Without `--online`, successful local checks return `online_required`. The online check has a one-minute network budget and uses the existing user session file in memory. It leaves the configuration and session file intact and performs no sign-in, account writes, or chat reads. Use `--config FILE` for a different configuration.

The JSON result contains `status` and `next_step`. Only `verified` exits `0` and includes `owner_user_id` as a decimal string. Use that ID with `--expect-owner` when you [save your own chat list](#save-your-own-chat-list). A mismatch returns `owner_mismatch` and omits the actual ID. All other results exit `1`.

- `invalid_arguments`, `invalid_account`, and `account_unknown` indicate input or label errors.
- `config_missing`, `config_empty`, `config_unreadable`, and `config_invalid` distinguish configuration problems. Missing or unusable local sessions return `session_missing`, `session_unreadable`, `session_invalid`, or `session_unsupported`. Bot-only and macOS Keychain sessions are unsupported.
- `app_id_invalid` and `proxy_invalid` identify local application ID and SOCKS5 configuration errors.
- `session_revoked` indicates that Telegram rejected the session authorization. `flood_wait` includes `retry_after_seconds` and returns immediately. `timeout`, `interrupted`, and `connection_failed` cover other connection failures.

### Check a session from a script

`doctor` and `account connect` work without a terminal or stdin. Pass an explicit account and YAML or select a specific [session profile](#switch-local-session-profiles) so the command uses the intended session. These examples only read local files.

```bash
./tgsh-open doctor --account default --config ./example.yaml </dev/null
./tgsh-open account connect --session-profile personal </dev/null
```

Branch on the exit code and JSON `status`. Treat `next_step` as human-readable guidance. In particular, `online_required` exits `1` and means the offline preflight succeeded. Profile selection errors return `invalid_arguments` with guidance in the same JSON report. These reports omit proxy URLs, application secrets, session paths and raw errors. The verified owner ID is present only after a successful online identity check.

For both commands, proxy priority is an explicit `--proxy URL`, nonempty `TG_PROXY`, then `proxy` in the selected YAML account. An explicit `--proxy=` skips `TG_PROXY` and uses the YAML value. When no proxy is selected, an online check connects directly. A malformed selected setting returns `proxy_invalid` after the session and app ID checks pass, without falling back. Use the same options and environment for preflight and the separate online check. For a proxy that needs credentials, keep its URL in private configuration or inject it through the environment.

```bash
TG_PROXY=socks5h://proxy.example.invalid:1080 ./tgsh-open doctor --account default --config ./example.yaml
./tgsh-open doctor --account default --config ./example.yaml --proxy=
```

If `doctor` reports `ready` and an explicitly requested online check reports `timeout` or `connection_failed`, check whether the selected proxy or direct connection can reach Telegram. An unavailable or rejecting proxy causes a transport failure with the selected proxy still in effect.

### Set up with an installed tg

`account setup-tg` assists with one explicit label in an existing gotd/cli YAML. Start with a local dry run and choose a label from the configuration. These examples use a sample configuration path and label.

```bash
./tgsh-open account list --config ./example.yaml
./tgsh-open account setup-tg --account example --config ./example.yaml
```

Omit `--config` to use the usual gotd/cli configuration directory. The dry run reads local files and executable metadata. A locally ready session returns `ready` immediately and works even when `tg` is absent. Follow its guidance to run `account connect --online --expect-owner ID`, then `profile add` with the same account, configuration and expected user ID.

For a configured label with no user-session files, the assistant looks for `tg` on `PATH`. You can select an executable with `--tg ABSOLUTE_PATH`. Compatibility is pinned to Go build metadata with module `github.com/gotd/cli`, version `v0.12.1`, and main path `github.com/gotd/cli/cmd/tg`. The official binary has no `--version` or `version` command. The assistant reads metadata with `debug/buildinfo.ReadFile` and reports the supported version. Build metadata establishes compatibility. Choose a binary from a source you trust before allowing execution.

To request one foreground login, replace the sample executable path with the absolute path to your trusted binary and pass both `--tg` and `--login`.

```bash
./tgsh-open account setup-tg --account example --config ./example.yaml \
  --tg /path/to/trusted/tg --login
```

The child receives exactly three arguments, `--config=FILE`, `--account=LABEL`, and `login`. JSON `login_command` shows the executable and arguments as an array. Keep stdin and stderr attached to a terminal for the external client's QR and 2FA flow. Child stdout goes to the null device because `tg login` prints account data there. The child's environment keeps `TG_PROXY` for your routing and removes other `TG_*` variables and `DEBUG`. Application credentials and passwords belong in private configuration or the client's interactive input. The assistant accepts no credential flags.

`tg login` connects to Telegram, starts QR sign-in and can create a Telegram authorization and a local session file. The external client controls its own network requests and file writes. The assistant uses the existing YAML without initializing or rewriting it. Keep other clients using this configuration idle during login. Explicit login temporarily creates `.tgsh-open-setup-tg.lock` beside the YAML to serialize setup assistants. A forced stop can leave this lock. Inspect the session and active processes before removing a stale lock.

A new label means an account already configured in YAML with no user-session files for that label. Prepare a named account yourself before requesting login. `all`, bot login and macOS Keychain storage are unsupported. Existing valid, invalid or unreadable sessions, dangling session symlinks, and session files from a previous `app_id` block another login. Ctrl+C cancels the child. After cancellation or failure, inspect local files with another dry run and check Telegram **Settings → Devices** before deciding on a new attempt. Each invocation allows at most one child login attempt.

An external client can use its embedded application defaults to log in. `tgsh-open` still needs a positive application ID to read the resulting session. An unusable ID produces `app_id_invalid`, or `app_id_required: true` while preparing login, with instructions in `next_step`. If you already know the correct ID, supply it through `APP_ID` for `tgsh-open`, with `APP_HASH` when needed. Otherwise obtain your own application credentials and create a separate session and configuration. See `account login --help` for that flow. Changing `app_id` in existing YAML changes the expected session filename. The assistant reads credentials from YAML or `APP_ID`/`APP_HASH`. Embedded third-party application IDs and hashes stay private to the external client.

Exit `0` means `ready` or `login_available`. Other statuses exit `1`, including `tg_missing`, `tg_incompatible`, `trust_required`, `terminal_required`, `session_exists`, `login_locked`, `config_changed`, `login_failed`, `login_incomplete`, and `interrupted`. A successful child is followed by local session validation. Verify its owner separately with `account connect --online --expect-owner ID`.

The `TestSetupTG` tests use synthetic sessions, synthetic build metadata and the test executable as an offline fake child. With Go 1.26 and dependencies already cached, run the focused checks without downloading dependencies.

```bash
GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go test ./cmd/tgsh-open -run '^TestSetupTG'
```

## Switch local session profiles

A tgsh-open session profile gives a file-backed user session a local name. It stores the account label, an absolute path to the configuration YAML and the expected Telegram user ID as a positive decimal string. The YAML and session remain the source for credentials and proxy settings. `profile add` checks the local files. The expected owner is supplied by you and stays unverified until an online identity check.

These examples assume two existing gotd/cli labels and use fictional owner IDs. Replace the IDs and paths with your own. Omit `--config` to bind the usual gotd/cli YAML.

```bash
./tgsh-open profile add first --account default --config ./example.yaml --expect-owner 101
./tgsh-open profile add second --account other --config ./example.yaml --expect-owner 202
./tgsh-open profile list
./tgsh-open profile use first
./tgsh-open doctor
./tgsh-open doctor --session-profile second
./tgsh-open profile use second
./tgsh-open account connect --online
./tgsh-open profile disconnect second
```

[`archive execute --online`](#execute-a-single-channel-plan) requires a named profile and checks the archive label and owner against it.

For other commands an explicit `--account LABEL` uses the original flags and bypasses the profile file, including when that file is damaged. Without `--account`, `--session-profile NAME` selects a profile for one command and takes precedence over `profile use`. Commands that open a session and `doctor` use the current profile when neither selector is given. A selected profile supplies its account and YAML together. Use `--config` with `--account` to choose a different YAML. A supplied `--expect-owner` must match the selected binding, and online commands check the actual Telegram owner before writes.

Profiles are stored in `tgsh-open/profiles.yaml` under the OS user configuration directory. The file is replaced in the same directory on update. Unix uses a private directory and file, and Windows uses the ACLs inherited from the user configuration directory. A missing file starts with no profiles. A malformed file or unknown selected name stops selection with an error and no fallback. Restore a valid file to resume profile selection. If an interrupted update leaves an empty `profiles.lock` directory, remove that directory only after checking that no profile update is running.

`profile disconnect` removes only the named local binding. Disconnecting the current profile clears the selection. The archive, inventory, original session and Telegram authorization are left intact. Offline archive and inventory commands work with their existing arguments. In particular, `--profile` still names a SQLite inventory profile. An offline `archive update-folder --plan` or `messages send --cancel` uses its explicit account arguments or an explicit `--session-profile`.

## Import and read chat lists in SQLite

All `db` commands work offline with local files. The first import for each profile requires `--bind-owner` with the snapshot's `owner_user_id`. Each Telegram user ID can be bound to one profile per database. Later imports can omit the flag and must match the bound owner.

```bash
examples=docs/contracts/inventory-v1/examples
mkdir -p var
./tgsh-open db import --db var/inventory.sqlite --profile sample-a --bind-owner 101 "$examples/a-complete.json"
./tgsh-open db import --db var/inventory.sqlite --profile sample-b --bind-owner 202 "$examples/b-complete.json"
./tgsh-open db import --db var/inventory.sqlite --profile sample-a "$examples/a-partial.json"
./tgsh-open db show --db var/inventory.sqlite --profile sample-a
./tgsh-open db show --db var/inventory.sqlite --profile sample-b
```

For `sample-a`, `last_attempt` reports the latest finish time and `partial/read_error` for the archive. `last_complete` describes the earlier complete snapshot, and `dialogs` contains its three rows with their folders and typed IDs. A profile with only partial attempts has `last_complete: null` and `dialogs: null`. A complete empty list has `dialogs: []`. Rows describe what was visible to the account when collected. Membership and permissions require separate evidence.

`db import` returns JSON with the observation and a status of `published`, `partial`, `stale` (an older complete snapshot), or `replay` (the same file bytes). Each successful outcome exits with code `0`. Different bytes at the same finish instant for a profile cause an error. A complete snapshot can update the list if it is newer than the last complete snapshot, even after a more recent partial attempt. `db show` opens an existing database read-only. Errors go to stderr with exit code `1`.

For direct SQLite queries, use `SELECT * FROM dialogs WHERE profile = 'sample-a'` to read the current complete list. The `known_dialogs` table retains values by `(profile, peer_type, peer_id)` so optional fields can carry forward when a dialog returns to the list. IDs and unread counts are stored as text to preserve their exact values. `observations` stores the summaries of imported snapshots.

Databases from the schema v1 development build require reimporting the original snapshots into a new database path.

### Compare saved snapshots

After the imports above, compare the two profiles, select a partial attempt, or import a second complete snapshot for `sample-a` and see what changed.

```bash
./tgsh-open db snapshots --db var/inventory.sqlite --profile sample-a
./tgsh-open db compare --db var/inventory.sqlite --first sample-a --second sample-b
./tgsh-open db compare --db var/inventory.sqlite --first sample-a --second sample-b \
  --first-at 2026-12-10T10:00:10Z
./tgsh-open db import --db var/inventory.sqlite --profile sample-a "$examples/a-next.json"
./tgsh-open db diff --db var/inventory.sqlite --profile sample-a \
  --from 2026-12-10T09:00:10Z --to 2026-12-10T09:30:10Z
```

For an [inventory as of a given time](inventory-at.md), use `db show --as-of` with a UTC cutoff or `--at` with an exact finish time.

For an [offline account overview with custom folders](account-overview.md), inspect the summary, choose a numeric folder ID, or produce the whole reconciliation file:

```bash
./tgsh-open db overview --db var/inventory.sqlite --profile sample-a
./tgsh-open db overview --db var/inventory.sqlite --profile sample-a --output compact --folder 2 --limit 5
./tgsh-open db overview --db var/inventory.sqlite --profile sample-a --as-of 2026-12-10T12:00:00Z --output full > var/overview.json
```

Use an existing saved folder ID for the second command; the inventory input examples alone do not contain custom folders. The blocks share one read-only transaction but retain their independent observation times. Unknown and outside counts are separate. Full output rejects filters and limits; check exit 0 before reconciling.

`db snapshots` lists observations newest first. Copy their exact `finished_at` values into `--first-at` or `--second-at` to select either side of `db compare`. Each side defaults to its latest complete snapshot. The output shows each snapshot's profile, owner, source, times and folder completeness. Peers match by type and ID. `common` contains peers observed on both sides, and `only_first` and `only_second` require confirmed absence from the opposite side. Unobserved peers on a partial side appear in `unknown_in_first` or `unknown_in_second`.

`db diff` requires two complete snapshots in chronological order. In the example, `user:733` was added, `chat:733` disappeared, and two chats moved between `main` and `archive`.

The first successful write to an inventory database on v2, v3 or v4 upgrades it to v5. Back up the database first. Older binaries cannot open v5. Upgrading from v2/v3 keeps the last complete membership for each profile. Existing v4 history and any saved folder snapshot are preserved. Legacy summary-only entries have `membership_available: false`. Reimport the exact original file to recover its rows. New imports retain each snapshot's typed IDs and placements, including partial and older imports.

## Collect custom Telegram folders

```bash
mkdir -p var
./tgsh-open folders collect --db var/inventory.sqlite --profile personal --account personal
./tgsh-open folders show --db var/inventory.sqlite --profile personal
```

`collect` uses read-only Telegram calls to fetch ordinary and shared folder rules. It loads an [existing gotd/cli user session](#save-your-own-chat-list) into memory and skips the built-in All Chats view. Use `--config FILE`, `--proxy URL`, `--expect-owner ID`, or `--timeout DURATION` as needed. The proxy setting follows `--proxy`, `TG_PROXY`, then the account configuration. The network timeout defaults to five minutes. Collection verifies the session owner, binds an unused profile to that owner, and refuses a different owner for a bound profile.

`folders collect` uses the [safe collection error categories](#check-whether-the-list-is-complete). Identity and folder-rule read failures exit `1` without JSON on stdout. Incomplete main or archive reads save the available snapshot and exit `2`; a complete snapshot exits `0`. A disconnect after a snapshot is obtained is a warning and preserves the result. SQLite and stdout write failures exit `1`. Snapshot JSON retains the owner, folder and member IDs and other contract data; keep it private.

Both commands return the saved observation as JSON. It includes `observed_at`, each folder's ID and title, the ordered pins and explicit include and exclude rules, category and exclusion flags, and observed members with typed IDs and evidence. Exclusions win over pins and includes. A pin or include confirms membership when the dialog was observed. Dynamic membership uses the main and archive lists. Missing category, read, mute, or archive evidence can leave a folder `partial`. Membership reflects the dialog state observed by this client. For example, a folder filtered by unread state can differ from the view in another client. Account-wide notification defaults and temporary client UI state are outside the observation. See the [Telegram folder API](https://core.telegram.org/api/folders) and [Telegram Desktop's membership rules](https://github.com/telegramdesktop/tdesktop/blob/dev/Telegram/SourceFiles/data/data_chat_filters.cpp).

A `complete` folder with `members: []` is confirmed empty for that observation. A `partial` folder can have an empty member list and reports its reasons. A successful account with zero custom folders has `complete: true` and `folders: []`. Collection exits with `0` for complete, `2` for saved partial, or `1` on error. `folders show` works offline and exits with `0` for either saved status.

Each accepted folder snapshot is saved atomically. List [folder history](folder-history.md) with `folders snapshots` and pass the exact `observed_at` to `folders show --at`. Without the flag you get the latest snapshot, including a partial one. If a profile starts with folder collection, `db show` reports that it has no dialog inventory snapshot until the first `db import`.

Explain a saved folder with `tgsh-open folders explain --db inventory.sqlite --profile example --folder 2`. Use `--peer-type user --peer-id 8` for one chat and optional `--at` for an exact snapshot. The [offline explanation reference](folder-explain.md) distinguishes exclusions, known mismatches and missing evidence.

Explicit `--format-version 2` enables [C1 explanation from retained O1 facts](folder-evidence.md); overview also requires `--output full`. Existing output remains the default.

Compare two exact observations with `tgsh-open folders diff --db inventory.sqlite --profile example --from 2026-12-01T10:00:00.000000123Z --to 2026-12-02T10:00:00.000000123Z` (fictional times; select actual `observed_at` values with `folders snapshots`). The [folder diff reference](folder-diff.md) shows definition changes separately from composition: reordered pins are visible, and changing unread state under a stable rule is not a rule edit. Missing keys in partial samples remain unknown.

### Edit one chat in a custom folder

Use the exact ordinary folder ID from `folders collect` and the peer type and positive decimal ID from the same account's inventory. Choose an existing test folder and one public channel already present in the selected account's dialogs. For the workflow below, use an unpinned channel with no initial explicit inclusion or exclusion and keep another included chat in the test folder. Substitute your own IDs for the synthetic values. Create a private parent directory outside the checkout on a local Unix filesystem.

```bash
./tgsh-open folders edit --help
plan_root=$(mktemp -d /tmp/tgsh-folders.XXXXXXXXXX)
target=(--account personal --expect-owner 101 --folder 2 --peer-type channel --peer-id 1201)

./tgsh-open folders edit "${target[@]}" --action include --plan "$plan_root/include"
# Review the preview and paste its confirmation.
include_confirm='PASTE_INCLUDE_CONFIRMATION'
./tgsh-open folders edit "${target[@]}" --action include --plan "$plan_root/include" --confirm "$include_confirm"

./tgsh-open folders edit "${target[@]}" --action exclude --plan "$plan_root/exclude"
exclude_confirm='PASTE_EXCLUDE_CONFIRMATION'
./tgsh-open folders edit "${target[@]}" --action exclude --plan "$plan_root/exclude" --confirm "$exclude_confirm"

./tgsh-open folders edit "${target[@]}" --action restore --plan "$plan_root/restore" \
  --from-plan "$plan_root/include" --after-plan "$plan_root/exclude"
restore_confirm='PASTE_RESTORE_CONFIRMATION'
./tgsh-open folders edit "${target[@]}" --action restore --plan "$plan_root/restore" --confirm "$restore_confirm"
```

In each preview check the account label, verified owner, folder ID and title, typed peer, and the `before` and `expected` rules and membership. Save each plan directory intact. The plan holds the target's original list position and a fingerprint of the remaining filter, with access hashes kept in memory. An inclusion moves the peer out of the exclusion list, and an exclusion moves it out of the inclusion list. Restore takes the original rule and position from `--from-plan` and requires the current state to match the verified result of `--after-plan`. Omit `--after-plan` when undoing just the edit from `--from-plan`. The two source flags are needed only at preview. A restored `neither` follows the folder's current dynamic rules.

After each confirmation check `observed` for the target and `folder.members` for the freshly observed composition. In the official Telegram client, open the same folder and its settings after each step. Check that the channel is included, then excluded, and that following restore both explicit lists and the pins, title, and category and exclusion settings match the original. For a test folder with dynamic rules, check whether those rules currently admit the channel. Repeat one confirmation to verify the state again. The synthetic checks run offline with `go test ./internal/collector -run TestFolderEdit` and `go test ./cmd/tgsh-open -run TestFolderEdit`.

Exit codes are 0 for `preview`, `confirmed` or `already_current`, 1 for `conflict`, `refused` or a local error, and 2 for `uncertain`. A partial folder observation reports its reasons separately from the target membership check. The command checks for stale rules before the update and compares the complete selected filter with the expected result in a fresh read. Telegram's update has no version guard, so a change or deletion between the last check and the update can escape detection. Run the test with the folder idle in other clients. Repeating the same confirmation only reads, including after a lost reply or a FloodWait. A FloodWait can report `retry_after_seconds`.

The command edits ordinary folders and requires the peer to be resolvable in the selected account's main or archived dialogs. It refuses edits to a pinned target's rule and stops if the filter has ambiguous target entries or unsupported peer references. Telegram can reject lists that leave a folder without any eligible inclusion rule. `--config FILE`, `--proxy URL` and `--timeout DURATION` follow `folders collect`, including the five-minute default timeout.

## Read recent messages

Use an existing file-backed gotd/cli session. Take the positive decimal `peer_id` and `peer_type` from that account's `collect` output. Use `channel` for broadcast channels and supergroups, `chat` for basic groups, and `user` for private conversations and Saved Messages. These examples use synthetic IDs.

```bash
./tgsh-open messages recent --account default --peer-type channel --peer-id 1201 --limit 10 --expect-owner 101
./tgsh-open messages recent --account second --peer-type channel --peer-id 1201 --limit 10 --expect-owner 102
./tgsh-open messages recent --account second --peer-type chat --peer-id 1202 --limit 10 --expect-owner 102
./tgsh-open messages recent --account default --peer-type user --peer-id 1203 --limit 5
```

`--limit` must be between 1 and 100. Lookup uses the exact type and ID and checks pinned dialogs and up to 20 pages of 100 other dialogs in each of the main and archived lists. A missing dialog, incomplete lookup, and an explicit Telegram access denial produce different errors. `--expect-owner` checks the verified session owner before looking up the peer. Use `--config FILE`, `--proxy URL`, and `--timeout DURATION` as with `collect`. This command defaults to a one-minute timeout. A flood wait is retried when it fits within the remaining time. Errors exit with code 1 and no observation JSON.

The JSON records the account label, verified `owner_user_id`, typed peer, UTC history observation times, requested and returned counts, and newest and oldest returned message IDs. Messages are newest first with `id`, UTC `date`, typed `sender` or null, and `text` including captions. Service entries count toward the limit and use `kind: "service"` and empty text. An empty result has an empty array and null ID bounds. `stop_reason` reports `limit_reached` or `empty_page`. The command does not mark the conversation as read, persist session changes, or download attachments.

For comparison, open the same conversation in the official client under the verified owner. Compare the latest entries with the reported IDs where visible, timestamps, senders and text. The recorded bounds describe the entries visible during this read. Later arrivals, edits and deletions can change the tail.

## Send one text message

Use the selected file-backed session and a `user` dialog you have verified for testing. Use your own user ID as the peer ID for Saved Messages. The IDs below are synthetic. Create a private parent directory outside the checkout on a local Unix filesystem with hard links and directory sync.

```bash
plan_root=$(mktemp -d /tmp/tgsh-send.XXXXXXXXXX)
printf '%s' 'Test delivery 01' | ./tgsh-open messages send \
  --account default --expect-owner 101 --peer-type user --peer-id 1203 --plan "$plan_root/send"

# Copy the confirmation from the preview JSON after checking the owner, peer and text.
confirmation='PASTE_PREVIEW_CONFIRMATION'
./tgsh-open messages send --account default --expect-owner 101 \
  --peer-type user --peer-id 1203 --plan "$plan_root/send" --confirm "$confirmation"
```

The plan file `plan.json` contains the message in plaintext and both Telegram user IDs. Keep the entire plan directory private and intact outside the checkout so you can verify the outcome.

To cancel a pending plan, use the same account, owner, peer and plan with `--cancel` in place of `--confirm "$confirmation"`. Cancellation is offline. Preview takes nonblank UTF-8 text up to 4096 characters from stdin, including any final newline. Use `--config FILE`, `--proxy URL` and `--timeout DURATION` as with `messages recent`.

`confirmed` includes the server's `message_id` after a match in the sender's history. Open the dialog in the recipient's official app and check that the exact text appears once. With Saved Messages, check it in the sender's app. `refused` includes a reason and reports `retry_after_seconds` for a FloodWait. Exit codes are 0 for preview, cancellation or confirmation, 1 for refusal or error, and 2 for `uncertain`.

If the outcome is uncertain, repeat the confirmation command with the original `--plan "$plan_root/send"` and the same confirmation to check up to 50 recent entries. Once the send intent is recorded, that plan can only be checked. After a lost response, an exact new match can be reported as `candidate_message_id` and still needs manual verification. Each plan covers one plain text to one private dialog. Attachments, groups and paid sending are outside this command.

## Edit one text message

Use the exact ID of a test message you sent in a private `user` dialog. These synthetic IDs illustrate Saved Messages, where the owner and peer IDs are the same. Use a private plan directory outside the checkout on a local Unix filesystem, as with `messages send`.

```bash
plan_root=$(mktemp -d /tmp/tgsh-edit.XXXXXXXXXX)
./tgsh-open messages edit --account default --expect-owner 101 --peer-type user \
  --peer-id 101 --message-id 42 --plan "$plan_root/edit" <<'JSON'
{"expected_old_text":"Before edit","replacement_text":"After edit"}
JSON

# Review the owner, peer, ID and both texts in the private plan.json.
confirmation='PASTE_PREVIEW_CONFIRMATION'
./tgsh-open messages edit --account default --expect-owner 101 --peer-type user \
  --peer-id 101 --message-id 42 --plan "$plan_root/edit" --confirm "$confirmation"
```

Both texts must differ and contain 1–4096 UTF-8 characters, including any newlines, with at least one non-whitespace character. The command accepts your own plain text without formatting, forwarded content, or media including link previews. The JSON result omits both texts. `--config`, `--proxy` and `--timeout` work as with `messages send`.

Exit 0 means `preview` or `confirmed`. `confirmed` means an exact live read found the replacement at the same `message_id`. Exit 1 covers `stale_text`, permission errors, FloodWait with `retry_after_seconds`, and other refusals or errors. Exit 2 means `uncertain`. After a failed or interrupted edit attempt, rerun the exact confirmation command with the original intact plan. Once the attempt is recorded, that plan only reads the target, even after a crash. The check and the edit are separate Telegram requests, so avoid editing the same message from another client or plan at the same time.

## Join one channel or group

Use an existing gotd/cli user session and the expected owner ID. Choose one test channel or supergroup you are authorized to join. Set `account`, `owner`, `username` and `plan` for the examples below. Use a new plan directory outside the checkout with an existing parent on a local Unix filesystem.

```bash
./tgsh-open membership join --account "$account" --expect-owner "$owner" \
  --username "$username" --plan "$plan"

./tgsh-open membership join --account "$account" --expect-owner "$owner" \
  --username "$username" --plan "$plan" --confirm "$confirmation"
```

Check the preview's account, `owner_user_id`, username, title, `target.peer_type`, `target.peer_id` and `target.kind`. The preview also reads the selected account's current `membership` in Telegram. An inconclusive read shows `unknown`. Set `confirmation` to the exact preview value. Before any join attempt, confirmation checks the owner, resolves the username again and reads membership again. Keep the plan and all its records intact. The first matching confirmation consumes the plan's write opportunity, including when preflight refuses. Repeating the same command only checks the outcome and current participation.

The output includes `membership` as `member`, `not_member` or `unknown` when checked. `joined` means Telegram verified participation after the recorded attempt, even if the join reply was lost. `already_member` means Telegram verified existing participation. `requested` records Telegram's acknowledgement of a join request. An acknowledged request can later show `joined` after approval. Telegram's self-membership check cannot establish a pending request when the acknowledgement is lost, or tell whether an acknowledged request was later declined. `refused` includes the rejection reason and a wait duration when Telegram supplies one. `uncertain` means the outcome remains unverified. Exit codes are 0 for preview, joined, already member or requested, 1 for refusal or error, and 2 for uncertain. The timeout defaults to 1 minute. `--config`, `--proxy` and `TG_PROXY` work as with `messages send`.

### Join by private invitation

Use the separate `join-invite` command for a private channel, supergroup or basic group. Use a different new plan directory. Save a single HTTPS Telegram invite in an owner-only regular file using an editor, then set `invite_file` to its path. Both current and legacy HTTPS invite links on `t.me` are accepted.

```bash
./tgsh-open membership join-invite --account "$account" --expect-owner "$owner" \
  --plan "$plan" --invite-file "$invite_file"

./tgsh-open membership join-invite --account "$account" --expect-owner "$owner" \
  --plan "$plan" --confirm "$confirmation"
```

Review the JSON preview. The private plan file contains the re-entry link. Keep it as a secret and pass only the new preview's `confirmation` to the second command. A preview with `identity: "invite_bound"` means Telegram supplied the title and kind and omitted the peer ID. Confirmation rechecks those details using the exact saved link. If Telegram provides a peer ID, the command binds subsequent checks to it. An expired invite or changed target can prevent verification. Paid invitations and joins that require a web view have no continuation in this command.

### Verify with the official app and SQLite

Collect a complete baseline before confirmation and a second complete snapshot after Telegram shows participation. Check that the signed-in account in the official Telegram app matches the expected account. Match the result's peer type and ID against the snapshots. Run the following locally with `db`, `profile`, `before` and `after` set to your database, profile and private snapshot paths.

```bash
# Before confirmation
umask 077
./tgsh-open collect --account "$account" --expect-owner "$owner" > "$before"
./tgsh-open db import --db "$db" --profile "$profile" --bind-owner "$owner" "$before"

# After the official app shows participation
./tgsh-open collect --account "$account" --expect-owner "$owner" > "$after"
./tgsh-open db import --db "$db" --profile "$profile" --bind-owner "$owner" "$after"
./tgsh-open db snapshots --db "$db" --profile "$profile"
./tgsh-open db diff --db "$db" --profile "$profile" --from "$before_at" --to "$after_at"
```

Proceed with the imports after each `collect` exits 0. Use the corresponding `finished_at` values from `db snapshots` for `before_at` and `after_at`. Use `db diff` for the two snapshots of the same profile. A newly observed peer appears in `added`. A peer already visible in both snapshots has no `added` row, even if participation changed. Verify participation in Telegram.

## Leave one channel or group

Use the existing session for `account` and its Telegram user ID for `owner`. Take `peer_type` and the positive decimal `peer_id` from that account's fresh `collect` output. Use `channel` for a broadcast channel or supergroup and `chat` for a basic group. Set `db` and `profile` to your SQLite database and profile. Save a complete baseline before confirming.

```bash
umask 077
plan_root=$(mktemp -d "${TMPDIR:-/tmp}/tgsh-leave.XXXXXXXX")
plan="$plan_root/leave"
before="$plan_root/before.json"
after="$plan_root/after.json"
./tgsh-open collect --account "$account" --expect-owner "$owner" > "$before" &&
  ./tgsh-open db import --db "$db" --profile "$profile" --bind-owner "$owner" "$before"

./tgsh-open membership leave --account "$account" --expect-owner "$owner" \
  --peer-type "$peer_type" --peer-id "$peer_id" --plan "$plan"
```

Keep the plan outside the checkout on a local Unix filesystem. For a channel ID, preview searches pinned dialogs and up to 20 pages each in the main and archive lists. Review the owner, title, peer type, ID, `membership` and `return_evidence`. A public username must resolve to the exact typed ID. To check an invite, save the HTTPS Telegram link in an owner-only regular file outside the checkout and add `--invite-file "$invite_file"` to preview and confirmation. The plan stores a fingerprint of the invite. An invite response with only a title leaves the route unverified. A verified route can expire or require Telegram approval.

```bash
./tgsh-open membership leave --account "$account" --expect-owner "$owner" \
  --peer-type "$peer_type" --peer-id "$peer_id" --plan "$plan" --confirm "$confirmation"
```

Use the exact `confirmation` from preview. If it shows `requires_no_return_consent: true`, add `--accept-no-return` only if you accept losing access with no verified way back. This separate consent applies to the account and peer in the plan. Confirmation rechecks participation, creator status and the return route. If the route changes, review a new preview. The command refuses to proceed for a creator. The request affects only the selected account's participation, with history revocation disabled for basic groups.

The first matching confirmation with the required flags consumes the plan's one write opportunity, including after a preflight refusal or interruption. Keep the plan records intact. Repeating the same confirmation reads fresh participation without retrying the write, including after a lost reply or FloodWait. Use one plan per target at a time because the read and leave are separate Telegram requests. Exit 0 means `preview`, `left` (confirmed absence after a recorded attempt), or `already_left`. Exit 1 means refusal or error. Exit 2 means `uncertain`. A vanished dialog or denied access can leave `membership: "unknown"`, even after Telegram acknowledges the leave. The default `--timeout` is one minute. Use `--config`, `--proxy` and `TG_PROXY` as with `membership join`.

Check the same account and source in the official Telegram app. For a public test channel, check that the channel now offers **Join**. Collect and import a fresh complete snapshot after checking participation.

```bash
./tgsh-open collect --account "$account" --expect-owner "$owner" > "$after" &&
  ./tgsh-open db import --db "$db" --profile "$profile" --bind-owner "$owner" "$after"
./tgsh-open db snapshots --db "$db" --profile "$profile"
./tgsh-open db diff --db "$db" --profile "$profile" --from "$before_at" --to "$after_at"
```

Set `before_at` and `after_at` to the corresponding `finished_at` values. If the dialog drops out of the inventory, its typed ID appears in `removed`. A dialog can remain visible after participation ends. The diff describes dialog visibility, and the fresh membership check reports participation. The two imports write the snapshots to SQLite.

```bash
./tgsh-open membership leave --help
go test ./internal/membership ./cmd/tgsh-open -run 'Leave|MembershipHelp'
```

## Archive public channel history offline

Use a separate SQLite file for message history. Fetch from Telegram with an existing [file-backed gotd/cli user session](#save-your-own-chat-list).

```bash
mkdir -p var
./tgsh-open archive fetch --db var/history.sqlite --account default --channel @PUBLIC_USERNAME \
  --from 2026-01-01 --to 2026-01-07 --timezone Europe/Berlin
```

Supply the public broadcast channel's username, with an optional `@`. Fetch reads the channel without joining it. Both dates are inclusive calendar days in the specified IANA time zone. The bounds must fit signed 32-bit Unix seconds. `--account` selects one session. Add `--config FILE` for a custom gotd/cli YAML path and `--expect-owner ID` to check the session's Telegram user ID. Application credentials are read from YAML or `APP_ID` and `APP_HASH`, as with `collect`. SOCKS5 settings come from `--proxy URL`, then `TG_PROXY`, then the account configuration. The default `--timeout` is five minutes. Telegram flood waits are reported and honored when time remains for a retry.

Fetch saves plain text, the largest downloadable photo, and the primary document. Link previews are recorded without files. Service entries are skipped and counted. Unavailable photos or documents and expired file references are recorded as `missing`. Other media types outside this scope are recorded as `unsupported`. Other transfer errors, short downloads, and attachments over 64 MiB fail the fetch. JSON and files are staged privately in the system temp directory (`TMPDIR` on Unix) and removed on normal or graceful exit. Fetch commits messages, files, and the coverage outcome together and returns the numeric archive ID and counts.

### Fetch by saved peer ID

Copy `peer_type`, `peer_id`, and `owner_user_id` from the saved inventory for the selected account. Use `channel` for broadcast channels and supergroups, `chat` for basic groups, and `user` for private dialogs. The session owner must match `--expect-owner`. Lookup checks pinned dialogs and up to 20 pages of 100 other dialogs per main and archived list. It reads through the selected dialog without joining or following migrations. An absent dialog or denied access exits with status 3. An owner mismatch, incomplete lookup, or invalid history response exits with status 1.

```bash
./tgsh-open archive fetch --db var/history.sqlite --account default --expect-owner 101 \
  --peer-type channel --peer-id 725 --from 2026-01-01 --to 2026-01-07 --timezone Europe/Berlin
./tgsh-open archive fetch --db var/history.sqlite --account default --expect-owner 101 \
  --peer-type chat --peer-id 725 --from 2026-01-01 --to 2026-01-07 --timezone Europe/Berlin
./tgsh-open archive show --db var/history.sqlite --channel 725
./tgsh-open archive show --db var/history.sqlite --channel -725
./tgsh-open archive extract --db var/history.sqlite --channel -725 --message 42 > var/group-file.bin
```

These IDs are synthetic. For offline channel and group commands, pass the returned `channel_id` to `--channel`. It is the positive inventory ID for a channel or supergroup and the negative inventory ID for a basic group. Coverage records the account, verified owner, and requested window. For a second owner fetching the same basic group, use a separate SQLite file because message IDs in basic groups are account-local. To compare with an independent export, use `archive export` over the same dates and time zone and compare message IDs, timestamps, and hashes of the corresponding photo rendition or primary document.

### Archive a private dialog

Use the returned `dialog_id` (`user:OWNER:PEER`) with `--dialog` for offline commands. Both owners can use the same SQLite file, even when the peer and message IDs match. For Saved Messages, supply the verified owner's ID as the peer ID.

```bash
mkdir -p var
./tgsh-open archive fetch --db var/history.sqlite --account default --expect-owner 101 \
  --peer-type user --peer-id 725 --from 2026-01-01 --to 2026-01-07 --timezone UTC
./tgsh-open archive fetch --db var/history.sqlite --account second --expect-owner 102 \
  --peer-type user --peer-id 725 --from 2026-01-01 --to 2026-01-07 --timezone UTC
./tgsh-open archive show --db var/history.sqlite --dialog user:101:725
./tgsh-open archive context --db var/history.sqlite --dialog user:101:725 --message 42
./tgsh-open archive search --db var/history.sqlite --dialog user:102:725 --query 'sample'
./tgsh-open archive coverage --db var/history.sqlite --dialog user:101:725 \
  --from 2026-01-01 --to 2026-01-07 --timezone UTC
./tgsh-open archive extract --db var/history.sqlite --dialog user:101:725 --message 42 > var/private-file.bin
```

Repeat the same fetch to reread the dates. Identical message observations are stored once, and coverage records each attempt. Offline results show the source and user provenance with `owner_id`, `participant_id`, `sender_id`, and `direction`. Coverage distinguishes a successful `empty` window from `absent` in the session's dialogs or `access_denied` during history reading. The latter two leave the dates unconfirmed.

Private archiving covers ordinary cloud dialogs and the main Saved Messages history. Secret Chats, Saved Messages subdialog selection, private Desktop imports, and private `archive export`, `update`, and `backfill` are outside this scope. Photos and primary documents use the same 64 MiB limit as channel fetches. The first write migrates an older archive. Use the updated binary to read the migrated file.

### Read albums and recover selected files

```bash
./tgsh-open archive show --db var/history.sqlite --channel 725
./tgsh-open archive backfill --db var/history.sqlite --account default --expect-owner 101 \
  --channel @PUBLIC_USERNAME --channel-id 725 --message 42 --message 43
./tgsh-open archive extract --db var/history.sqlite --channel 725 --message 42 > var/attachment.bin
```

In the offline `show` output, `albums[].message_ids` lists observed members in ascending message ID order. Each member keeps its own message and file. The decimal string `grouped_id` is scoped to the channel and also appears on observations in `show`, `context`, and `export`. Album membership has `completeness: "unknown"` because a date range or an export can contain only part of an album. Older observations may have no group metadata.

Use the archived channel and message IDs and your Telegram user ID in the backfill command. Backfill verifies the session owner and public username against the supplied IDs. It looks up each selected `missing` or `omitted` primary photo or document by message ID. If its file reference expires, it looks up that message again and retries once after checking the media ID, rendition, size, and group. Legacy observations without a media ID are checked against available metadata. Backfill adds a new gotd observation and preserves earlier observation keys, files, and coverage.

The report lists each checked message in `files`. `stored` and `already_stored` include the verified SHA-256. An existing stored observation in the verified owner's scope lets the command return the file immediately. When the file was stored outside that scope, backfill reads the exact message and downloads the attachment before recording a sighting for that owner. Each file commits independently. An unresolved target, such as unsupported media, an unavailable source, or conflicting media, returns exit status 1. Backfill covers one primary attachment per archived public-channel message, up to 64 MiB. Select each album member by message ID. Alternate video qualities and cover thumbnails are outside this scope.

### Recover stored attachments

```sh
./tgsh-open archive recover --db var/history.sqlite --account default --expect-owner 101 \
  --channel @example --channel-id 725 --message 42 --message 43
```

This command repairs only a previously stored version supported by scoped manifest and observation evidence. It checks the source version, size and SHA-256 before an atomic blob write; it does not create a new observation. The session options `--config`, `--session-profile`, `--proxy` and `--timeout` work as for backfill. Each message is processed independently.

The JSON `results` array has `before`, `action`, `after` and `reason` for each message. States are `verified`, `missing` or `damaged` (or `unknown` if the database cannot be read); present bytes include their observed `sha256` and `size`. Actions are `restore` and `none`. Reasons include `restored`, `already_restored`, `source_unavailable`, `version_mismatch`, `size_mismatch`, `hash_mismatch` and `rolled_back`; missing and damaged are reported in the states. A failed write leaves the previous observation and bytes in place. Repeating the command is safe: verified files return `already_restored` without a write.

Exit 0 means every target is verified. Exit 1 means validation, database, session, source, write or output failure. Validation errors have no report; once targets are processed the report stays on stdout even if a target fails. An output write failure may truncate JSON. The CLI normally contacts Telegram; offline verification with a synthetic archive and substitute source requires no live Telegram: `GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go test ./cmd/tgsh-open -run ArchiveRecover -v -count=1`.

### Import and read local exports

You can also import JSON and media from an individual Telegram Desktop public channel export or from a gotd exporter using the format below. Use the same SQLite archive to combine observations for the same numeric channel ID. The following commands use only local files.

```bash
mkdir -p var
./tgsh-open archive import --db var/history.sqlite --source gotd /path/to/gotd/export.json
./tgsh-open archive import --db var/history.sqlite --source desktop /path/to/desktop/result.json
./tgsh-open archive show --db var/history.sqlite --channel 725
./tgsh-open archive extract --db var/history.sqlite --channel 725 --message 2 > var/attachment.bin
```

Replace `725` and `2` with the channel and message IDs in your archive. Desktop text formatting is flattened to plain text, and Desktop service messages are skipped and counted in the import summary. Unix timestamps supply the message dates. Each import is atomic, and importing the same observations again leaves the archive contents the same.

`archive show` returns JSON ordered by message ID with source observations and attachment metadata, including SHA-256 for stored files. When message observations differ, gotd takes precedence over Desktop. The preferred attachment is chosen independently, with stored bytes first, then the same source preference. Within a source, a stable digest breaks ties. The `observations` array retains distinct values from both sources. `archive extract` writes the preferred file's raw bytes to stdout, using the destination you choose when redirecting it.

Each message can have one primary photo or file. The importer skips gotd link previews as attachments and ignores Desktop thumbnails. An attachment is `stored` when its bytes are in SQLite, `omitted` when the export leaves out the path or uses a recognized English Desktop placeholder (`File not included`, `File exceeds maximum size`, or `File unavailable`), and `missing` when a valid relative path has no file or a gotd row declares `file_status: "missing"` without a path. A gotd row with `media: "unsupported"` and `unsupported_type` records the type without file data. The import summary counts these states for the current export.

Keep the files relative to the JSON directory, with slash-separated paths. Illegal paths, symlink escapes, non-regular files, malformed input, and size mismatches fail the import. Each JSON export can be up to 32 MiB, and each actual attachment up to 64 MiB. The exported original filename is kept as metadata. Creating an archive requires hard-link support in its destination directory.

For gotd input, use an export with `channel`, `channel_id`, and a `messages` array. Each message contains numeric `id` and Unix `date` plus string `text`. For a photo or document, include `media` (`photo` or `document`), its relative `file` path if available, its `size` in bytes, and optionally `original_name`. Use `grouped_id` when the source provides it and `media_id` and `rendition` when known. The top-level `from`, `to`, and `timezone` are kept when present.

### Check which dates are covered

```bash
./tgsh-open archive coverage --db var/history.sqlite --channel 725 --account default \
  --from 2026-04-13 --to 2026-04-15 --timezone Asia/Novosibirsk
```

In the offline JSON report, `days` lists each inclusive local date as `confirmed`, `need_check`, or `skipped` for a date absent from the calendar in that zone. A date is confirmed when one account/owner scope covers its entire day, including 23- or 25-hour days. `scopes` lists confirmed intervals and remaining gaps for each scope. UTC bounds are Unix seconds with an exclusive end. Omit `--account` to see all labels, or add `--owner ID` to select evidence from a verified Telegram user. A label reused by multiple owners has separate scopes. Evidence without an account appears under `unattributed_observations`.

A live fetch records the verified owner and channel before reading history. The first attempt can create a metadata-only archive. Successful reads produce `complete` or `empty` when there are no archivable posts. When any attachment is `missing`, `omitted` or `unsupported`, the fetch records `saved` and adds no confirmed coverage. Once an attempt is recorded, graceful Ctrl-C, SIGTERM, or timeout records `cancelled` when cleanup can commit. Other known failures record `failed`. These appear under `interrupted_attempts` and leave earlier coverage and archived contents intact. A hard kill or failed cleanup can leave a `running` row under `unfinished_attempts`, where active fetches also appear. A hard kill can leave the private staging directory behind. If SQLite needs to recover a rollback journal, it may require a write before read-only commands can reopen the archive.

For live `complete` and `empty` attempts, coverage counts only time before the start recorded by the system clock. Finishing after local midnight leaves the day open if the fetch started before midnight. This rule also applies to older archive records and exported coverage. Saved messages and attempt history are preserved. Imported coverage follows the declared attestation.

```bash
./tgsh-open archive import --db var/history.sqlite --source desktop --account default \
  --from 2026-04-14 --to 2026-04-14 --timezone Asia/Novosibirsk \
  --confirm-complete /path/to/desktop/result.json
```

Use `--confirm-complete` only when you have verified that the export covers the entire declared window for that account. The same flags work with gotd JSON. This attests to message history. Attachment availability is recorded separately, and the import has no verified owner ID. Without attestation, imports appear as `saved`. A Desktop export without date flags has an unknown range, and gotd header dates are retained as export metadata when valid. Reads leave v1–v6 archives unchanged. The first committed history write or explicit `archive export-incremental --bootstrap` upgrades the archive to v7, preserving observation keys, coverage and existing cursors. Back up the archive first. Older binaries may be unable to open it after migration.

### Plan one channel offline

`archive plan` reads one snapshot of an existing SQLite archive without writes, session discovery, name resolution or Telegram calls. It creates no job. Supply exact positive decimal channel and owner IDs within signed 64-bit range. The `--account` label and `--owner` select saved evidence. If you have an independent owner expectation, add `--expect-owner ID`. A mismatch returns `wrong_owner`. The current session owner remains unchecked.

```bash
./tgsh-open archive plan --db var/history.sqlite --account default --owner 101 \
  --peer-type channel --peer-id 725 --from 2026-04-05 --to 2026-04-16 \
  --timezone Asia/Novosibirsk --as-of 2026-05-01T00:00:00Z
```

The default is [archive-plan/1 JSON](../contracts/archive-plan-v1/README.md) for the main feed. Add `--output text` for a short report. Keep the same UTC `--as-of` ending in `Z` to repeat the calculation on the same snapshot. Both local dates are inclusive. UTC intervals in `covered` and `gaps` exclude their end. With April 10–15 confirmed, April 5–9 and 16 remain. Even a one-second gap is preserved. For closed dates, `update` and `update-folder --plan` consider whole days touched by gaps.

- `history` is `complete`, `partial` or `unknown`. Live `complete` and `empty` passes for the exact label and owner prove coverage up to the start of the pass (`evidence[].at`). An attempt finishing after `as_of` is still `pending` at that instant. Interruptions preserve earlier proof. Message rows alone prove no coverage.
- `unresolved` in `reasons` marks ownerless records, including legacy metadata and imports with unknown bounds. A matching label with `--confirm-complete` adds `unproven`. These records lack an import timestamp and verified owner, so they cannot supply dated evidence. A `saved` record alone cannot prove history coverage. The archive has no receipt establishing all filters and continued usability of a result. Thus `prior_equivalent` stays `false` in both `--mode repeat` and the default `strict`.
- Only `satisfied` confirms the whole request, including requested files. `work` proposes gap reads or file retrieval and `verify` calls for reconciliation. `wait` defers current and future days even though `update` can read today. Nonexistent dates are skipped. A skipped-only range or `--execution-forbidden` preventing needed actions gives `blocked`. Recheck authority and state before acting. Omit `--types` to check history alone. Both `request.types` and `files` then stay empty.
- Exit `0` means a report was produced, including gaps or a block. Refusal exits `1` with only `version`, `decision: refused` and `reason` in JSON. Missing, unreadable, foreign or unsupported archives return `unavailable_store`. WAL mode is declined to avoid creating SQLite side files.

#### Check photos and documents in the same snapshot

```bash
./tgsh-open archive plan --db var/history.sqlite --account default --owner 101 \
  --peer-type channel --peer-id 725 --from 2026-04-05 --to 2026-04-16 \
  --timezone Asia/Novosibirsk --as-of 2026-05-01T00:00:00Z --types photo,document
```

Pass one type or a comma-separated list without duplicates. Both JSON and `--output text` give one summary per requested type. The contract also accepts `video` to report `unsupported`. The planner never infers video from a document name or MIME type.

- In v7, a gotd main-feed read records the expected primary attachment of each channel post before downloading it. Once the pass finishes, one transaction publishes the inventory, observations, files and outcome. The planner ignores drafts from interrupted and unfinished attempts.
- The planner selects passes for the exact account label, owner and channel that finished by `--as-of`. Only the interval strictly before each pass started counts. It checks pass membership, message ID and revision, type, media ID, photo rendition and observation binding. Repeated reads of the same revision count once, even when the status or download path changes. Identical bytes on different messages count separately.
- A fresh `backfill` download for the same account label, owner, channel and exact revision can clear `missing` if recorded by `--as-of`. The planner checks the bytes in the current snapshot. This leaves the original pass and history coverage unchanged. An owner-only record or an `already_stored` cache hit supplies no new evidence for a specific profile. Conflicting stored hashes for one revision count as one `unverified` file and require reconciliation.
- `expected_known: true` means inventories cover the entire request for that type. Zero is possible for both empty history and posts without matching files. Even a `saved` pass can have a known inventory with missing bytes. Gaps or conflicting revisions leave the total unknown (`incomplete_catalog`). An unsupported variant leaves its type open. If the reader could not classify the media contents, both types remain open.
- Migration and JSON imports, including Desktop and gotd with `--confirm-complete`, supply no such inventory. The binding uses database and local file identifiers. A separate copy or a filesystem without a stable file identifier cannot establish the previous inventory. If needed, explicitly reread the dates with `archive fetch`. Planning never expands the window.
- `verified` requires intact observation metadata and a match on actual byte length and SHA-256. `missing` covers omitted or missing files and lost blobs. `damaged` indicates a size or hash mismatch. `unverified` includes insufficient metadata and unsupported variants of the requested media. The archive does not persist proof of source unavailability, so `unavailable` stays zero. File issues preserve proven history and prevent `satisfied` and reuse.

A `fetch` action contains opaque local references, with no history windows. It proposes backfill only for an unambiguous `missing` or `omitted` message with a media ID, a public username candidate, a positive 32-bit message ID and no known size above 64 MiB. Current backfill cannot repair a lost or corrupt `stored` blob. When no other action remains, such a loss returns `blocked` with reason `unresolved`. An ambiguous backfill target still requires reconciliation (`verify`). Recheck the public broadcast, owner, access and exact media before acting. The references are local to the plan and cannot be passed as message IDs. The planner never runs backfill.

### Execute a single channel plan

Review the request with `archive plan` first. Supply the same archive, account label, owner, broadcast channel type and ID, inclusive local dates, IANA zone and attachment types. Both `--account` and `--owner` must match the [named profile](#switch-local-session-profiles). The current profile is ignored. This example uses fictional IDs. The `--online` flag authorizes Telegram access and archive writes.

```bash
./tgsh-open archive execute --db var/history.sqlite --account default --owner 101 \
  --session-profile first --peer-type channel --peer-id 725 --channel @PUBLIC_USERNAME \
  --from 2026-04-05 --to 2026-04-16 --timezone Asia/Novosibirsk \
  --types photo,document --online
```

The command builds a fresh plan at the current time. It accepts no saved plan, `--as-of`, message filters or feeds other than the main feed. The default is `strict`. The offline planner's evidence rules also apply to `--mode repeat`. Specify `photo`, `document` or both separated by a comma. No session opens with `--execution-forbidden`, a `verify`, `wait`, `blocked` or `satisfied` decision, or no eligible action.

- Omit `--channel` to look up the ID in the profile's dialogs, including private broadcast channels. With a public username, the resolved type and ID must match. Each session checks its owner before reading.
- `read` uses update only for whole closed local days entirely within authorized gaps. Partial gaps stay open to avoid rereading covered time. Missing or ambiguous midnights require clarification. History includes messages and metadata. Only selected attachment types are downloaded. Omitted attachments can leave a pass marked `saved`.
- `fetch` uses backfill for individual `missing` or `omitted` attachments up to 64 MiB. It requires the public username from the pass, exact message revision, size and, for a photo, rendition. There is no private backfill. Lost or damaged `stored` files remain for separate review.
- New evidence can remove steps. Missing files first discovered during update stay in the new plan. The overall `--timeout` defaults to five minutes. Proxy settings and FloodWait handling follow the respective update and backfill commands.

JSON includes the original plan in `before`, attempted days and file references in `steps`, and the same request on a fresh snapshot in `after`. Check `after.gaps`, `after.files`, `after.reasons` and `stop`. Even a successful backfill leaves the history of a `saved` pass unconfirmed. Exit `0` requires `satisfied` without error. Exit `2` means gaps, a block or verification remain. Exit `1` indicates refusal or error. Completed days and files persist. A repeat with a satisfied request stays offline.

### Update an existing archive after a pause

```bash
./tgsh-open archive update --db var/history.sqlite --account default --channel @PUBLIC_USERNAME \
  --from 2026-04-14 --to 2026-04-15 --timezone Asia/Novosibirsk
./tgsh-open archive update --db var/history.sqlite --account default --expect-owner 101 \
  --peer-type chat --peer-id 725 --from 2026-04-14 --to 2026-04-15 --timezone Asia/Novosibirsk
```

`update` works on an existing archive and uses the same session, proxy and timeout settings as `fetch`. For a public broadcast username, `--expect-owner` is optional. For a typed update, use `--expect-owner` with the selected account's Telegram user ID and copy the positive `peer_id` from its inventory. Use `--peer-type chat` for a basic group and `--peer-type channel` for a supergroup or channel, including a private one. Private user dialogs are unsupported. Typed lookup uses the account's existing access and checks pinned dialogs and up to 20 pages of 100 other dialogs per main and archived list. A lookup that reaches this limit without resolving the peer reports an incomplete scan.

The command verifies the session owner and exact peer before reading history. For a basic group, use a separate archive per owner even if the requested days are already covered. Basic groups use the negative ID in archive output and offline commands, for example `archive coverage --channel -725`. Each day in the inclusive local range needs full coverage for the exact archive ID, account label and verified owner. Partial coverage, imports without a verified owner and coverage from other accounts or owners leave the day eligible for checking. Dates skipped by the local calendar within the range require no history read.

The command prints the plan to stderr before reading history and processes one missing day per window, oldest first. Stdout receives a JSON report once a plan is available. If April 14 was already confirmed and April 15 was fetched successfully, the report looks like this.

```json
{
  "channel_id": 725,
  "account": "default",
  "owner_id": 101,
  "from": "2026-04-14",
  "to": "2026-04-15",
  "timezone": "Asia/Novosibirsk",
  "planned": [{"from": "2026-04-15", "to": "2026-04-15", "timezone": "Asia/Novosibirsk"}],
  "completed": [{"from": "2026-04-15", "to": "2026-04-15", "timezone": "Asia/Novosibirsk"}],
  "remaining": []
}
```

Each day commits atomically. `completed` lists the days confirmed by this run. The current local day can be read and stays in `remaining` until a successful fetch starts after it ends. Future dates also stay in `remaining` and make no history requests. A day with missing or unsupported attachments is saved and stays in `remaining`. When present, `unavailable_files` lists the counts by date. The command continues with later days and exits with status 2 when it finishes with days still pending. A typed update exits 3 when the dialog is absent or access is denied. An empty successful history read can confirm a closed day. Other errors and interruptions exit 1. `remaining` also includes any days whose commits failed or never started. Errors before planning produce no JSON report.

FloodWait stops the run immediately. Rerun the same `archive update` command after the reported wait or after fixing an error. Once all days are confirmed, all three window arrays are empty. The repeat still verifies the owner and resolves the peer. It skips history reads, downloads and archive writes when all days are confirmed. Coverage reflects the history visible during a fetch. To check for later edits or posts that became visible after a day was confirmed, explicitly reread the dates with `archive fetch`.

### Continue a saved archive assignment

`assignment` saves one archive goal in a new private directory and then continues or cancels it under an exclusive lock. Supply the independently verified session label, owner ID, channel ID, inclusive local dates and IANA time zone in advance, and repeat the same values on every invocation. Repeat `--type photo` and `--type document` in the same order for files; individual file lists are unsupported. This example uses fictional IDs.

```bash
./tgsh-open assignment create --dir ./task --db var/history.sqlite --account default \
  --expect-owner 101 --channel-id 725 --from 2026-04-14 --to 2026-04-15 --timezone Asia/Novosibirsk
./tgsh-open assignment inspect --dir ./task --db var/history.sqlite --account default \
  --expect-owner 101 --channel-id 725 --from 2026-04-14 --to 2026-04-15 --timezone Asia/Novosibirsk
./tgsh-open assignment continue --dir ./task --db var/history.sqlite --account default \
  --expect-owner 101 --channel-id 725 --from 2026-04-14 --to 2026-04-15 --timezone Asia/Novosibirsk \
  --channel @PUBLIC_USERNAME --config ./gotd.yaml
./tgsh-open assignment cancel --dir ./task --db var/history.sqlite --account default \
  --expect-owner 101 --channel-id 725 --from 2026-04-14 --to 2026-04-15 --timezone Asia/Novosibirsk
```

- `create` saves the record in a new private directory and never reuses an existing one. `inspect` reads the local archive snapshot only and is not proof of the current Telegram session. `continue` requires `--channel` and runs the ordinary `archive update`, verifying the owner and the allowed channel before writing; its JSON report holds the state `before`, the partial `update` report and the state `after`. `cancel` records cancellation locally. Exit `0` produced a report; a refusal or error exits `1` with `reason`.
- `continue` and `cancel` hold an exclusive lock of the assignment directory from the entry check through update, reconciliation and the final state write. A second executor is refused with `assignment blocked by competitor` and changes no record, directory or progress. A holder that crashes or is stopped releases the lock with its process, and the next executor continues from the saved record: confirmed days survive FloodWait, interruptions, retries and cancellation, and unsaved work is never reported as done.
- A `claim.json` is never taken over, even with an expired heartbeat: continuation refuses it until the executor reconciles the claim, exactly as on Unix.
- A renamed, replaced or copied assignment directory is refused with `assignment directory changed while locking`, and no write reaches a substituted path. Do not move or replace the directory while an executor works. On Windows the lock is an exclusive NTFS lock of the private `.assignment-lock` file inside the directory and needs a local NTFS volume; on Unix it is a kernel lock on the directory itself.
- The directory and the report contain private assignment and archive metadata; protect the output.

### Update archives for a saved folder

Use `folders show --db var/inventory.sqlite --profile personal` to find the saved owner and folder ID. `--profile` selects the local inventory snapshot, `--folder` is the numeric ID within that snapshot, and `--account` selects the gotd/cli session and the archive coverage scope. Pass `--expect-owner` with that profile's decimal Telegram user ID to check the binding explicitly.

Add `--plan` to inspect the saved owner, snapshot observation time and day-by-day coverage before writing. It reads the local databases, works with a missing archive and leaves both databases untouched. It opens no session and needs no session config or proxy. `owner_verified` is false in a plan.

The live update verifies the session owner against the saved owner and reads sources only from the selected folder snapshot. It uses saved type and ID for basic groups, supergroups and broadcasts without a usable saved public username. When a broadcast has a usable saved public username, the username must resolve to the saved channel ID. A changed or reassigned username requires a fresh snapshot. A typed dialog found in the session is reported as `verified_dialog`. A source with denied access is reported with `availability: "unavailable"` and `reason: "access_denied"`. Private user dialogs and unrecognized source types are `unsupported`. A basic group already associated with another owner in the archive reports `basic_chat_owner_conflict` in either mode.

For a daily run on Linux, put the following in a Bash script and have cron or a systemd timer run it after local midnight from the project directory. Set `TGSH_OWNER` to the saved owner ID and `TGSH_FROM` to the first local date you want covered. The example uses GNU `date` and `flock`.

```bash
#!/usr/bin/env bash
set -eu
zone=Asia/Novosibirsk
to=$(TZ="$zone" date -d yesterday +%F)
owner=${TGSH_OWNER:?set the saved owner ID}
from=${TGSH_FROM:?set the first archive date}
mkdir -p var
exec 9>var/archive-folder.lock
flock -n 9 || exit 1

./tgsh-open folders collect --db var/inventory.sqlite --profile personal \
  --account personal-session --expect-owner "$owner" || {
    status=$?
    [ "$status" -eq 2 ] || exit "$status"
  }
args=(--inventory-db var/inventory.sqlite --profile personal --folder 4
      --db var/history.sqlite --account personal-session --expect-owner "$owner"
      --from "$from" --to "$to" --timezone "$zone")
./tgsh-open archive update-folder --plan "${args[@]}" > var/folder-plan.json
./tgsh-open archive update-folder "${args[@]}" > var/folder-update.json
```

For example, save the script as `archive-folder-daily.sh`, set `TGSH_OWNER` and `TGSH_FROM` in the crontab, and add this entry with Cronie. Adjust the project directory for your checkout.

```cron
CRON_TZ=Asia/Novosibirsk
15 0 * * * cd "$HOME/tgsh-open" && bash ./archive-folder-daily.sh
```

Use the same lock for manual runs and other jobs that refresh the same snapshot or write the same archive. The script proceeds with the observed members after a partial refresh. Compare `snapshot.observed_at` with the expected refresh time and check `summary.snapshot_complete` before using the report. Keep the start date fixed so gaps stay in the window. To resume, rerun with the same scope and dates after resolving the error or waiting for the reported FloodWait. Committed days are skipped and replayed observations are deduplicated. A whole-folder timeout applies. An ordinary source error lets later sources proceed. A FloodWait or interruption stops the folder run, leaving later sources `skipped`. The command does not retry FloodWait.

For a two-profile check, run the plan for each profile using its own folder ID, session label and expected owner, with the same dates. Compare `profile`, `owner_user_id`, `folder.id` and `results[].coverage`. Equal numeric folder IDs in distinct profiles select each profile's own saved members. Even for a shared channel ID, coverage is scoped to the selected account and saved owner. Substituting the other profile's owner in `--expect-owner` exits 1 before a session can start.

For automation, `mode` identifies `plan` or `update`. Read `summary.status` for `complete`, `partial`, `no_supported_sources`, `failed`, `flood_wait` or `interrupted`. `complete` requires a complete snapshot, at least one supported source, coverage of every applicable day and zero unsupported members. In plan mode it describes saved evidence. `no_supported_sources` applies to the observed members, including an empty snapshot. The summary counts sources and days across sources. Coverage is `unknown` for a candidate whose local coverage could not be read.

Each source's `coverage.days` shows `confirmed`, `pending` for a closed day needing work, `current_day` for a day that may be read but can only be confirmed by a fetch started after it ends, `future_day` for a day that makes no history request, or `skipped` for a date absent from the local calendar. Day categories use `summary.as_of` at the start of planning. `missing_files` and `unsupported_files` count attachments reported by this run's committed attempts. They leave the day open. The offline plan shows prior unconfirmed days as gaps because historical coverage does not attribute attachment counts to a saved attempt. Coverage reflects the history visible at fetch time.

Existing live JSON fields, source statuses and `update.planned`, `update.completed` and `update.remaining` retain their meaning. The new fields are additive. `composition_change` compares live runs in the same archive for the same account, owner, profile and folder. It reports `newly_observed`, `not_observed` for absences in a partial snapshot, and `removed` for absences confirmed by a complete snapshot. Removed members retain their archive data and coverage.

A successful plan exits `0` regardless of coverage. A live run exits `2` for a partial snapshot or remaining eligible days without errors. Legacy live exit `0` means the snapshot and eligible days passed that check, including a mixed or wholly unsupported folder. Use `summary.status == "complete"` for full coverage. Both modes exit `1` on error or interruption, including a FloodWait stop in live mode, and emit the report if the saved folder was loaded and validated.

### Find a post and save its attachment

```bash
./tgsh-open archive search --db var/history.sqlite --query 'annual report'
./tgsh-open archive search --db var/history.sqlite --query 'Отчёт.pdf' --kind document
./tgsh-open archive context --db var/history.sqlite --channel 725 --message 42 --before 2 --after 2
./tgsh-open archive extract --db var/history.sqlite --channel 725 --message 42 > var/report.pdf
```

Use the `channel_id` and `message_id` from the search result in the last two commands. Search matches literal substrings without regard to case in archived text, captions, original filenames, and export basenames. Each post appears once, with a `text_match` snippet or `filename_match` (or both) from the matching observations. Those matches use the same source preference as `show`. The hit's `attachment` describes the file selected by `extract`. Check `extractable` for byte availability and `filename_match.status` for the status of the matching filename's attachment. The JSON `date` fields are Unix seconds. A `post_url` is included when gotd metadata supplies an unambiguous public username observed at export time.

Use `--channel ID` to search one channel, `--kind photo|document` to filter by attachment type, and either or both of `--from YYYY-MM-DD` and `--to YYYY-MM-DD` to include whole calendar days. Dates use UTC by default or the IANA zone selected with `--timezone`. Date and kind filters apply to each matching observation. Results are ordered by channel ID, then message ID, both ascending. Set `--limit N` between 1 and 500 (default 50). No hits returns `{"matches":[]}`.

Context returns `target`, `before`, and `after` as JSON with the same message fields as `show`. Neighbours are the closest archived IDs in that channel, in ascending order. `--before` and `--after` each accept 0 through 50 (default 3). An absent channel or context target produces an error. Search, context, and extract use the existing archive offline.

### Find a phrase inside a saved PDF

Use this when the phrase appears only in the document. Run `index-pdf` on an existing writable archive with Poppler's `pdftotext` on `PATH`. It reads stored PDF bytes, verifies their SHA-256, and writes the text to a cache in the same SQLite file. Repeat indexing after adding PDFs. Cached results are reused by SHA-256.

```bash
./tgsh-open archive index-pdf --db var/history.sqlite
./tgsh-open archive search-pdf --db var/history.sqlite --query 'annual reporting threshold'
```

Each hit includes a snippet, a `message_id`, and either a `channel_id` or a `dialog_id`. A `post_url` is available for channels with an unambiguous public username in the archive. Set `key` to the chosen hit's `observation_key` to read that exact archived message version and save its PDF.

```bash
key='PASTE_OBSERVATION_KEY_HERE'
./tgsh-open archive context --db var/history.sqlite --observation "$key"
./tgsh-open archive extract --db var/history.sqlite --observation "$key" > var/report.pdf
```

Search runs offline without Poppler and matches literal substrings with case ignored and whitespace collapsed. It searches channels and basic groups by default. Use `--channel ID` for one channel or group, or `--dialog user:OWNER:PEER` for one private dialog. Use the full dialog ID from the archive. Set `--limit N` to cap matching observations (default 50, maximum 500). An archive with no indexed matches returns `{"matches":[]}`.

The index report lists one status per PDF hash. `no_text` means Poppler found no extractable text, as with image-only scans. OCR is outside this feature. Missing Poppler produces an error when extraction is needed. The report flags invalid or restricted PDFs and corrupt archive blobs. Per PDF the limits are 64 MiB input, 8 MiB extracted output, and 30 seconds for extraction.

### Read archived messages from a local knowledge base

`archive export` reads an existing SQLite archive offline. Supply a numeric channel ID and inclusive local dates in an IANA time zone. This synthetic example uses a confirmed day followed by an unknown day. For your own archive, start at `archive export` with your SQLite file and dates.

```bash
mkdir -p var
./tgsh-open archive import --db var/kb-example.sqlite --source desktop --account example \
  --from 1970-01-01 --to 1970-01-01 --timezone UTC --confirm-complete \
  docs/examples/archive-export/result.json
./tgsh-open archive export --db var/kb-example.sqlite --channel 725 \
  --from 1970-01-01 --to 1970-01-02 --timezone UTC > var/kb-export.json
key=$(python3 docs/examples/archive-export/read_twice.py ./tgsh-open \
  var/kb-example.sqlite 725 1970-01-01 1970-01-02 UTC)
./tgsh-open archive context --db var/kb-example.sqlite --observation "$key" --before 0 --after 0
./tgsh-open archive extract --db var/kb-example.sqlite --observation "$key" > var/sample.txt
```

The Python example uses only the standard library. It compares two exports byte for byte, reopens one exact observation and verifies the file's SHA-256 before printing its key.

- JSON `format` is `tgsh-open.archive-export`, `version` is `1`. Each `observations` row has `source_type` (`channel`), decimal string IDs `channel_id` and `message_id`, Unix seconds `date`, `text`, and `source` (`gotd` or `desktop`). `channel_sources` contains the saved names and available export header dates. The snapshot presents account, owner, and live/import/legacy provenance as coverage evidence.
- Use `key` as an opaque identifier for one observation. It combines source type, channel and message IDs, source, and the saved observation `digest`. Replays of the same observation keep their key. Conflicting copies and edits have separate keys and carry no revision chronology. The export filters each observation by its own date and orders rows by message ID, then gotd before Desktop, then digest. `--observation` opens that exact target or file, including a non-preferred copy.
- `attachment.status` is `stored`, `omitted`, `missing`, or `unsupported`. A row without an attachment has no `attachment` field. `attachment.path` is source or staging metadata. To open a stored file offline, use the row's key with `extract` and use `attachment.sha256` to identify its bytes.
- `coverage` contains the same report as `archive coverage` for all account/owner scopes in the requested window. Read `scopes[].confirmed_intervals` and `scopes[].gaps` separately. UTC bounds are Unix seconds with an exclusive end. If no scope confirms a whole day, `days` labels it `need_check`. A date absent from the local calendar is `skipped`. A message in an unknown interval is still exported when present.

Version 1 returns one JSON document for one channel and date range, with metadata for the archived primary attachment. Keep the SQLite file to reopen messages and files. Narrow the date range to limit memory use. The date range follows the same bounds as `archive coverage`.

Use `archive export-incremental --db var/kb-example.sqlite --channel 725 --unattributed` to continue reading from a checkpoint. Pass the last saved `next_cursor` with `--cursor` after applying a page. Older posts discovered later, new versions, and late attachments arrive as separate observations. The [incremental contract and consumer example](../contracts/archive-incremental-v1/README.md) cover owner scopes, older archives, safe retries, and file verification.

## Save your own chat list

After [checking your own session](#connect-your-own-account), save the chat list. This command connects to Telegram using the session labeled `default`.

```bash
(
  umask 077
  mkdir -p var
  ./tgsh-open collect --account default > var/chats-default.json
)
```

For a session created with `account login` or any configuration outside the standard gotd/cli location, add `--config PATH_TO_CONFIG`. For a second account, pass its label and configuration and save the output under a different name. Then pass both files to `compare`, as shown above.

The saved lists stay on your computer. They contain chat names and IDs. Keep them and your session files outside public repositories. Git already ignores the local `var/` directory.

## Check whether the list is complete

The `collect` exit code reports the outcome.

| Code | Outcome |
| --- | --- |
| `0` | The main list and the archive were saved in full. |
| `2` | The file contains the available portion of the list and the reason it is incomplete. |
| `1` | Collection failed. See the message in the terminal. |

Search and comparison also work with partial lists. A partial file may omit chats that the account can access.

For `collect` and `folders collect`, stderr and startup errors contain only a fixed category and a user action. They omit owner IDs, flag values, paths, proxy addresses, secrets, RPC names and arbitrary SDK text. Owner mismatches are detected before reading dialogs or folder rules. JSON on stdout retains the IDs and data required by its contract and is not intended for shared logs.

| Category | Action |
| --- | --- |
| `invalid_arguments` | Check the command's help; an expected owner must be a positive decimal ID. |
| `profile_failed` | Check the session profile or select the account and configuration explicitly. |
| `startup_failed` | Run `doctor` with the same settings; check configuration and session file access. |
| `owner_mismatch` | Check the selected session, profile binding and `--expect-owner`. |
| `identity_failed`, `session_revoked` | Check the user session with `account connect --online`; sign in again if needed. |
| `read_failed`, `connection_failed` | Check session access, network and proxy settings before collecting again. |
| `timeout`, `interrupted` | Check connectivity and `--timeout`, or collect again when ready. |
| `flood_wait` | Wait at least `retry_after_seconds` before collecting again. |
| `storage_failed`, `output_failed` | Check the database, profile, permissions, free space and output destination. |
| `clock_changed` | Correct the system clock before collecting again. |

Incomplete reads still report `partial` with a reason such as `read_error`, separately for `main` and `archive`. FloodWait diagnostics retain `retry_after_seconds`; when both reads of a folder report a wait, the larger delay is reported. No network retries are added. A failure before an observation is obtained exits `1` without JSON. A disconnect after an observation is obtained preserves JSON and its completeness exit code (`0` or `2`), with a safe warning on stderr. A stdout write failure exits `1` and may leave partially written output.

<details>
<summary>Connection and collection options</summary>

- The default configuration is `gotd/gotd.cli.yaml` in your user configuration directory. The session file belongs next to it. `default` selects the main account. Other names come from the `accounts` section.
- A complete `app_id` and `app_hash` pair in the configuration takes precedence. Otherwise, you can set your own application's `APP_ID` in the environment and supply `APP_HASH` if needed. If `APP_ID` is absent, the positive `app_id` from the configuration is used. An empty hash is supported for reading an already authorized session.
- For a SOCKS proxy, use `--proxy` or the `TG_PROXY` environment variable. If both are absent, the account's configured proxy is used. Passing `--proxy=` explicitly selects the account configuration.
- `--expect-owner ID` checks the account ID before reading chats. `--limit N` limits the number of chats in each list, including pinned chats. `--timeout` sets the time limit for the entire collection.

</details>

## Format and license

See the [Inventory v1 specification](../contracts/inventory-v1/README.md) for the JSON format used by scripts and integrations. The code is available under the [MIT license](../../LICENSE).
