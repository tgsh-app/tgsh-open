#!/usr/bin/env bash
# Explicit integration test: real offline builds, never part of ordinary go test.
set -euo pipefail
export LC_ALL=C TZ=UTC GIT_NO_REPLACE_OBJECTS=1 GIT_NO_LAZY_FETCH=1
umask 022

fail() {
    printf '%s\n' "$*" >&2
    exit 1
}

[[ $# == 2 ]] || fail 'Usage: test-candidate-reproducibility.sh FULL_COMMIT NEW_OUTPUT_DIR'
[[ $(uname -s) == Linux ]] || fail 'The release builder requires Linux.'
[[ $1 =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] || fail 'Pass the full commit object ID.'
script=$(realpath -- "${BASH_SOURCE[0]}")
repo=$(git -C "$(dirname -- "$script")" rev-parse --show-toplevel)
commit=$(git -C "$repo" rev-parse --verify "$1^{commit}")
[[ $commit == "$1" ]] || fail 'Pass the full commit object ID.'
if ! git -C "$repo" diff --no-ext-diff --quiet HEAD -- ||
    ! git -C "$repo" diff --no-ext-diff --cached --quiet HEAD --; then
    fail 'Commit or set aside tracked changes before testing.'
fi
git -C "$repo" cat-file blob "$commit:scripts/release/test-candidate-reproducibility.sh" | cmp -s -- - "$script" ||
    fail 'Run the test from the selected source revision.'
output_parent=$(cd -- "$(dirname -- "$2")" && pwd -P)
output=$output_parent/$(basename -- "$2")
[[ ! -e $output && ! -L $output ]] || fail 'Choose a new output directory.'
required_go=$(git -C "$repo" show "$commit:scripts/release/go-version")
[[ $(GOENV=off GOTOOLCHAIN=local go env GOVERSION) == "go$required_go" ]] ||
    fail "Use the installed Go $required_go toolchain."

# Keep both packages and logs for review, also after a failure. The different
# checkout and TMPDIR lengths exercise the single-file checker's build ID.
mkdir -- "$output"
first=$output/first
second="$output/a different path/second"
for directory in "$first" "$second"; do
    mkdir -p -- "$directory/tmp" "$directory/candidates" "$directory/logs"
    git -c core.hooksPath=/dev/null clone --no-hardlinks --no-checkout -- "$repo" "$directory/source"
    git -C "$directory/source" -c core.hooksPath=/dev/null checkout --detach "$commit"
done

# A fake Go executable permits only environment queries. Any attempt to verify
# modules or compile with the wrong version fails this test, even when offline.
mkdir -- "$output/wrong-go"
cat > "$output/wrong-go/go" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
    'env GOVERSION') cat -- "$(dirname -- "$0")/version" ;;
    'env GOMODCACHE') printf '%s/mod-cache\n' "$(dirname -- "$0")" ;;
    'env GOCACHE') printf '%s/build-cache\n' "$(dirname -- "$0")" ;;
    *) printf 'Unexpected Go invocation before version rejection: %s\n' "$*" >&2; exit 99 ;;
esac
EOF
chmod 755 -- "$output/wrong-go/go"
for wrong in go1.26.0 go1.26.9; do
    printf '%s\n' "$wrong" > "$output/wrong-go/version"
    log=$output/wrong-go/$wrong.log
    if PATH="$output/wrong-go:$PATH" TMPDIR="$first/tmp" \
        bash "$first/source/scripts/release/build-linux-amd64.sh" \
        "$commit" "$output/rejected-$wrong" > "$log" 2>&1; then
        fail "The builder accepted $wrong."
    fi
    grep -Fxq -- "Use the installed Go $required_go toolchain (found $wrong)." "$log" ||
        fail "The builder did not reject $wrong at the version guard; see $log."
    [[ ! -e $output/rejected-$wrong ]] || fail 'A rejected build created output.'
done

# Use one standard-library-only host verifier for all final archives. Every
# builder also checks the extracted package before writing its archive.
env GOENV=off GOTOOLCHAIN=local GOWORK=off GO111MODULE=off GOPROXY=off GOSUMDB=off \
    GOVCS='*:off' GOAUTH=off GOFLAGS='' CGO_ENABLED=0 \
    go build -trimpath -o "$output/verify-package" "$first/source/scripts/release/verify-binary.go"
targets=(linux-amd64 windows-amd64 darwin-arm64 darwin-amd64)
for directory in "$first" "$second"; do
    for target in "${targets[@]}"; do
        log=$directory/logs/$target.log
        printf 'Building and checking %s in %s\n' "$target" "$directory"
        TMPDIR="$directory/tmp" bash "$directory/source/scripts/release/build-linux-amd64.sh" \
            "$commit" "$directory/candidates/$target" "$target" > "$log" 2>&1 ||
            fail "Candidate build failed; see $log."
        extension=tar.gz
        [[ $target != windows-amd64 ]] || extension=zip
        archive=$directory/candidates/$target/tgsh-open-commit-$commit-$target.$extension
        "$output/verify-package" -archive -package-only -target "$target" \
            -expected-version "commit-$commit" "$archive" >> "$log" 2>&1 ||
            fail "Final archive verification failed; see $log."
    done
    (
        cd -- "$directory/candidates"
        for target in "${targets[@]}"; do
            extension=tar.gz
            [[ $target != windows-amd64 ]] || extension=zip
            sha256sum -- "$target/tgsh-open-commit-$commit-$target.$extension"
        done
    ) > "$directory/SHA256SUMS"
done

for target in "${targets[@]}"; do
    extension=tar.gz
    [[ $target != windows-amd64 ]] || extension=zip
    archive=$target/tgsh-open-commit-$commit-$target.$extension
    cmp -- "$first/candidates/$archive" "$second/candidates/$archive" ||
        fail "Final packages differ for $target."
    cmp -- "$first/candidates/$archive.sha256" "$second/candidates/$archive.sha256" ||
        fail "Outer checksum files differ for $target."
done
cmp -- "$first/SHA256SUMS" "$second/SHA256SUMS"
cp -- "$first/SHA256SUMS" "$output/SHA256SUMS"
printf 'All four final packages match across clean paths; wrong Go versions were rejected.\n'
printf 'Retained packages, logs and SHA256SUMS in %s\n' "$output"
