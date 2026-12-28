#!/usr/bin/env bash
# Build the version that will be reviewed before the public tag exists.
# Keep the disposable tag and build scratch out of the operator's checkout.
set -euo pipefail
umask 077
export LC_ALL=C TZ=UTC GIT_NO_REPLACE_OBJECTS=1 GIT_NO_LAZY_FETCH=1
export GOENV=off GOWORK=off GOTOOLCHAIN=local CGO_ENABLED=0 GOPROXY=off GOSUMDB=off
export GIT_ALLOW_PROTOCOL=file GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
unset GOOS GOARCH GOAMD64 GOEXPERIMENT
export GOFLAGS='' GONOPROXY=none GOVCS='*:off' GOAUTH=off

fail() { echo "$*" >&2; exit 1; }
[[ $# == 3 ]] || fail 'Usage: stage-tag.sh VERSION FULL_COMMIT NEW_DIRECTORY'
tag=$1
sha=$2
pattern='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$'
[[ ${#tag} -le 128 && $tag =~ $pattern && $tag != "v0.0.0-ci-$sha" ]] ||
    fail 'Expected a version tag.'
git check-ref-format "refs/tags/$tag" || fail 'Invalid tag.'
[[ $sha =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] || fail 'Expected a full commit SHA.'
[[ $(uname -sm) == 'Linux x86_64' ]] || fail 'Run on Linux amd64.'
[[ -n $3 && ! -L $3 ]] || fail "Invalid output directory."
out=$(realpath -m -- "$3")
cd -- "$(dirname -- "$(realpath -- "${BASH_SOURCE[0]}")")/../.."
[[ $out != "$PWD" && $out != "$PWD/"* ]] || fail 'Use a fresh destination outside the checkout.'
[[ $(git rev-parse --verify HEAD) == "$sha" ]] || fail 'HEAD differs from reviewed commit.'
status=$(git status --porcelain --untracked-files=all)
[[ -z $status ]] || fail 'Use a clean checkout.'
if git show-ref --verify --quiet "refs/tags/$tag"; then
    [[ $(git rev-parse --verify "refs/tags/$tag^{commit}") == "$sha" ]] || fail 'Existing local tag differs.'
fi
[[ $(go env GOVERSION) == "go$(cat scripts/release/go-version)" ]] || fail 'Wrong Go toolchain.'
mkdir -- "$out"
mkdir -- "$out/logs" "$out/assets"
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
scratch=$(realpath -- "$scratch")
git -c core.hooksPath=/dev/null clone --template= --no-hardlinks --no-checkout --no-tags -- "$PWD" "$scratch/src"
cd -- "$scratch/src"
git -c core.hooksPath=/dev/null checkout --detach "$sha"
git -c tag.gpgSign=false tag -- "$tag" "$sha"
[[ $(git rev-parse --verify "refs/tags/$tag^{commit}") == "$sha" ]] || fail 'Tag mismatch.'
GO111MODULE=off go build -trimpath -o "$scratch/verifier" ./scripts/release/verify-binary.go
for target in linux-amd64 windows-amd64 darwin-arm64 darwin-amd64; do
    echo "Building $target"
    log="$out/logs/$target.log"
    bash scripts/release/build-linux-amd64.sh "$tag" "$scratch/$target" "$target" > "$log" 2>&1 ||
        fail "Build failed, see $log"
    ext=tar.gz
    [[ $target != windows-amd64 ]] || ext=zip
    name="tgsh-open-$tag-$target"
    file="$name.$ext"
    (cd -- "$scratch/$target" && sha256sum --strict --check "$file.sha256")
    archive="$scratch/$target/$file"
    if [[ $target == linux-amd64 ]]; then
        "$scratch/verifier" -archive -expected-version "$tag" "$archive" >> "$log"
        python3 -B scripts/release/accept-cli.py --archive --expected-version "$tag" "$archive" | tee "$out/logs/e2e.log"
    else
        "$scratch/verifier" -archive -package-only -target "$target" -expected-version "$tag" "$archive" >> "$log"
    fi
    cp -- "$archive" "$archive.sha256" "$out/assets/"
done
(cd -- "$out/assets" && sha256sum -- *) > "$out/SHA256SUMS"
echo "Verified four stock packages and their sidecars. Keep $out for comparison."
