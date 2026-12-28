package main

import (
	"errors"
	"fmt"
	"io"
	"strings"
)

const archiveSearchScopeHelp = `By default, search covers archived channels and groups. To search private history,
pass --dialog with the owner-scoped ID (user:OWNER:PEER) returned by archive fetch.`

const telegramConnectionNotice = `tgsh-open is made by independent project contributors, not Telegram.
Network commands use the Telegram API as part of the Telegram ecosystem.
tgsh-open создают независимые участники проекта, а не Telegram.
Сетевые команды используют Telegram API и входят в экосистему Telegram.
`

const nativeLoginNotice = `QR authorizes account access and creates a session with selected API credentials.
QR разрешает доступ к аккаунту и создаёт сессию с выбранными API-реквизитами.
`

const externalLoginNotice = `External tg authorizes account access and saves the selected label's session.
Внешний tg разрешает доступ к аккаунту и сохраняет сессию выбранной метки.
`

const telegramIdentityHelp = `tgsh-open is an independent project with its own name and branding, not an official
or endorsed Telegram app. Online commands use the Telegram API and are part of
the Telegram ecosystem. Project: https://github.com/tgsh-app/tgsh-open
Telegram's application name belongs to the selected API ID. Device fields are
separate: tgsh-open (GOARCH), GOOS, and the executable version; language is en.
External tg uses its own identification settings.`

const gettingStartedHelp = telegramIdentityHelp + `

Getting started
  Working offline? Use help, saved inventories or a local archive without signing in.
  Already have a file-backed session? Run account list, then doctor --account LABEL.
  No session yet? In a terminal, see account login --help for QR sign-in with
  your own app credentials, or account setup-tg --help for an existing gotd/cli YAML.
  For scripts, use an existing session with an explicit --account and --config,
  or pass --session-profile NAME. Doctor and account connect without --online
  run locally and never prompt. Add --online to connect only when allowed.
  After verifying the owner, use profile add to save the account, config and ID.

Network and data
  collect, folders collect/edit, messages, membership and archive fetch/backfill/
  update/update-folder and assignment continue connect to Telegram (update-folder --plan stays local).
  Archive plan is offline. Archive execute --online connects only for permitted work.
  Local inventories, archive import/search/context/extract/export and PDF indexing
  work on files. Help, version, account list, doctor and profile commands stay local.
  Channel support is limited to the documented reads, archives and membership actions.
  There is no dedicated display of sponsored messages. Takeout is not implemented.
  tgsh-open itself sends no messages or files to AI providers. An external agent
  may send parameters, results, context, metadata, PDF excerpts, files or errors
  to its provider.
  Local search does not make the agent local. Retrieve only what the task needs.
  Your request authorizes an action, not other participants' data use for AI.
  Telegram API terms, sections 1.5 and 2.1-2.4: https://core.telegram.org/api/terms
  Content licensing: https://telegram.org/tos/content-licensing
`

