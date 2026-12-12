# tgsh-open for Linux amd64

**English** · [Русский](README.ru.md)

This candidate targets 64-bit x86 Linux (`x86_64`, `GOAMD64=v1`). The static executable includes SQLite and runs without Go or shared libraries. A minimum Linux kernel or distribution version has yet to be established. Use a local filesystem with file locking and hard links for the databases and test workspace. Named IANA time zones require system zoneinfo data. PDF text indexing additionally requires Poppler's `pdftotext` on `PATH`.

## Verify and install

Put the archive and its companion `.sha256` file in a directory of their own. Verify the SHA-256 against a checksum obtained through a trusted channel before extracting. Use GNU tar, gzip and coreutils on Linux.

```bash
set -e
sha256sum --check --strict tgsh-open-*-linux-amd64.tar.gz.sha256
tar -tzf tgsh-open-*-linux-amd64.tar.gz
tar -xzf tgsh-open-*-linux-amd64.tar.gz
cd tgsh-open-*-linux-amd64/
sha256sum --check --strict SHA256SUMS
install -D -m 755 tgsh-open "$HOME/.local/bin/tgsh-open"
"$HOME/.local/bin/tgsh-open" --version
```

`PROVENANCE.txt` records the public source repository, exact commit, tag when used, source commit timestamp, Go version and build options. Compare the commit with the expected revision. The output of `--version` matches `version` in that file. `SHA256SUMS` covers the executable and all other package files apart from the manifest itself. `LICENSE` is the project MIT license. `MODULES.tsv` lists the linked module paths, versions and Go module checksums. `licenses/` contains their license and notice files along with those for Go.

## Run offline on a clean machine

Use an offline Linux x86-64 environment without Go, gotd/cli or a Telegram account. From the extracted package, run the following command using Bash, GNU coreutils, findutils, and SQLite CLI 3.37 or later with `.dbconfig no_ckpt_on_close` support. If your temporary directory is mounted with `noexec`, set `TMPDIR` to a directory that permits execution.

```bash
./verify.sh
```

The script installs a disposable copy of the executable, runs it with a fresh `HOME`, and checks the version and `doctor`'s missing-configuration status. It imports the synthetic Desktop export, finds message 2 in channel 725, moves the source attachment out of the export directory, and compares the extracted bytes with the original. It then backs up a synthetic schema-v1 archive with committed pages in WAL, migrates a restored copy by importing the sample, and checks both attachments. Finally it restores the unchanged backup to a new path and compares its contents with the old archive. The script checks schema versions, SQLite integrity and foreign keys.

## Verify a prebuilt binary in development or CI

Run the portable smoke check from a source checkout with Go 1.26 installed locally. It uses only the Go standard library and needs no Bash, SQLite CLI, Telegram account or network. Use a trusted `tgsh-open` binary that can run on the current OS and architecture. The OS temporary directory must be writable and on a local filesystem that supports file locking and hard links.

```text
go run ./scripts/release/verify-binary.go -expected-version v0.1.0-rc.1 "path with spaces/tgsh-open"
```

On Windows, pass the path to `tgsh-open.exe`. Substitute the version you expect, or omit `-expected-version` to require only a nonempty version. The candidate checks share a one-minute deadline. Set `-timeout 2m` before the binary path if the runner needs more time.

The verifier runs the binary directly with a minimal environment, an empty temporary profile and a temporary working directory. It expects `doctor` to report `config_missing`. It imports a synthetic Desktop export, checks the search hit, deletes the source attachment and compares the extracted bytes. It also checks that a malformed `result.json` fails without creating an archive. The verifier uses paths with spaces, removes its workspace on success or failure, and exits nonzero if a check fails.

This check covers offline CLI behavior. The extracted Linux package's `verify.sh` also covers package integrity, migration and rollback. Use a network-disabled runner when you need enforced network isolation for the candidate process.

Run `go test ./scripts/release` for the verifier's tests with an offline stand-in executable. In offline CI, set `GOTOOLCHAIN=local` and `GOPROXY=off` for the Go invocations.

## Back up and restore your SQLite databases

