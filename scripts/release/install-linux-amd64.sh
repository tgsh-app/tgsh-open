#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C
unset TAR_OPTIONS
umask 077

fail() {
    printf '%s\n' "$*" >&2
    exit 1
}

usage() {
    fail 'Usage: install-linux-amd64.sh ARCHIVE TRUSTED_SHA256 TARGET_DIR
       install-linux-amd64.sh --rollback TARGET_DIR'
}

case ${1-} in
    --rollback) [[ $# == 2 ]] || usage; target=$2 ;;
    *) [[ $# == 3 ]] || usage; target=$3 ;;
esac
[[ -n $target ]] || usage
[[ $(uname -s) == Linux && $(uname -m) == x86_64 ]] || fail 'Run on Linux x86-64.'
while [[ $target != / && $target == */ ]]; do target=${target%/}; done

work= stage=
updating=false
cleanup() {
    # A moved rollback copy and a still-staged binary mean the update stopped
    # between the two renames. Restore the rollback state before unlocking.
    if $updating && [[ ! -e $stage/displaced && -e $stage/next ]]; then
        if [[ -f $stage/older ]]; then
            mv -fT -- "$stage/older" "$previous" || stage=
        else
            rm -- "$previous" || stage=
        fi
        if [[ -z $stage ]]; then
            printf 'Rollback cleanup failed. Inspect the saved files in %s\n' "$lock" >&2
        fi
    fi
    if [[ -n $stage ]]; then rm -rf -- "$stage"; fi
    if [[ -n $work ]]; then rm -rf -- "$work"; fi
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

sha256() {
    local sum
    sum=$(sha256sum < "$1") || return
    printf '%s\n' "${sum%% *}"
}

extract_member() {
    local member=$1 output=$2 listing
    listing=$(tar -tvzf "$work/archive.tar.gz" -- "$member") || fail "Missing package member: $member"
    [[ $listing == -* && $listing != *$'\n'* ]] || fail "Expected one regular package member: $member"
    tar -xOzf "$work/archive.tar.gz" -- "$member" > "$output"
    [[ -s $output ]] || fail "Empty package member: $member"
}

binary=$target/tgsh-open
previous=$binary.previous
lock=$target/.tgsh-open-install.lock

if [[ $1 != --rollback ]]; then
    archive=$1 trusted_sha256=$2 name=${1##*/}
    [[ $trusted_sha256 =~ ^[0-9A-Fa-f]{64}$ ]] || fail 'Provide a trusted 64-digit SHA-256.'
    [[ $name =~ ^tgsh-open-[A-Za-z0-9._+-]+-linux-amd64\.tar\.gz$ && -f $archive ]] ||
        fail 'Provide a local tgsh-open Linux amd64 release archive with its original filename.'
    root=${name%.tar.gz}

    # Hash a private snapshot so extraction uses the same bytes that were verified.
    work=$(mktemp -d)
    cp -- "$archive" "$work/archive.tar.gz"
    archive_sha256=$(sha256 "$work/archive.tar.gz")
    [[ $archive_sha256 == "${trusted_sha256,,}" ]] || fail 'Archive SHA-256 mismatch.'
    extract_member "$root/SHA256SUMS" "$work/SHA256SUMS"
    extract_member "$root/tgsh-open" "$work/tgsh-open"

    entry='^([0-9a-f]{64})  \./(.+)$'
    binary_sha256=
    while IFS= read -r line || [[ -n $line ]]; do
        [[ $line =~ $entry ]] || fail 'Invalid SHA256SUMS entry.'
        if [[ ${BASH_REMATCH[2]} == tgsh-open ]]; then
            [[ -z $binary_sha256 ]] || fail 'Duplicate executable entry in SHA256SUMS.'
            binary_sha256=${BASH_REMATCH[1]}
        fi
    done < "$work/SHA256SUMS"
    actual_sha256=$(sha256 "$work/tgsh-open")
    [[ -n $binary_sha256 && $actual_sha256 == "$binary_sha256" ]] || fail 'Executable SHA-256 mismatch or missing SHA256SUMS entry.'

    mkdir -p -- "$target"
fi

[[ -d $target && ! -L $target ]] || fail 'The target must be an ordinary directory.'
mkdir -- "$lock" || fail "Cannot lock the target directory: $lock"
stage=$lock
for path in "$binary" "$previous"; do
    [[ ! -L $path && ( ! -e $path || ( -f $path && -x $path ) ) ]] ||
        fail "Expected a regular executable at $path"
done

if [[ $1 == --rollback ]]; then
    [[ -f $previous ]] || fail 'No previous executable to restore.'
    install -m 755 -- "$previous" "$stage/next"
    mv -fT -- "$stage/next" "$binary"
    printf 'Restored %s\n' "$binary"
    exit 0
fi

if [[ -f $binary ]] && installed_sha256=$(sha256 "$binary" 2>/dev/null) && [[ $installed_sha256 == "$actual_sha256" ]]; then
    printf 'Already installed %s\n' "$binary"
    exit 0
fi

install -m 755 -- "$work/tgsh-open" "$stage/next"
if [[ -f $binary ]]; then
    # Same-filesystem renames keep the live path available during replacement.
    ln -- "$binary" "$stage/displaced"
    if [[ -f $previous ]]; then ln -- "$previous" "$stage/older"; fi
    updating=true
    mv -fT -- "$stage/displaced" "$previous"
    mv -fT -- "$stage/next" "$binary"
else
    [[ ! -e $previous ]] || fail 'Restore the previous executable before updating this target.'
    mv -fT -- "$stage/next" "$binary"
fi
printf 'Installed %s\n' "$binary"
