#!/usr/bin/env bash
# Run from a clone that already has the source objects, Go and module cache.
set -euo pipefail
export LC_ALL=C TZ=UTC GIT_NO_REPLACE_OBJECTS=1 GIT_NO_LAZY_FETCH=1
export GIT_ALLOW_PROTOCOL=file GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export GOENV=off GOTOOLCHAIN=local GOWORK=off GO111MODULE=on CGO_ENABLED=0
export GOPROXY=off GONOPROXY=none GOSUMDB=off GOVCS='*:off' GOAUTH=off GOFLAGS=''
unset GOOS GOARCH GOAMD64 GOEXPERIMENT
umask 077

fail() {
    printf '%s\n' "$*" >&2
    exit 1
}

[[ $# == 2 ]] || fail 'Usage: clean-candidate.sh FULL_SHA NEW_OUTPUT_DIR'
[[ $(uname -s) == Linux && $(uname -m) == x86_64 ]] || fail 'Run on Linux x86-64.'
sha=$1
[[ $sha =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] || fail 'Pass the full lowercase commit SHA.'
script=$(realpath -- "${BASH_SOURCE[0]}")
repo=$(git -C "$(dirname -- "$script")" rev-parse --show-toplevel)
commit=$(git -C "$repo" rev-parse --verify "$sha^{commit}") || fail 'Selected commit is unavailable locally.'
[[ $commit == "$sha" ]] || fail 'Pass the full commit object ID.'
git -C "$repo" cat-file blob "$commit:scripts/release/clean-candidate.sh" | cmp -s -- - "$script" ||
    fail 'Run this helper from the selected revision.'
parent=$(cd -- "$(dirname -- "$2")" && pwd -P) || fail 'The output parent directory must exist.'
output=$parent/$(basename -- "$2")
[[ ! -e $output && ! -L $output ]] || fail 'Choose a new output directory.'
required_go=$(git -C "$repo" show "$commit:scripts/release/go-version")
[[ $required_go =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail 'Invalid candidate Go version pin.'
[[ $(go env GOVERSION) == "go$required_go" ]] || fail "Use the installed Go $required_go toolchain."

mkdir -- "$output"
checkout=$output/source
if ! (
    git -c core.hooksPath=/dev/null clone --template= --no-hardlinks --no-checkout -- "$repo" "$checkout" &&
        git -C "$checkout" -c core.hooksPath=/dev/null checkout --detach "$commit" &&
        test "$(git -C "$checkout" rev-parse --verify HEAD)" = "$commit"
) > "$output/checkout.log" 2>&1; then
    fail "Clean checkout failed. See $output/checkout.log"
fi

run_logged() {
    local log=$output/$1.log
    shift
    if ! "$@" > "$log" 2>&1; then
        fail "Check failed. See $log"
    fi
}

cd -- "$checkout"
run_logged python-test python3 -B -m unittest discover -s scripts/release -p 'test_*.py'
run_logged go-test go test -mod=readonly -count=1 ./...
run_logged injected bash scripts/release/check-injected.sh
repro=$output/repro
run_logged reproducibility bash scripts/release/test-candidate-reproducibility.sh "$commit" "$repro"
sed 's#  #  repro/first/candidates/#' "$repro/SHA256SUMS" > "$output/SHA256SUMS"

version=commit-$commit
archive=$repro/first/candidates/linux-amd64/tgsh-open-$version-linux-amd64.tar.gz
run_logged verify-linux-amd64 "$repro/verify-package" -archive -expected-version "$version" "$archive"
run_logged accept-cli python3 -B scripts/release/accept-cli.py --archive --expected-version "$version" "$archive"
printf 'Clean checkout, tests and reproducible packages verified. Results in %s\n' "$output"
