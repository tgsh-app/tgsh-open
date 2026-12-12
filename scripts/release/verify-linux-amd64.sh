#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C TZ=UTC
umask 077

fail() {
    printf '%s\n' "$*" >&2
    exit 1
}

[[ $# == 0 ]] || fail 'Run verify.sh from the extracted release package.'
[[ $(uname -s) == Linux && $(uname -m) == x86_64 ]] || fail 'Run on Linux x86-64.'
package=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
work=$(cd -- "$work" && pwd -P)

cd -- "$package"
for file in tgsh-open README.md README.ru.md LICENSE PROVENANCE.txt MODULES.tsv SHA256SUMS verify.sh \
    examples/result.json examples/sample.txt examples/legacy-archive.sql; do
    [[ -s $file ]] || fail "Missing release file: $file"
done
unexpected=$(find . -mindepth 1 ! -type d ! -type f -print)
[[ -z $unexpected ]] || fail 'The package must contain only regular files and directories.'
shopt -s dotglob
for entry in *; do
    case $entry in
        tgsh-open|README.md|README.ru.md|LICENSE|PROVENANCE.txt|MODULES.tsv|SHA256SUMS|verify.sh|examples|licenses) ;;
        *) fail 'Unexpected file or directory at the package root.' ;;
    esac
done
for entry in examples/*; do
    case $entry in
        examples/result.json|examples/sample.txt|examples/legacy-archive.sql) ;;
        *) fail 'Unexpected example fixture.' ;;
    esac
done
find . -type f ! -path './SHA256SUMS' -print0 | sort -z | xargs -0 sha256sum > "$work/actual-sums"
cmp -- SHA256SUMS "$work/actual-sums"
version=$(sed -n 's/^version=//p' PROVENANCE.txt)
toolchain=$(sed -n 's/^toolchain=//p' PROVENANCE.txt)
[[ -n $version && $toolchain =~ ^go1\.26\.[0-9]+$ ]] || fail 'Invalid release provenance.'
[[ -s licenses/go/$toolchain/LICENSE && -s licenses/go/$toolchain/PATENTS ]] ||
    fail 'The package is missing the Go license or patent notice.'
while IFS=$'\t' read -r module module_version checksum; do
    [[ $checksum == h1:* && -d licenses/modules/$module@$module_version ]] ||
        fail 'The package is missing a module checksum or license directory.'
done < MODULES.tsv

# Install only the executable. Run it outside the package with a fresh HOME.
cd -- "$work"
mkdir -- home bin export
install -m 755 -- "$package/tgsh-open" bin/tgsh-open
run() {
    env -i HOME="$work/home" PATH=/usr/bin:/bin LC_ALL=C TZ=UTC "$work/bin/tgsh-open" "$@"
}
printf '{\n  "version": "%s"\n}\n' "$version" > version.json
run --version > installed-version.json
cmp -- version.json installed-version.json
result=0
run doctor --account default > doctor.json || result=$?
[[ $result == 1 ]] || fail 'Expected doctor to report missing configuration.'
grep -Fq '"status": "config_missing"' doctor.json

cp -- "$package/examples/"{result.json,sample.txt} export/
run archive import --db sample.sqlite --source desktop export/result.json > /dev/null
run archive search --db sample.sqlite --query 'Offline example' > search.json
grep -Eq '^[[:space:]]*"channel_id": 725,?$' search.json
grep -Eq '^[[:space:]]*"message_id": 2,?$' search.json
grep -Eq '^[[:space:]]*"extractable": true,?$' search.json
mv -- export/sample.txt source-attachment.txt
run archive extract --db sample.sqlite --channel 725 --message 2 > attachment.txt
cmp -- source-attachment.txt attachment.txt
mv -- source-attachment.txt export/sample.txt
printf '%s\n' 'Offline import, search and attachment comparison passed.'

sql() {
    sqlite3 -batch -bail -init /dev/null "$@"
}
check_db() {
    local db=$1 expected=$2 integrity foreign_keys schema
    integrity=$(sql -readonly "$db" 'PRAGMA integrity_check;')
    foreign_keys=$(sql -readonly "$db" 'PRAGMA foreign_key_check;')
    schema=$(sql -readonly "$db" 'PRAGMA user_version;')
    [[ $integrity == ok && -z $foreign_keys && $schema == "$expected" ]] ||
        fail "Integrity, foreign key or schema check failed for $db."
}

# Keep committed data in the WAL when the creating connection closes. SQLite's
# backup API must then include it, even with no checkpoint before the backup.
cp -- "$package/examples/legacy-archive.sql" .
sql legacy.sqlite '.dbconfig no_ckpt_on_close on' '.read legacy-archive.sql' > /dev/null
[[ -s legacy.sqlite-wal ]] || fail 'Expected committed legacy pages in the WAL.'
sql -readonly legacy.sqlite '.backup backup.sqlite'
sql trial.sqlite '.restore backup.sqlite'
printf 'Legacy synthetic attachment.\n' > legacy-expected.txt
legacy_digest=$(sql -readonly backup.sqlite "SELECT digest FROM message_observations
    WHERE channel_id = 725 AND message_id = 1 AND source = 'desktop';")
legacy_key=channel:725:1:desktop:$legacy_digest
check_legacy_attachment() {
    run archive extract --db "$1" --observation "$legacy_key" > legacy-actual.txt
    cmp -- legacy-expected.txt legacy-actual.txt
}

check_db backup.sqlite 1
check_db trial.sqlite 1
check_legacy_attachment trial.sqlite
run archive import --db trial.sqlite --source desktop export/result.json > /dev/null
current=$(sql -readonly sample.sqlite 'PRAGMA user_version;')
[[ $current -gt 1 ]] || fail 'The candidate must use a later schema than the fixture.'
check_db trial.sqlite "$current"
check_legacy_attachment trial.sqlite
run archive extract --db trial.sqlite --channel 725 --message 2 > upgraded-attachment.txt
cmp -- export/sample.txt upgraded-attachment.txt

# Restore to a new path so the migrated database and any sidecars stay intact.
sql restored.sqlite '.restore backup.sqlite'
check_db legacy.sqlite 1
check_db restored.sqlite 1
check_legacy_attachment restored.sqlite
sql -readonly legacy.sqlite '.dump' > legacy.dump
sql -readonly restored.sqlite '.dump' > restored.dump
cmp -- legacy.dump restored.dump
printf '%s\n' 'WAL backup, migration on a copy and restore to schema v1 passed.'