Close applications using the databases and pause scheduled jobs before an upgrade. Keep the old binary and make a backup of each archive or inventory database while all writers are stopped. Use SQLite's backup API through `.backup`. If `-wal`, `-shm` or `-journal` files exist, leave them alongside the source so SQLite can read the complete state. A copy of the main file alone can miss committed WAL data. Keep the backup private and use fresh backup, trial and restore paths.

```bash
set -e
sqlite3 -batch -bail -readonly archive.sqlite '.backup archive.before-rc.sqlite'
sqlite3 -batch -bail -readonly archive.before-rc.sqlite \
  'PRAGMA integrity_check; PRAGMA foreign_key_check; PRAGMA user_version;'
sqlite3 -batch -bail archive.trial.sqlite '.restore archive.before-rc.sqlite'
```

Expect `ok`, no foreign-key rows, and the original schema version. Try the candidate on `archive.trial.sqlite`. A successful write such as `archive import` can migrate a supported old archive. Verify familiar search results and extract an attachment. Check the trial again with the same PRAGMAs and keep the original and backup until validation is complete.

To roll back, quiesce the applications again and restore the pre-upgrade backup to a fresh path. Check its integrity and schema version, then point the previous binary's `--db` at that path. Restoring to a fresh path keeps the restored database clear of journals from the upgraded database.

```bash
sqlite3 -batch -bail archive.restored.sqlite '.restore archive.before-rc.sqlite'
sqlite3 -batch -bail -readonly archive.restored.sqlite \
  'PRAGMA integrity_check; PRAGMA foreign_key_check; PRAGMA user_version;'
```

## Connect your own Telegram account

Online commands require network access and a file-backed user session created separately with gotd/cli v0.12.1. Install `tg`, obtain your own Telegram API ID and hash, then initialize and sign in with gotd/cli. Keep the session file beside the YAML. Pass `--account default` for the main session or the label of a named user session. Set `--config FILE` to select the YAML explicitly. On Linux the default is `$XDG_CONFIG_HOME/gotd/gotd.cli.yaml` or `$HOME/.config/gotd/gotd.cli.yaml`. [gotd/cli setup](https://github.com/gotd/cli/blob/v0.12.1/README.md#quick-start) · [Telegram application credentials](https://core.telegram.org/api/obtaining_api_id)

A complete `app_id` and `app_hash` pair in the selected gotd/cli configuration takes precedence. You can also supply your own `APP_ID` and `APP_HASH` through the environment. `tgsh-open doctor --account default` checks local configuration and session readability. Live commands verify authorization with Telegram.

For online commands that accept a proxy, use a `socks5://` or `socks5h://` URL with a host and numeric port. The order is `--proxy URL`, `TG_PROXY`, then the account's `proxy` in YAML. Explicit `--proxy=` selects the YAML setting. An empty effective setting uses a direct connection.

## Build the candidate offline

Use a full local checkout with clean tracked files, Git, Bash, GNU tar, gzip, GNU coreutils and findutils, `readelf`, and an installed Go 1.26.x toolchain on `PATH`. The build needs the module graph and dependency sources in the local Go module cache. Set `GOMODCACHE` explicitly if using a separate prewarmed cache. The builder disables Go downloads and uses `git archive` of the selected commit. Untracked files, Git metadata and checkout configuration stay outside the package. Go module replacements are rejected.

```bash
set -e
revision=$(git rev-parse --verify HEAD)
output=$(mktemp -d)
scripts/release/build-linux-amd64.sh "$revision" "$output/rc"
(cd "$output/rc" && sha256sum --check --strict *.tar.gz.sha256)
```

Pass an existing version tag such as `v0.1.0-rc.1` or `refs/tags/v0.1.0-rc.1` in place of the full commit ID. Tag names start with `v` and a digit, followed by ASCII letters, digits, dots, underscores, plus signs or hyphens. The selected tag is resolved to its commit and used for `--version`. A full commit ID gives `commit-<full ID>`. The selected revision must contain the same builder script as the checkout. Each invocation needs a fresh output directory under an existing parent directory.

Rebuild with the same revision or tag, Go patch version and GNU tools, then compare the archives with `cmp`. To review package contents, use the tar listing, inspect `PROVENANCE.txt`, `MODULES.tsv`, `licenses/` and the three files under `examples/`, and run the clean-machine check above. The builder checks the ELF architecture and static linkage, checks for embedded local build paths, and packs only selected tracked documents and fixtures, license notices and generated release files.