var commandHelp = []struct {
	name, usage, details string
}{
	{"help", "  tgsh-open help [COMMAND [SUBCOMMAND]]", "Show the complete command list or the help for one group or command."},
	{"--version", "  tgsh-open --version", "Print the release builder version as JSON, otherwise the Go module version, otherwise dev."},
	{"assignment", "  tgsh-open assignment create|inspect|continue|cancel [FLAGS]", assignmentHelp},
	{"account list", "  tgsh-open account list [--config FILE]", `List gotd/cli labels and check their user sessions using only local reads.
With no --config, look for gotd/gotd.cli.yaml in the user configuration directory.
JSON lists default first, followed by safe named labels in lexical order.
It skips reserved labels and labels with path separators, colons or non-printable characters.
Exit 0 means the list was read, even if some sessions need attention. Exit 1 means
invalid arguments or a configuration error. Per-label ready means locally usable files
and application ID. Telegram authorization is checked only when connecting.

  tgsh-open account list
  tgsh-open doctor --account default`},
	{"account connect", accountConnectUsage, accountConnectDetails},
	{"account setup-tg", accountSetupTGUsage, accountSetupTGDetails},
	{"account login", accountLoginUsage, accountLoginDetails},
	{"profile add", "  tgsh-open profile add NAME --account LABEL --expect-owner ID [--config FILE]", `Add a local name for an existing file-backed gotd/cli user session.
The profile records the account label, absolute gotd/cli YAML path and expected
Telegram user ID. Local checks leave the owner unverified. Run account connect
--session-profile NAME --online to verify the owner with Telegram.`},
	{"profile list", "  tgsh-open profile list", "List local session bindings and the current profile as JSON."},
	{"profile use", "  tgsh-open profile use NAME", `Select the current local session profile.
On session commands, --session-profile NAME selects a binding for one command.
An explicit --account uses the original options and skips local profiles.
A selected binding supplies its own account, configuration and expected owner.
Online commands check the owner before writing. A damaged profile file stops
profile selection. Archive and inventory commands that work offline remain available.`},
	{"profile disconnect", "  tgsh-open profile disconnect NAME", `Remove a local binding and clear the current selection if it names this profile.
The archive, gotd/cli files and Telegram authorization are left intact.`},
	{"doctor", `  tgsh-open doctor [--account LABEL | --session-profile NAME] [--config FILE] [--proxy URL]`, `Check one gotd/cli file-backed user session using only local reads.
With no --config, look for gotd/gotd.cli.yaml in the user configuration directory.
The JSON report gives a status and next_step. Exit 0 means ready locally, 1 needs attention.
Read privacy separately: warning or unknown does not change this exit status.
File and parent modes and owners are inspected where supported; ACLs are not checked.
Windows (including NTFS) privacy is unknown. A readable file can have broad permissions
even inside a private parent. No paths are disclosed and no permissions are changed.
telegram_owner is not_checked; ready does not confirm privacy or the Telegram owner.
Use tgsh-open account list to discover labels. For a profile, use its saved YAML.
` + sessionProxyHelp + `

  tgsh-open doctor --account default
  tgsh-open doctor --session-profile personal

Use the same session and proxy options with account connect --online to check
Telegram authorization and network reachability. If you have no session, see
account login --help or account setup-tg --help for the terminal setup steps.`},
	{"collect", `  tgsh-open collect --account LABEL [--config FILE] [--expect-owner ID]
                    [--proxy URL] [--limit N] [--timeout DURATION]`,
		"Use tgsh-open doctor --account LABEL to check the session files first. Collect connects to Telegram."},
	{"list", "  tgsh-open list [--output count|keys|compact] [--limit N] [--snippet-chars N] FILE", "Read one inventory snapshot JSON file offline.\n" + outputHelp},
	{"search", "  tgsh-open search (--title SUBSTRING | --id ID) [--output count|keys|compact] [--limit N] [--snippet-chars N] FILE", "Search one inventory snapshot JSON file offline.\n" + outputHelp},
	{"compare", "  tgsh-open compare FIRST_FILE SECOND_FILE", "Compare two inventory snapshot JSON files offline."},
	{"db import", "  tgsh-open db import --db FILE --profile LABEL [--bind-owner ID] SNAPSHOT.json",
		"For an unbound profile, pass the snapshot's owner_user_id as --bind-owner."},
	{"db show", `  tgsh-open db show --db FILE --profile LABEL [--output count|keys|compact] [--limit N] [--snippet-chars N]
  tgsh-open db show --db FILE --profile LABEL [--as-of UTC_TIME] [--at FINISHED_AT]`,
		"Use db import to add a snapshot before showing a profile.\n" +
			"--as-of selects the latest complete observation finished at or before the UTC cutoff (inclusive).\n" +
			"If none is complete, return the latest attempt with a warning; missing keys remain unknown.\n" +
			"--at selects exactly one finish instant from db snapshots, without fallback.\n" +
			"Times must be RFC 3339 UTC ending in Z. With --at alone, the cutoff is the generation time.\n" +
			"With both flags, --at must be at or before --as-of; the cutoff cannot be in the future.\n" +
			"Either flag returns account-overview v1 with inventory and folders=null, without titles.\n" +
			"Historical keys may be null (unknown), distinct from a complete empty array.\n" +
			"Slice flags cannot be combined with --output, --limit or --snippet-chars.\n" +
			"Example: tgsh-open db show --db inventory.sqlite --profile demo --as-of 2026-01-01T12:00:00Z\n" + outputHelp},
	{"db overview", `  tgsh-open db overview --db FILE --profile LABEL [--as-of UTC_TIME]
                        [--output text|count|compact|full] [--limit N] [--format-version 1|2]
                        [--kind KIND] [--folder ID] [--placement PLACEMENT]
                        [--problem PROBLEM] [--peer-type TYPE --peer-id ID]`,
		`Read one owner's inventory and custom folders offline in one read-only transaction.
No session, network, import, migration or external executable is required.
Select the last complete inventory at the inclusive cutoff, otherwise the last attempt.
Select the latest folder snapshot independently, including a partial snapshot.
Times must be RFC 3339 UTC ending in Z, not later than generation time.
Missing blocks, historical keys and subtype evidence remain unknown, distinct from empty sets.
Default text is a short summary; count and compact return summary JSON, not reconciliation files.
Counts describe whole selected observations before filters. Details use the union of inventory
keys, folder members and unresolved keys. Outside groups cover inventory keys only; unknowns are separate.
--output full emits the entire account-overview v1 file without titles or profile labels.
Only full output accepts --format-version (1 by default). Explicit version 2 emits
folder-evidence-v2/overview.schema.json: unchanged full v1 in base, scoped evidence
in evidence. Facts belong to the selected folder scan, including nonmembers, never
to another date or account. Legacy inputs are not_retained, not inferred from members.
Missing folder observations emit unavailable scope and empty collections.
Ambiguous folder IDs or contradictory retained results fail v2; v1 remains available.
Full output rejects every filter and --limit, even --limit 0. No data means exit 1, no document.
--limit bounds dialog and folder rows independently (default 20, range 0..1000).
Count output omits details and rejects --limit. Truncation and scope are explicit.
--kind: dm, bot, group, broadcast, supergroup, unknown (recorded), unavailable (no evidence).
--folder: positive numeric ID, never a title; selects members and unresolved keys.
Missing or ambiguous IDs fail.
--placement: main, archive, conflict, unknown. --peer-type/--peer-id select an exact typed key.
--problem: unknown-kind, placement-conflict, folder-partial, unresolved, outside-folders,
outside-explicit, unknown-folders, unknown-explicit. Filters combine with AND.
Outside explicit inclusions means outside pinned/include definitions after known exclusions.
An incomplete folder evaluation cannot prove an absent member is outside every folder.

  tgsh-open db overview --db inventory.sqlite --profile demo
  tgsh-open db overview --db inventory.sqlite --profile demo --output compact --folder 2 --limit 5
  tgsh-open db overview --db inventory.sqlite --profile demo --as-of 2026-01-01T12:00:00Z --output full > overview.json
  tgsh-open db overview --db inventory.sqlite --profile demo --as-of 2026-01-01T12:00:00Z --output full --format-version 2 > overview-v2.json`},
	{"db snapshots", "  tgsh-open db snapshots --db FILE --profile LABEL", "List saved observations and their finished_at values."},
	{"db compare", `  tgsh-open db compare --db FILE --first LABEL --second LABEL
                       [--first-at FINISHED_AT] [--second-at FINISHED_AT] [--summary]`,
		"Use db snapshots to find the finished_at values for specific observations.\n" +
			"--summary returns versioned JSON without labels or content, including latest attempts.\n" +
			"It selects the latest complete snapshot, or the latest attempt if no complete exists.\n" +
			"Presence is historical local visibility; current Telegram membership remains unknown."},
	{"db diff", "  tgsh-open db diff --db FILE --profile LABEL --from FINISHED_AT --to FINISHED_AT",
		"Use db snapshots to choose two complete observations from the same profile."},
	{"folders collect", `  tgsh-open folders collect --db FILE --profile LABEL --account LABEL
                            [--config FILE] [--proxy URL] [--expect-owner ID] [--timeout DURATION]`,
		"Pass a local profile label. The first successful collection binds an unused profile to the session owner.\nEach accepted observation is retained, including partial results. Failed reads do not create an empty snapshot."},
	{"folders snapshots", "  tgsh-open folders snapshots --db FILE --profile LABEL",
		"List retained folder observation times, acceptance order, completeness and rules version offline.\nAn empty list means no saved observation. Legacy databases expose only their single retained snapshot.\nReads never migrate the database; a successful write upgrades its schema."},
	{"folders show", "  tgsh-open folders show --db FILE --profile LABEL [--at OBSERVED_AT]",
		"Read the latest folder snapshot offline, including partial results.\nUse folders snapshots to find an exact --at time (RFC 3339); missing times fail without fallback.\nRules, folder order and observed members come from that snapshot without reevaluation.\nRun folders collect to save a folder snapshot first."},
	{"folders explain", folderExplainUsage, folderExplainDetails},
	{"folders diff", folderDiffUsage, folderDiffDetails},
	{"folders edit", folderEditUsage, folderEditDetails},
	{"messages recent", `  tgsh-open messages recent --account LABEL --peer-type channel|chat|user --peer-id ID --limit N
                            [--expect-owner ID] [--proxy URL] [--config FILE] [--timeout DURATION]`,
		"Use collect with the same account to find a peer_type and peer_id. Choose a limit from 1 to 100. This live read has no --output mode or total-history count."},
	{"messages send", messagesSendUsage, messagesSendDetails},
	{"messages edit", messagesEditUsage, messagesEditDetails},
	{"membership join", `  tgsh-open membership join --account LABEL --expect-owner ID --username USERNAME --plan DIR
                            [--confirm SHA256] [--config FILE] [--proxy URL] [--timeout DURATION]`, membershipJoinDetails},
	{"membership join-invite", `  tgsh-open membership join-invite --account LABEL --expect-owner ID --plan DIR
                                   (--invite-file FILE | --confirm SHA256)
                                   [--config FILE] [--proxy URL] [--timeout DURATION]`, membershipInviteDetails},
	{"membership leave", membershipLeaveUsage, membershipLeaveDetails},
	{"archive fetch", `  tgsh-open archive fetch --db FILE --account LABEL --channel USERNAME
                          --from YYYY-MM-DD --to YYYY-MM-DD --timezone IANA
                          [--config FILE] [--proxy URL] [--expect-owner ID] [--timeout DURATION]
  tgsh-open archive fetch --db FILE --account LABEL --expect-owner ID
                          --peer-type channel|chat|user --peer-id ID --from YYYY-MM-DD --to YYYY-MM-DD --timezone IANA
                          [--config FILE] [--proxy URL] [--timeout DURATION]`,
		"Use collect to find a typed peer ID, or pass a public channel username. Typed fetch exits 3 for an unavailable dialog."},
	{"archive recover", `  tgsh-open archive recover --db FILE --account LABEL --expect-owner ID
                            --channel @USERNAME --channel-id ID --message ID [--message ID ...]
                            [--config FILE] [--proxy URL] [--timeout DURATION]`,
		"Restore only verified stored versions. JSON results contain before, action, after and reason.\nExit 0 only when all targets are verified; 1 on failure. Validation errors produce no report;\nper-target database or source failures retain the report. Repeat runs are safe."},
	{"archive backfill", `  tgsh-open archive backfill --db FILE --account LABEL --expect-owner ID
                             --channel USERNAME --channel-id ID --message ID [--message ID ...]
                             [--config FILE] [--proxy URL] [--timeout DURATION]`,
		"Use archive show to find message IDs for missing or omitted attachments in the archived public channel."},
	{"archive plan", `  tgsh-open archive plan --db FILE --account LABEL --owner ID --peer-type channel --peer-id ID
                         --from YYYY-MM-DD --to YYYY-MM-DD --timezone IANA --as-of RFC3339Z
                         [--expect-owner ID] [--mode strict|repeat] [--types photo,document]
                         [--execution-forbidden] [--output json|text]`,
		`Plan main-feed history offline in an existing archive. Dates are inclusive. Supply a fixed UTC time.
--owner selects stored evidence. --expect-owner checks an independent caller expectation.
--types checks photo, document or both (comma-separated, no duplicates). Omit for history only.
The video type is reported as unsupported. Verified bytes alone cannot prove a complete file list.
--execution-forbidden suppresses proposed work. No session, Telegram calls, writes or downloads.
Default archive-plan/1 JSON reports history, gaps and requested files.
No matching operation receipt is stored for repeat.
Exit 0 for a report (including gaps or a block), 1 for refusal or error.

Без --types проверяется только история. Укажите photo, document или оба через запятую.
Видео не поддерживается. Проверка байтов не доказывает полноту перечня файлов.
План работает офлайн, без записи и добора. --execution-forbidden запрещает предлагать действия.`},
	{"archive execute", `  tgsh-open archive execute --db FILE --account LABEL --owner ID --session-profile NAME
                            --peer-type channel --peer-id ID --from YYYY-MM-DD --to YYYY-MM-DD
                            --timezone IANA --types photo,document --online [--channel USERNAME]
                            [--mode strict|repeat] [--execution-forbidden] [--proxy URL] [--timeout DURATION]`,
		`Run a fresh local plan for one broadcast channel's main feed. --online grants permission.
--account and --owner must match the named profile. The current profile is ignored.
Request photo, document or both. Only whole closed days inside read gaps can be updated.
Without --channel use the typed dialog for history only. Public backfill requires a matching
username, channel ID and revision. No stored blob repair. No eligible action means no session.
JSON includes before, steps and after. Exit 0 only for satisfied, 2 for remaining work, 1 on error.

Выполнить свежий план основной ленты одного вещательного канала. Согласие задаёт --online.
Метка --account и --owner должны совпасть с явным профилем. Текущий профиль не используется.
Укажите photo, document или оба типа. Читаются только целые закрытые сутки внутри пробелов.
Без --channel доступно чтение истории по ID. Для адресного добора нужны совпадающие
публичное имя, ID канала и версия. Ремонта stored нет. Без допустимых шагов сессия не открывается.
JSON содержит before, steps и after. Код 0 только при satisfied, 2 при остатке, 1 при ошибке.`},
	{"archive update", `  tgsh-open archive update --db FILE --account LABEL --channel USERNAME
                           --from YYYY-MM-DD --to YYYY-MM-DD --timezone IANA
                           [--config FILE] [--proxy URL] [--expect-owner ID] [--timeout DURATION]
  tgsh-open archive update --db FILE --account LABEL --expect-owner ID
                           --peer-type channel|chat --peer-id ID --from YYYY-MM-DD --to YYYY-MM-DD --timezone IANA
                           [--config FILE] [--proxy URL] [--timeout DURATION]`,
		"Update open days in an existing archive. Use a typed ID for a channel or group already in the account's dialogs.\nUse a separate archive for each owner of a basic group. Private user dialogs are unsupported.\nAn incomplete update exits 2. Typed update exits 3 if the dialog is unavailable. FloodWait stops the run."},
	{"archive update-folder", `  tgsh-open archive update-folder --db FILE --inventory-db FILE --profile LABEL --folder ID
                                  --account LABEL --from YYYY-MM-DD --to YYYY-MM-DD --timezone IANA
                                  [--plan] [--config FILE] [--proxy URL] [--expect-owner ID] [--timeout DURATION]`,
		"Use folders show to find a saved folder ID. --plan reads saved coverage offline, even before an archive exists.\nUpdates use saved IDs for accessible channels, supergroups and basic groups, with an ID check for saved\npublic broadcast usernames. Private user dialogs are unsupported. FloodWait stops the run.\nUse summary.status to check full coverage. A successful plan exits 0. Updates exit 1 on error,\n2 for a partial snapshot or remaining eligible days, and 0 otherwise, including unsupported sources."},
	{"archive import", `  tgsh-open archive import --db FILE --source gotd|desktop [--account LABEL]
                           [--from YYYY-MM-DD --to YYYY-MM-DD --timezone IANA] [--confirm-complete] EXPORT.json`,
		"Keep attachments alongside the local export at the relative paths in its JSON, then use archive search."},
	{"archive coverage", `  tgsh-open archive coverage --db FILE (--channel ID | --dialog user:OWNER:PEER) --from YYYY-MM-DD --to YYYY-MM-DD --timezone IANA
                             [--account LABEL] [--owner ID]
  tgsh-open archive coverage --summary --db FILE --peer-type channel --peer-id ID
                             --from YYYY-MM-DD --to YYYY-MM-DD --timezone IANA [--account LABEL --owner ID]`,
		"Use the archive ID from import or fetch and specify inclusive local dates.\n--summary reads local metadata only and returns archive-summary v1 JSON. Local counts are archive-wide;\n--account and --owner together filter coverage only. No Telegram requests or database upgrades.\nSee docs/reference/archive-summary.md for keys, statuses and limits."},
	{"archive export", "  tgsh-open archive export --db FILE --channel ID --from YYYY-MM-DD --to YYYY-MM-DD --timezone IANA",
		"Export observations offline for inclusive local dates. Pass an observation's key to archive context or extract with --observation."},
	{"archive export-incremental", `  tgsh-open archive export-incremental --db FILE --channel ID (--owner ID | --unattributed)
                                        [--cursor TOKEN | --bootstrap] [--limit N]
  tgsh-open archive export-incremental --db FILE --dialog user:OWNER:PEER
                                        [--cursor TOKEN | --bootstrap] [--limit N]`,
		"Read new archive observations offline. Save next_cursor after applying the page. Use --unattributed for channel imports and --owner for verified live reads and backfills. An older archive can be upgraded offline with --bootstrap."},
	{"archive show", "  tgsh-open archive show --db FILE (--channel ID | --dialog user:OWNER:PEER)",
		"Use the archive ID returned by import or fetch to list messages and attachment metadata."},
	{"archive search", `  tgsh-open archive search --db FILE --query TEXT [--channel ID | --dialog user:OWNER:PEER]
                           [--from YYYY-MM-DD] [--to YYYY-MM-DD] [--timezone IANA]
                           [--kind photo|document] [--limit N] [--output count|keys|compact] [--snippet-chars N]`, `Search a local SQLite archive for a case-insensitive substring in message text or attachment names.
Use archive import or fetch to populate the database. Date bounds are inclusive in the selected time zone (default UTC).
Use --channel with a positive channel ID or a negative basic group ID.
` + archiveSearchScopeHelp + `

  tgsh-open archive search --db history.sqlite --query 'Offline example' --channel 725

Use the matching message and archive IDs with archive context or archive extract.
` + outputHelp},
	{"archive index-pdf", "  tgsh-open archive index-pdf --db FILE",
		"Index stored PDF attachments in the local archive, then use archive search-pdf."},
	{"archive search-pdf", "  tgsh-open archive search-pdf --db FILE --query TEXT [--channel ID | --dialog user:OWNER:PEER] [--limit N] [--output count|keys|compact] [--snippet-chars N]",
		"Run archive index-pdf --db FILE first to index stored PDF attachments.\n" + archiveSearchScopeHelp + "\n" + outputHelp},
	{"archive context", `  tgsh-open archive context --db FILE (--channel ID | --dialog user:OWNER:PEER) --message ID [--before N] [--after N]
  tgsh-open archive context --db FILE --observation KEY [--before N] [--after N]`,
		"Find a message with archive search, or copy a key from archive export to read that exact observation."},
	{"archive extract", `  tgsh-open archive extract --db FILE (--channel ID | --dialog user:OWNER:PEER) --message ID
  tgsh-open archive extract --db FILE --observation KEY`,
		"Choose a stored attachment with archive show or archive export. Redirect stdout to a file to save the raw bytes."},
}

