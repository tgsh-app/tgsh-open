# tgsh-open release candidates

**English** · [Русский](README.ru.md)

tgsh-open is developed independently by the [project contributors](https://github.com/tgsh-app/tgsh-open), with its own name and branding, without the official Telegram logo. It is not an official Telegram app and has no Telegram endorsement. Network commands use the **Telegram API** and are part of the Telegram ecosystem. Use is subject to the [Telegram API terms](https://core.telegram.org/api/terms), including §§2.1–2.4.

Local inventories, archive import, search, context, extraction, export and PDF indexing work with files on your computer. `collect`, `folders collect/edit`, `messages`, `membership` and `archive fetch/backfill/update/update-folder` connect to Telegram. `archive execute --online` connects only for eligible work. `archive plan` and `archive update-folder --plan` stay local. Help, version, account list, doctor and session profile commands stay local. Local diagnostics do not verify the current Telegram owner.

Channel support covers the documented reads, archiving and membership actions; this is not a full channel viewer. There is no dedicated display of sponsored messages. Takeout is not implemented.

The packages include SQLite and run without an installed Go toolchain or SQLite CLI. Use a local filesystem with locking and hard links for databases and the verification workspace, such as NTFS on Windows. Linux and macOS use system zoneinfo data for named IANA time zones. The Windows build embeds Go's IANA data with `timetzdata`. PDF text indexing requires Poppler's `pdftotext` on `PATH`. Archive import, ordinary search and attachment extraction can run without Poppler.

## Platform requirements and verification

The OS versions below are the Go runtime baseline. Application compatibility on a particular version requires a native run of the packaged candidate on that version. [Go minimum requirements](https://go.dev/wiki/MinimumRequirements) · [Go 1.26 release notes](https://go.dev/doc/go1.26)

| Target | Runtime baseline and package | Native verification |
| --- | --- | --- |
| `linux-amd64` | 64-bit x86 with `GOAMD64=v1`, Linux kernel 3.2 or later, static ELF in `.tar.gz` | `ubuntu-24.04` |
| `windows-amd64` | 64-bit x86 with `GOAMD64=v1`, Windows 10 or later, PE32+ `.exe` in `.zip` | `windows-2025` |
| `darwin-arm64` | Apple silicon with `GOARM64=v8.0`, macOS 12 Monterey or later, Mach-O in `.tar.gz` | `macos-15` |
| `darwin-amd64` | Intel Mac with `GOAMD64=v1`, macOS 12 Monterey or later, Mach-O in `.tar.gz` | `macos-15-intel` |

The builder checks executable format and architecture on Linux. The runner labels describe the configured coverage. Record a pass only when the corresponding native job succeeds for the candidate's commit and archive SHA-256. Checks of the minimum supported OS, installation through the intended distribution method, Windows session ACLs and Linux WAL migration and rollback can be run separately as described below. macOS candidates have no Developer ID signature or notarization.

## Run candidate CI manually

When the workflow is available in the repository's default branch, open **Actions → Release candidates → Run workflow** and select the ref to test. Enable Actions in a fork to run it there. The workflow uses read-only repository access and requires no configured secrets. Linux runs `go test -mod=readonly ./...` and builds all four archives at the dispatched commit with `build-linux-amd64.sh`. Go setup and fetching modules require network access on the hosted runner. The builder uses the populated cache offline. Both Go setup steps and the builder use the exact candidate toolchain version, Go 1.26.8, from `scripts/release/go-version`. The development minimum in `go.mod` remains Go 1.26.0; it does not select the candidate toolchain.

The archive and checksum pairs transfer through a run-scoped Actions artifact with one-day retention. Anyone with sufficient access to the run may be able to download it during that period. Each native job checks its matching archive from that artifact and reports the OS version, architecture, candidate version and archive SHA-256 in its log. The artifact contains packages built from public source and synthetic examples. The smoke check uses an isolated profile, temporary files and synthetic input. Hosted runners retain network access.

GitHub Releases remains closed pending a separate manual decision by the repository owner.

## Verify the exact archive locally

Use the Go 1.26.8 toolchain and the source checkout for the candidate. Keep the builder's archive and `.sha256` file together. The same check as CI verifies the outer SHA-256 and the package's `SHA256SUMS`, checks that provenance matches the version and native target, verifies license coverage against the executable's Go build info, then stages and runs only the packaged executable. Go's standard library is sufficient; package checks need no module cache or downloads.

On Linux x86-64, run the following from the source checkout after building or transferring the candidate. Set `archive` to the actual path. For macOS, use the same commands with the matching `darwin-arm64` or `darwin-amd64` archive.

```bash
set -e
revision=$(git rev-parse --verify HEAD)
archive="path to candidates/tgsh-open-commit-${revision}-linux-amd64.tar.gz"
export GO111MODULE=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off CGO_ENABLED=0
go test ./scripts/release/...
go run ./scripts/release/verify-binary.go -archive -expected-version "commit-$revision" "$archive"
```

On Windows x86-64, run the equivalent in PowerShell from the source checkout.

```powershell
$revision = git rev-parse --verify HEAD
$archive = "path to candidates/tgsh-open-commit-${revision}-windows-amd64.zip"
$env:GO111MODULE = 'off'
$env:GOTOOLCHAIN = 'local'
$env:GOPROXY = 'off'
$env:GOSUMDB = 'off'
$env:CGO_ENABLED = '0'
go test ./scripts/release/...
if ($LASTEXITCODE -ne 0) { throw 'Release script tests failed' }
go run ./scripts/release/verify-binary.go -archive -expected-version "commit-$revision" "$archive"
if ($LASTEXITCODE -ne 0) { throw 'Candidate verification failed' }
```

For an archive built from a tag, pass the tag as `-expected-version`. For the full source suite on Linux with preloaded modules, run `GO111MODULE=on go test -mod=readonly ./...` with the same offline Go settings.

## License coverage and its limits

Each target has its own linked module set. The checker reads the packaged executable with `debug/buildinfo` and requires an exact, sorted `MODULES.tsv` match for every dependency path, version and `h1` checksum. It also checks the executable's GOOS, GOARCH, CGO setting and Go toolchain against the package target and provenance. Replacements, duplicate modules and malformed inventories fail. The check uses the archive's executable, not the verifier host's module graph or cache.

`LICENSES.sha256` records the exact paths and SHA-256 values of the project `LICENSE` and every file under `licenses/`. Its digest is bound into the executable's Go build info by the reserved `tgsh_licenses_sha256_<digest>` build tag. Go retains this setting with `-trimpath`; the tag does not select application code. The builder checks that the linked modules still match the packages loaded before adding the tag. Removing, emptying, renaming or changing a notice fails even after `SHA256SUMS` and the outer archive checksum are regenerated. Rewriting `LICENSES.sha256` also fails against the unchanged executable.

Every linked module must have a nonempty primary license document under its exact `licenses/modules/<module>@<version>/` path; a directory or a `NOTICE` alone is insufficient. All collected nested documents must match the bound manifest. Go's exact toolchain directory must contain nonempty `LICENSE`, `PATENTS`, vendor license documents and `EMBEDDED-NOTICES.txt` with the Cephes, Sun Microsystems and fiat-crypto notice families. Unexpected module or Go version directories, nontext documents, unsafe paths and oversized metadata fail. The builder runs the same package check before producing any ordinary archive or private candidate directory. The Linux package includes a standard-library-only `verify-package` helper so `verify.sh` can perform these checks without installed Go. With a trusted source checkout and Go, `-package-dir DIRECTORY` checks an extracted ordinary or private package without executing it.

This is a consistency and coverage check, not a legal review or an authenticity signature. The builder copies text files with license, copying, copyright, notice, patents, unlicense, authors, contributors or legal names, including suffixes and files below `LICENSES`, while excluding `.git`, `testdata` and Go source files. It extracts the listed inline Go notice families from selected toolchain sources. It does not discover arbitrary inline notices in dependencies, establish SPDX identities, determine whether every source notice applies to linked code, or prove that upstream licensing is complete. Changes to dependencies, vendored/generated code or toolchain sources still require a human review of those boundaries. A nonempty text check cannot establish legal adequacy. Obtain the archive SHA-256 and verifier from a trusted source: someone who replaces the executable and its metadata can also replace the manifest and all checksums. Packages made by older builders lack the binding and must be rebuilt for this coverage check; standalone binary smoke checks and installer checksum checks retain their existing scope.

To inspect all four archives offline on one Go host without running foreign executables, set `candidates` to the directory containing the four target directories:

```bash
set -e
candidates='path to candidates'
revision=$(git rev-parse --verify HEAD)
export GO111MODULE=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off CGO_ENABLED=0
for target in linux-amd64 windows-amd64 darwin-arm64 darwin-amd64; do
    extension=tar.gz
    if [[ $target == windows-amd64 ]]; then extension=zip; fi
    go run ./scripts/release/verify-binary.go -archive -package-only -target "$target" \
        -expected-version "commit-$revision" \
        "$candidates/$target/tgsh-open-commit-$revision-$target.$extension"
done
```

This checks metadata and license coverage for all four targets. It does not replace the native CLI runs above. Record results for each exact archive checksum rather than inferring a pass from another target's module count.

`TestStageArchive` and `TestPackageDirLicenseCoverage` construct synthetic packages for all four targets, with a different module set for Windows, without building fixture executables. They cover missing, empty, renamed and inconsistent documents, missing secondary/nested notices, Go notices, altered module inventories, private provenance and regenerated checksums. To repeat the stronger missing-license check on a copy of an already verified Linux archive, set `archive` to its path and run from the source checkout with the offline Go settings above:

```bash
set -euo pipefail
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
name=$(basename -- "$archive" .tar.gz)
tar -xzf "$archive" -C "$scratch"
package="$scratch/$name"
missing=$(find "$package/licenses/modules" -type f -iname 'LICENSE*' -print -quit)
test -n "$missing"
rm -- "$missing"
(
    cd -- "$package"
    find LICENSE licenses -type f -print0 | sort -z | xargs -0 sha256sum > LICENSES.sha256
    find . -type f ! -path './SHA256SUMS' -print0 | sort -z | xargs -0 sha256sum > SHA256SUMS
)
tar -czf "$scratch/$name.tar.gz" -C "$scratch" "$name"
(cd -- "$scratch" && sha256sum "$name.tar.gz" > "$name.tar.gz.sha256")
if go run ./scripts/release/verify-binary.go -archive -package-only -target linux-amd64 \
    "$scratch/$name.tar.gz" > "$scratch/rejection.log" 2>&1; then
    printf '%s\n' 'Incomplete license coverage was accepted.' >&2
    exit 1
fi
cat -- "$scratch/rejection.log"
grep -Fq 'license manifest does not match executable build info' "$scratch/rejection.log"
```

Expect `license manifest does not match executable build info`. The original archive is untouched. Keeping the original `LICENSES.sha256` instead must also fail because its document list no longer matches the package.

## Install, update and roll back a local package

Use the installer from a trusted source checkout and the package's original filename. Set `sha` or `$sha` below to the 64 hexadecimal digits supplied by a trusted release channel. A `.sha256` file can supply that value if you obtained the checksum through that channel. Run as your ordinary user in a writable, user-controlled directory on a local filesystem. The scripts use local files and need no Go, downloads or administrator rights. Allow temporary space for a copy of the archive and the staged executable.

Run the same install command with the new archive and its trusted checksum to update. Close `tgsh-open` and pause scheduled jobs first, especially on Windows where a running executable can block replacement. Each installer checks the archive SHA-256 before extraction and the executable against `SHA256SUMS` before replacement. The target holds the active executable and, after an update, the displaced executable with a `.previous` suffix. If the verified executable matches the installed one, installation succeeds without replacing either file. The rollback command reactivates the `.previous` copy and keeps it available for repeat use. The installer touches only those executable paths and temporary installer files. For data that may be migrated by the new executable, follow [the separate SQLite procedure](#back-up-and-restore-your-sqlite-databases) before using it.

### Linux amd64

Use Bash 4 or later, GNU tar, gzip and GNU coreutils on a local filesystem that supports hard links. Select a directory where execution is allowed.

```bash
archive='path to packages/tgsh-open-v0.1.0-rc.1-linux-amd64.tar.gz'
sha='paste the trusted SHA-256 here'
target="$HOME/Local Tools/tgsh-open"
bash scripts/release/install-linux-amd64.sh "$archive" "$sha" "$target" &&
  "$target/tgsh-open" --version
```

```bash
bash scripts/release/install-linux-amd64.sh --rollback "$target" &&
  "$target/tgsh-open" --version
```

### Windows amd64

Use Windows PowerShell 5.1 on Windows 10 or later with a local NTFS target. Use short paths if your environment applies legacy Windows path limits. Run the trusted script under your applicable PowerShell execution policy.

```powershell
$ErrorActionPreference = 'Stop'
$archive = 'path to packages\tgsh-open-v0.1.0-rc.1-windows-amd64.zip'
$sha = 'paste the trusted SHA-256 here'
$target = Join-Path $env:LOCALAPPDATA 'Local Tools\tgsh-open'
& .\scripts\release\install-windows-amd64.ps1 -Archive $archive -TrustedSha256 $sha -TargetDirectory $target
& (Join-Path $target 'tgsh-open.exe') --version
```

```powershell
& .\scripts\release\install-windows-amd64.ps1 -Rollback -TargetDirectory $target
& (Join-Path $target 'tgsh-open.exe') --version
```

### Verify the install and update in a scratch directory

On each native OS, use a fresh target whose path contains spaces. Install an older local package, check `--version`, and put synthetic profile and archive files in the target. Try the newer archive with an incorrect checksum and expect an error, the original version, and intact test files. Update with the trusted checksum, verify the newer version, then repeat the same update. Check that rollback still restores the older version and preserves the test files. The first install has no previous executable. The synthetic `TestInstallRelease` automates these file checks, including invalid inner manifests and consecutive updates, in `go test ./scripts/release/...` on the respective OS. Run the extracted Linux package's [offline smoke](#run-offline-on-a-clean-machine) for the WAL, migration and restore checks.

If the installer was forcibly stopped and left `.tgsh-open-install.lock`, confirm that no installer is running and inspect the active executable and `.previous` before clearing the stale lock and retrying. Any saved executable named in an error can be used for manual recovery.

### Manual verification on macOS

Use the manual flow until the install and rollback procedure has native validation. In a fresh directory, select the archive for your Mac (`darwin-arm64` for Apple silicon or `darwin-amd64` for Intel). Use the 64-digit SHA-256 from the trusted release channel. Run the executable from its verified versioned directory and keep the previous verified directory for manual rollback. Release candidates have no Developer ID signature or Apple notarization and may be blocked by local policy.

```bash
set -e
archive=tgsh-open-v0.1.0-rc.1-darwin-arm64.tar.gz
sha='paste the trusted SHA-256 here'
printf '%s  %s\n' "$sha" "$archive" | shasum -a 256 -c -
tar -xzf "$archive"
cd "${archive%.tar.gz}"
shasum -a 256 -c SHA256SUMS
./tgsh-open --version
```

`PROVENANCE.txt` records the public source repository, exact commit, tag when used, commit timestamp, Go version and build options. For a fork, the Actions run identifies the fork. Compare the commit with the expected revision and `--version` with `version` in that file. `SHA256SUMS` covers the executable and the other package files apart from the manifest itself. `LICENSE` contains the project MIT license. `MODULES.tsv` lists the linked module paths, versions and Go module checksums. `licenses/` contains their license and notice files and those for Go. `LICENSES.sha256` binds their paths and contents to the executable; see [license coverage and its limits](#license-coverage-and-its-limits).

## Use with Codex or Claude Code

tgsh-open runs on your computer. Online commands connect to Telegram. tgsh-open itself does not send your messages, files or archive to AI providers.

If you run commands through an external AI agent such as Codex or Claude Code, it may send parameters, search results, messages, surrounding messages, chat metadata, errors, PDF excerpts or attachments and other files it opens to its provider. Tool results may reach the provider before the agent answers. Check the agent's settings and file access; local search does not guarantee that the agent runs locally. Retrieve only what the task requires, within the chosen account, source and time range.

Your request authorizes that action within its scope; it does not establish other participants' consent or rights to process their data for AI. Consider confidentiality, the rights of other participants and [§1.5 of the Telegram API terms](https://core.telegram.org/api/terms), including the [content licensing terms](https://telegram.org/tos/content-licensing). A local model does not automatically exempt processing from these terms.

Try the bundled fictional examples first. To keep content under your control, ask for a command template with placeholders and run it yourself without giving the agent the output or access to the archive. Enter secrets yourself in a terminal you control: never send an agent application hashes, QR codes, login codes, passwords, sessions, or credentials in settings or proxy URLs.

## Try the bundled data

From the extracted package root, use Bash with `mktemp` and `cmp`. No account, credentials, Telegram connection or Poppler are needed. Keep this shell open for the separate context step.

```bash
set -e
umask 077
demo=$(mktemp -d)
./tgsh-open archive import --db "$demo/history.sqlite" --source desktop examples/result.json
./tgsh-open archive search --db "$demo/history.sqlite" --channel 725 --query 'sample.txt' --kind document --limit 1
./tgsh-open archive extract --db "$demo/history.sqlite" --channel 725 --message 2 > "$demo/sample.txt"
cmp examples/sample.txt "$demo/sample.txt"
```

Expect one `matches` entry with `channel_id: 725`, `message_id: 2`, `filename_match.name: "sample.txt"` and `extractable: true`; `cmp` exits 0. No full archive listing is needed. When you want the saved text, request context separately:

```bash
./tgsh-open archive context --db "$demo/history.sqlite" --channel 725 --message 2 --before 0 --after 0
```

Expect `target.id: 2`, `target.text: "Offline example"` and empty `before`/`after`. Increase neighbor counts only as needed. PDF search uses a separate cache that may be incomplete; an empty result does not prove a phrase is absent. Source agent skills and Codex/Claude Code examples are available in the [public repository](https://github.com/tgsh-app/tgsh-open); they are not included in the binary package.

## Run offline on a clean machine

Use an offline Linux x86-64 environment without Go, gotd/cli or a Telegram account. From the extracted package, run the following command using Bash, GNU coreutils, findutils, and SQLite CLI 3.37 or later with `.dbconfig no_ckpt_on_close` support. If your temporary directory is mounted with `noexec`, set `TMPDIR` to a directory that permits execution.

```bash
./verify.sh
```

The script first checks package and license coverage with `verify-package`, then installs a disposable copy of the executable, runs it with a fresh `HOME`, and checks the version and `doctor`'s missing-configuration status. It imports the synthetic Desktop export, finds message 2 in channel 725, moves the source attachment out of the export directory, and compares the extracted bytes with the original. It then backs up a synthetic schema-v1 archive with committed pages in WAL, migrates a restored copy by importing the sample, and checks both attachments. Finally it restores the unchanged backup to a new path and compares its contents with the old archive. The script checks schema versions, SQLite integrity and foreign keys.

## Verify a prebuilt binary in development or CI

Run the portable smoke check from a source checkout with Go 1.26.8 installed locally. It uses only the Go standard library and needs no Bash, SQLite CLI, Telegram account or network. Use a trusted `tgsh-open` binary that can run on the current OS and architecture. The OS temporary directory must be writable and on a local filesystem that supports file locking and hard links.

```text
go run ./scripts/release/verify-binary.go -expected-version v0.1.0-rc.1 "path with spaces/tgsh-open"
```

On Windows, pass the path to `tgsh-open.exe`. Substitute the version you expect, or omit `-expected-version` to require only a nonempty version. The candidate checks share a one-minute deadline. Set `-timeout 2m` before the binary path if the runner needs more time.

The verifier runs the binary directly with a minimal environment, an empty temporary profile and a temporary working directory. It checks `doctor` with a missing configuration and with missing, nonregular and invalid synthetic session files. On Unix, run as an unprivileged user so the test also checks that a regular session file with mode `0000` yields `session_unreadable` when the OS denies reads.

The verifier imports a synthetic Desktop export using paths with spaces and Unicode. It checks that an `America/New_York` date filter finds the message on its local date, that `archive index-pdf` reports the missing `pdftotext` dependency, and that attachment extraction still returns the exact bytes after the source is removed. It checks that a malformed `result.json` fails without creating an archive. It removes its workspace on success or failure and exits nonzero if a check fails.

For the Windows session ACL check, use a fresh directory on NTFS and the same ordinary account that runs the candidate. Create `synthetic config.yaml` with `keychain: false` and `app_id: 41` on separate lines, and write dummy text in `gotd.session.default.user.e2d82b69c20f92e586daf09225696352.json` beside it. Run `doctor --account default --config "synthetic config.yaml"` and expect exit 1 with `session_invalid`. Use the file's Security properties or `icacls` to deny that account read access to the dummy session. Repeat `doctor` and expect exit 1 with `session_unreadable`. Remove the deny entry and repeat to confirm `session_invalid`, then delete the fixture directory.

This check covers offline CLI behavior. The extracted Linux package's `verify.sh` also covers package integrity, migration and rollback. Use a network-disabled runner when you need enforced network isolation for the candidate process.

Run `go test ./scripts/release/...` for tests of the portable verifier, release archive integrity, binary formats and ZIP packaging. In offline CI, set `GOTOOLCHAIN=local`, `GOPROXY=off` and `GOSUMDB=off` for the Go invocations.

## Back up and restore your SQLite databases

Close applications using the databases and pause scheduled jobs before an upgrade. Keep the old binary and back up each archive or inventory database while all writers are stopped. These commands use the separately installed `sqlite3` CLI and SQLite's `.backup` API, as in the Linux smoke. Leave any `-wal`, `-shm` or `-journal` files next to the source so SQLite can read committed WAL data. Keep backups private and run in a private local directory with fresh backup, trial and restore filenames. Stop if a command fails.

```text
sqlite3 -batch -bail -readonly "archive data.sqlite" '.backup archive.before-rc.sqlite'
sqlite3 -batch -bail -readonly archive.before-rc.sqlite 'PRAGMA integrity_check; PRAGMA foreign_key_check; PRAGMA user_version;'
sqlite3 -batch -bail archive.trial.sqlite '.restore archive.before-rc.sqlite'
```

Expect `ok`, no foreign-key rows, and the original schema version. Try the candidate on `archive.trial.sqlite`. A successful write such as `archive import` can migrate a supported old archive. Verify familiar search results and extract an attachment. Check the trial again with the same PRAGMAs and keep the original and backup until validation is complete.

To roll back after a migration, stop the applications again, roll back the executable, and restore the pre-upgrade backup to a fresh path. Verify integrity, foreign keys and the original schema version, then point the restored executable's `--db` at the restored database. Keep the upgraded database separately if it has writes made since the backup.

```text
sqlite3 -batch -bail archive.restored.sqlite '.restore archive.before-rc.sqlite'
sqlite3 -batch -bail -readonly archive.restored.sqlite 'PRAGMA integrity_check; PRAGMA foreign_key_check; PRAGMA user_version;'
```

## Connect your own Telegram account

The name **tgsh-open** identifies this CLI. Telegram associates the application name with the selected API `app_id`; it is separate from the device fields sent by tgsh-open: `device_model = tgsh-open (GOARCH)`, `system_version = GOOS`, `app_version =` the executable version, and language codes `en`. `GOARCH` and `GOOS` are the binary's architecture and OS (for example `amd64` and `linux`), not your account name or a detected OS release. The external `tg` client supplies its own identification settings.

QR login creates a new session with your application credentials; external `tg` login saves the selected label's session in its existing configuration; online commands with an existing session reuse that authorization. An application ID identifies an API application, not the Telegram user. A label or local session profile selects files and an expected owner; it does not sign in or switch the owner of a session. Publisher login availability is unconfirmed: `--publisher` alone supplies no credentials and is not a ready sign-in path.

Online commands require network access and a file-backed user session. Use native `account login` with your own Telegram API ID and hash or create a session with gotd/cli v0.12.1. Keep the session file beside the YAML. Pass `--account default` for the main session or the label of a named user session. Set `--config FILE` to select the YAML explicitly. On Linux the default is `$XDG_CONFIG_HOME/gotd/gotd.cli.yaml` or `$HOME/.config/gotd/gotd.cli.yaml`. [Native QR sign-in](https://github.com/tgsh-app/tgsh-open#sign-in-with-a-new-qr-session) · [gotd/cli setup](https://github.com/gotd/cli/blob/v0.12.1/README.md#quick-start) · [Telegram application credentials](https://core.telegram.org/api/obtaining_api_id)

For the Windows candidate the default is `%APPDATA%\gotd\gotd.cli.yaml`. For macOS candidates it is `$HOME/Library/Application Support/gotd/gotd.cli.yaml`. On macOS set `keychain: false` to use a file-backed session. Restrict session and configuration files to the account that needs them. On Unix use owner-only files (mode `0600`) in an owner-only directory (mode `0700`). On Windows use the NTFS ACL to limit access. `doctor` checks readability and local session validity. Check the permissions or ACL separately for access by other users.

A complete `app_id` and `app_hash` pair in the selected gotd/cli configuration takes precedence. You can also supply your own `APP_ID` and `APP_HASH` through the environment. `tgsh-open doctor --account default` checks local configuration and session readability. Live commands verify authorization with Telegram.

For online commands that accept a proxy, use a `socks5://` or `socks5h://` URL with a host and numeric port. The order is `--proxy URL`, `TG_PROXY`, then the account's `proxy` in YAML. Explicit `--proxy=` selects the YAML setting. An empty effective setting uses a direct connection.

## Build the candidate offline

Use a full local checkout with clean tracked files on Linux, Git, Bash, GNU tar, gzip, GNU coreutils and findutils, and an installed Go 1.26.8 toolchain on `PATH`. The Linux amd64 target also uses `readelf`. The build needs the module graph and dependency sources in the local Go module cache. Set `GOMODCACHE` explicitly if using a separate prewarmed cache. The builder requires the exact version in the selected commit's `scripts/release/go-version` and rejects other versions before module verification or compilation. It disables Go downloads and uses `git archive` of the selected commit. Untracked files, Git metadata and checkout configuration stay outside the package. Go module replacements are rejected. All targets build with `CGO_ENABLED=0`. Windows and macOS cross-builds use the Linux Go toolchain and its standard library.

```bash
set -e
revision=$(git rev-parse --verify HEAD)
output=$(mktemp -d)
scripts/release/build-linux-amd64.sh "$revision" "$output/rc"
(cd "$output/rc" && sha256sum --check --strict *.tar.gz.sha256)
```

The two-argument invocation builds Linux amd64. To build a single cross target, pass `windows-amd64`, `darwin-arm64` or `darwin-amd64` as the third argument.

```bash
scripts/release/build-linux-amd64.sh "$revision" "$output/rc-windows" windows-amd64
(cd "$output/rc-windows" && sha256sum --check --strict *.zip.sha256)
```

Pass an existing version tag such as `v0.1.0-rc.1` or `refs/tags/v0.1.0-rc.1` in place of the full commit ID. Tag names start with `v` and a digit, followed by ASCII letters, digits, dots, underscores, plus signs or hyphens. The selected tag is resolved to its commit and used for `--version`. A full commit ID gives `commit-<full ID>`. The selected revision must contain the same builder script as the checkout. Each invocation needs a fresh output directory under an existing parent directory.

Rebuild with the same revision or tag, target, pinned Go toolchain and GNU tools, then compare the archives with `cmp`. The packaged Linux `verify-package` checker uses `-trimpath` and an empty linker build ID (`-ldflags=-buildid=`) to remove path-dependent build ID bytes. Its contents remain covered by `SHA256SUMS` and the outer archive checksum. Review the archive contents, including `PROVENANCE.txt`, `MODULES.tsv`, `LICENSES.sha256`, `licenses/` and the three files under `examples/`. The builder checks static ELF linkage for Linux, PE or Mach-O headers for cross targets, and embedded Go target settings and local build paths for every target. Run the package and native checks separately on the target OS.

### Check final-package reproducibility

This explicit integration test needs a clean checkout containing the test at the selected full commit, Go 1.26.8 and the same prewarmed module cache as the builder. It makes two clean local clones and uses different checkout and temporary paths. It builds all four targets twice, verifies each final archive's contents, checksums, provenance and license coverage, then compares the complete archives and adjacent checksum files byte for byte. It also checks that reported Go versions 1.26.0 and 1.26.9 fail at the version guard, with no module verification, compilation or output directory. It uses ordinary candidates and no publisher credentials. The eight builds are opt-in and add no work to ordinary `go test`.

```bash
set -euo pipefail
revision=$(git rev-parse --verify HEAD)
results=$(mktemp -d)
export GOENV=off GOTOOLCHAIN=local GOWORK=off GOPROXY=off GOSUMDB=off
bash scripts/release/test-candidate-reproducibility.sh "$revision" "$results/repro"
cat "$results/repro/SHA256SUMS"
```

Packages and per-target logs remain under the result directory, including after a failure. Repeat with a new result directory for another run. Run the same full commit on two independent Linux machines with the pinned Go toolchain and matching GNU tools; compare their saved `SHA256SUMS` files with `cmp` and retain the archives as evidence. To check a genuinely different installed Go, put its `bin` directory first on `PATH` and invoke the builder with a fresh output path: it must fail with `Use the installed Go 1.26.8 toolchain` and create no output directory. Run the native checks described above separately for each target. This test creates no tag or release.

## Build a private publisher candidate

The public release workflow and regular self-builds use only personal application credentials for native QR sign-in. A separate local builder prepares a private candidate on Linux with the same revision, target, toolchain and attribution checks. Use a protected file outside Git with the decimal application ID on the first line and a 32-digit hexadecimal application hash on the second line. Use Unix line endings and mode `0600` or `0400`. A trusted producer can also pipe the two lines to stdin. Keep credential values out of shell arguments, environment variables, history and terminal transcripts.

```bash
revision=$(git rev-parse --verify HEAD)
scripts/release/build-publisher-candidate.sh "$revision" "$private_dir/candidate" < "$protected_pair_file"
```

Set `private_dir` to an existing owner-only directory outside the checkout and `protected_pair_file` to the input file. The optional target argument works as for the stock builder. The result is a private directory with the executable, provenance, module inventory, notices and checksums. The builder embeds the input from a temporary file and uses a separate temporary Go build cache. Both normally disappear on exit. Use a protected temporary filesystem outside the checkout and check it after a forced stop. The executable contains recoverable credentials. Treat copies and backups of it as sensitive. The values stay out of build flags and provenance.

With a configured candidate, `account login --online --config FILE --publisher` reads `{}` or password-only JSON from redirected stdin. A complete valid personal pair always wins when provided. An incomplete or invalid pair fails before connecting. The resulting publisher session's YAML retains the application ID for the session filename and leaves `app_hash` empty. Subsequent commands use the saved session through the existing YAML/environment rules. Leave `APP_ID` unset to use the stored ID. Keep the YAML and session file private. The password stays out of YAML, and `TG_PROXY` works as for personal native sign-in.

Use only synthetic values for this check. Availability with real publisher credentials is unconfirmed; this describes a build mechanism, not a ready publisher sign-in service. Enabling it with real credentials requires a successful authorized run with those credentials and explicit permission to distribute the configured executable.

### Verify the two builds offline

On Linux amd64, use a clean checkout of the revision containing both builders, Go 1.26.8 with a prewarmed module cache, and util-linux `script` for a pseudoterminal. Run in a network-disabled environment. The probes set an intentionally invalid `TG_PROXY` so a successful credential selection stops before a connection or session write. They generate a synthetic pair and share the same destination, which must stay absent.

```bash
set -euo pipefail
umask 077
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
revision=$(git rev-parse --verify HEAD)
export GOENV=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off

printf '%s\n' "$(( (1 << 31) - 953 ))" > "$work/pair"
printf %s 'tgsh-open publisher QR fixture' | sha256sum | cut -c1-32 >> "$work/pair"
printf '{}\n' > "$work/empty.json"
printf '{"app_id":1}\n' > "$work/partial.json"
awk 'NR == 1 { id = $0 - 1 } NR == 2 {
    printf "{\"app_id\":%d,\"app_hash\":\"%s\"}\n", id, toupper($0)
}' "$work/pair" > "$work/personal.json"

scripts/release/build-linux-amd64.sh "$revision" "$work/stock" > "$work/stock.log" 2>&1
scripts/release/build-publisher-candidate.sh "$revision" "$work/private" \
    < "$work/pair" > "$work/private.log" 2>&1
tar -xzf "$work/stock/tgsh-open-commit-$revision-linux-amd64.tar.gz" -C "$work"
stock="$work/tgsh-open-commit-$revision-linux-amd64/tgsh-open"
candidate="$work/private/tgsh-open"
(cd "$work/private" && sha256sum --check --strict --quiet SHA256SUMS)
"$stock" --version > "$work/stock.version"
"$candidate" --version > "$work/private.version"
cmp "$work/stock.version" "$work/private.version"
grep -Fq -- "commit-$revision" "$work/private.version"
go version -m "$stock" "$candidate" > "$work/build-info"

check_absent() {
    if "$@"; then
        printf '%s\n' 'Synthetic publisher credential found in source or diagnostics.' >&2
        return 1
    else
        test "$?" -eq 1
    fi
}

probe() {
    if QR_BIN=$1 QR_INPUT=$2 QR_DEST="$work/new/account.yaml" QR_OPT_IN=$3 \
        QR_RESULT="$work/result.json" TERM=xterm TG_PROXY=invalid \
        script -q -e -c 'exec "$QR_BIN" account login --online --config "$QR_DEST" ${QR_OPT_IN:+--publisher} < "$QR_INPUT" > "$QR_RESULT"' \
        /dev/null < /dev/null > "$work/preflight.log"; then
        return 1
    else
        test "$?" -eq 1
    fi
    grep -Fq -- "$4" "$work/preflight.log"
    test ! -s "$work/result.json"
    test ! -e "$work/new"
    check_absent grep -Fq -f "$work/pair" "$work/preflight.log" "$work/result.json"
}

probe "$stock" "$work/empty.json" yes 'publisher application credentials are unavailable'
probe "$candidate" "$work/empty.json" '' 'provide a positive'
probe "$candidate" "$work/partial.json" yes 'provide a positive'
probe "$candidate" "$work/empty.json" yes 'invalid TG_PROXY'
probe "$stock" "$work/personal.json" yes 'invalid TG_PROXY'
check_absent git grep -Fq -f "$work/pair" "$revision" -- .
check_absent grep -Fq -f "$work/pair" "$work/stock.log" "$work/private.log" "$work/build-info" \
    "$work/stock.version" "$work/private.version" \
    "$work/private/PROVENANCE.txt" "$work/private/MODULES.tsv" "$work/private/SHA256SUMS"
```

Run `go test -mod=readonly ./cmd/tgsh-open ./internal/gotdconfig` in the same offline environment to check exact credential precedence, validation, redacted errors and session persistence with a simulated authorization. The probes and tests use no Telegram account.