const outputHelp = `Optional --output count|keys|compact returns versioned JSON with total, returned,
has_more, source_status and items. No flag preserves the existing JSON and limits.
count returns no rows; keys omits content; compact adds bounded text fragments.
--limit 1..500 (default 50) applies to keys/compact; explicit --limit with count is invalid.
--snippet-chars 1..1000 (default 80) applies only to compact, counts Unicode code points,
and includes ellipses. Fragments report truncated separately from has_more.
Reduced-output errors are fixed and omit source values and paths. IDs can disclose
information; file access remains available. Archive totals cover local matches only,
not complete Telegram history; PDF totals cover indexed text only. Narrow the scope
or increase --limit to inspect more rows; has_more is not a continuation cursor.`

const archiveHelpNotes = `Archive fetch reports missing_files and includes unsupported_files when nonzero.
Typed archive fetch returns 3 when the requested dialog is unavailable to the session.
Offline archive commands use positive channel IDs and negative basic chat IDs.
Offline private history uses the owner-scoped dialog ID returned by fetch.
Archive update and update-folder keep days with missing or unsupported files
in remaining and return 2 for an otherwise successful incomplete run.
`

func writeHelp(out io.Writer, topic string) (int, error) {
	var help strings.Builder
	var group bool
	for _, command := range commandHelp {
		if topic == "" || command.name == topic || strings.HasPrefix(command.name, topic+" ") {
			fmt.Fprintln(&help, command.usage)
			if command.name == topic {
				fmt.Fprintf(&help, "\n%s\n", command.details)
			} else if topic != "" {
				group = true
			}
		}
	}
	if help.Len() == 0 {
		return finish(errors.New("unknown help topic. Run tgsh-open help for a list of commands"))
	}
	if topic == "" {
		help.WriteString("\nCommand results are JSON except for archive extract, which writes raw bytes.\n")
		help.WriteString("A successful collect or folders collect returns 0 for complete or 2 for partial.\n")
	}
	switch topic {
	case "", "account connect", "doctor", "collect", "folders collect", "folders edit",
		"messages recent", "messages send", "messages edit", "membership join", "membership join-invite",
		"membership leave", "archive fetch", "archive update", "archive backfill", "archive recover", "archive update-folder":
		help.WriteString("\nFor session selection, pass --account LABEL or --session-profile NAME, or use the current profile.\n")
		help.WriteString("See tgsh-open profile use --help for selection rules.\n")
	}
	if topic == "" {
		help.WriteString("Archive execute requires an explicit --session-profile matching --account and --owner.\n")
	}
	if topic == "" || topic == "archive" {
		help.WriteString(archiveHelpNotes)
	}
	if topic == "" {
		help.WriteString("\nUse --help after a command or group for more detail.\n")
	} else if group {
		fmt.Fprintf(&help, "\nUse tgsh-open %s COMMAND --help for details.\n", topic)
	}
	if topic == "" || topic == "account" {
		_, err := fmt.Fprintf(out, "%s\nUsage:\n%s", gettingStartedHelp, help.String())
		return finish(err)
	}
	_, err := fmt.Fprintf(out, "Usage:\n%s", help.String())
	return finish(err)
}

func withHelp(command string, err error) error {
	return fmt.Errorf("%w. Run tgsh-open %s --help", err, command)
}
