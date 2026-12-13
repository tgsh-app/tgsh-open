#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C TZ=UTC GIT_NO_REPLACE_OBJECTS=1 GIT_NO_LAZY_FETCH=1
umask 022

fail() {
    printf '%s\n' "$*" >&2
    exit 1
}

usage='Usage: build-linux-amd64.sh FULL_COMMIT_OR_VERSION_TAG NEW_OUTPUT_DIR [linux-amd64|windows-amd64|darwin-arm64|darwin-amd64]'
private_publisher=false
if [[ ${1-} == --private-publisher ]]; then
    set +x
    private_publisher=true
    shift
    umask 077
    usage='Usage: build-publisher-candidate.sh FULL_COMMIT_OR_VERSION_TAG NEW_OUTPUT_DIR [linux-amd64|windows-amd64|darwin-arm64|darwin-amd64] < PUBLISHER_PAIR_FILE'
fi
[[ $# == 2 || $# == 3 ]] || fail "$usage"
[[ $(uname -s) == Linux ]] || fail 'The release builder requires Linux.'
target=${3-linux-amd64}
executable=tgsh-open
archive_extension=tar.gz
target_flags=(-buildmode=exe)
case $target in
    linux-amd64|darwin-amd64|darwin-arm64) ;;
    windows-amd64)
        executable=tgsh-open.exe
        archive_extension=zip
        target_flags+=(-tags=timetzdata)
        ;;
    *) fail "$usage" ;;
esac
goos=${target%-*}
goarch=${target##*-}
script=$(realpath -- "${BASH_SOURCE[0]}")
repo=$(git -C "$(dirname -- "$script")" rev-parse --show-toplevel)
output_parent=$(cd -- "$(dirname -- "$2")" && pwd -P)
output=$output_parent/$(basename -- "$2")
[[ ! -e $output && ! -L $output ]] || fail 'Choose a new output directory.'
if $private_publisher; then
    [[ $output_parent != "$repo" && $output_parent != "$repo/"* ]] ||
        fail 'Keep the private candidate outside the source checkout.'
    input_fd=/proc/$$/fd/0
    [[ -f $input_fd || -p $input_fd ]] || fail 'Redirect the publisher pair from a private file or pipe.'
    input_mode=$(stat -Lc '%a:%u' -- "$input_fd")
    [[ $input_mode == "400:$EUID" || $input_mode == "600:$EUID" ]] ||
        fail 'The publisher pair input must be owner-only and owned by the build user.'
    if [[ -f $input_fd ]]; then
        input_path=$(readlink -- "$input_fd")
        [[ $input_path != "$repo/"* ]] || fail 'Keep the publisher pair file outside the source checkout.'
    fi
fi
cd -- "$repo"
if ! git diff --no-ext-diff --quiet HEAD -- || ! git diff --no-ext-diff --cached --quiet HEAD --; then
    fail 'Commit or set aside tracked changes before building.'
fi

tag=
input=${1#refs/tags/}
if [[ $1 =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]]; then
    commit=$(git rev-parse --verify "$1^{commit}")
    [[ $commit == "$1" ]] || fail 'Pass the full commit object ID.'
    version=commit-$commit
elif [[ $input =~ ^v[0-9][A-Za-z0-9._+-]*$ ]]; then
    tag=$input
    commit=$(git rev-parse --verify "refs/tags/$tag^{commit}")
    version=$tag
else
    fail 'Pass a full commit object ID or a version tag such as v0.1.0-rc.1.'
fi
git cat-file blob "$commit:scripts/release/build-linux-amd64.sh" | cmp -s -- - "$script" ||
    fail 'Run the builder from the selected source revision.'
epoch=$(git show -s --format=%ct "$commit")

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
work=$(cd -- "$work" && pwd -P)
if $private_publisher; then
    [[ $work != "$repo" && $work != "$repo/"* ]] || fail 'Use a TMPDIR outside the source checkout.'
    trap 'exit 130' INT
    trap 'exit 143' TERM
fi
source=$work/source
name=tgsh-open-${version}-${target}
package=$work/$name
mkdir -- "$source" "$package" "$package/examples" "$work/home"
git archive --format=tar "$commit" | tar -xf - -C "$source"
unexpected=$(find "$source" ! -type d ! -type f -print -quit)
[[ -z $unexpected ]] || fail 'The source archive must contain only regular files and directories.'

if $private_publisher; then
    (
        cd -- "$source/cmd/tgsh-open"
        set -C
        # A signed 32-bit positive decimal ID, a newline, 32 hex digits and an optional final newline.
        head -c 45 > publisher-qr-pair.txt
        [[ $(wc -c < publisher-qr-pair.txt) -le 44 ]] && awk '
            NR == 1 && $0 ~ /^[1-9][0-9]*$/ && $0 + 0 <= 2147483647 { next }
            NR == 2 && length($0) == 32 && $0 !~ /[^0-9a-fA-F]/ { next }
            { exit 1 }
            END { if (NR != 2) exit 1 }
        ' publisher-qr-pair.txt || fail 'Expected a positive 32-bit decimal app ID and 32 hexadecimal hash digits on separate lines.'
        cat > account_login_publisher_embedded.go <<'EOF'
package main

import _ "embed"

//go:embed publisher-qr-pair.txt
var embeddedPublisherQRInput string

func init() { publisherQRInput = embeddedPublisherQRInput }
EOF
    )
fi

# Keep the module cache and the selected Go installation from the host.
modcache=$(GOENV=off GOTOOLCHAIN=local go env GOMODCACHE)
if $private_publisher; then
    buildcache=$work/build-cache
else
    buildcache=$(GOENV=off GOTOOLCHAIN=local go env GOCACHE)
fi
offline_go() {
    env -i PATH="$PATH" HOME="$work/home" LC_ALL=C TZ=UTC TMPDIR="$work" \
        GOCACHE="$buildcache" GOMODCACHE="$modcache" \
        GOENV=off GOWORK=off GOPROXY=off GOSUMDB=off GOVCS='*:off' GOAUTH=off GOTOOLCHAIN=local \
        CGO_ENABLED=0 "$@"
}
release_go() {
    offline_go GOOS="$goos" GOARCH="$goarch" GOAMD64=v1 GOARM64=v8.0 go "$@"
}

cd -- "$source"
required_go=$(< scripts/release/go-version)
[[ $required_go =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail 'Invalid candidate Go version pin.'
toolchain=$(release_go env GOVERSION)
[[ $toolchain == "go$required_go" ]] || fail "Use the installed Go $required_go toolchain (found $toolchain)."
goroot=$(release_go env GOROOT)
sha256sum go.mod go.sum > "$work/source.sums"
release_go mod verify

# Get module roots from the loaded packages. A standalone module lookup
# can fail on an offline cache that has the sources but lacks .info files.
release_go list -deps -mod=readonly "${target_flags[@]}" -f \
    '{{with .Module}}{{if not .Main}}{{if .Replace}}=>{{else}}{{printf "%s\t%s\t%s" .Path .Version .Dir}}{{end}}{{end}}{{end}}' \
    ./cmd/tgsh-open | sed '/^$/d' | sort -u > "$work/module-dirs"
sha256sum --check --strict "$work/source.sums"

for file in LICENSE docs/release/README.md docs/release/README.ru.md \
    docs/examples/archive-export/result.json docs/examples/archive-export/sample.txt \
    scripts/release/legacy-archive.sql scripts/release/verify-linux-amd64.sh; do
    [[ -f $file && ! -L $file ]] || fail "Missing regular release input: $file"
done
cp -- LICENSE docs/release/README.md docs/release/README.ru.md "$package/"
cp -- docs/examples/archive-export/{result.json,sample.txt} scripts/release/legacy-archive.sql "$package/examples/"
if [[ $goos == linux ]]; then
    install -m 755 scripts/release/verify-linux-amd64.sh "$package/verify.sh"
fi

copy_notices() {
    local root=$1 target=$2 file relative name found=false
    find "$root" -regextype posix-extended \
        -type d \( -name .git -o -name testdata \) -prune -o \
        -type f ! -name '*.go' \( \
            -iregex '.*/(licen[cs]es?|copying|copyright|notice|patents|unlicense|authors|contributors|legal)([._-][^/]*)?' \
            -o -ipath '*/LICENSES/*' \) -print0 | sort -z > "$work/notices" || return 1
    while IFS= read -r -d '' file; do
        relative=${file#"$root"/}
        name=${file##*/}
        grep -Iq . "$file" || continue
        case ${name,,} in
            license*|licence*|copying*|unlicense*|copyright*) found=true ;;
        esac
        if [[ /${relative,,} == */licenses/* ]]; then
            found=true
        fi
        install -D -m 644 -- "$file" "$target/$relative" || return 1
    done < "$work/notices"
    "$found"
}

while IFS=$'\t' read -r module module_version dir; do
    [[ $dir == /* && -d $dir ]] || fail "Module sources are unavailable: $module"
    copy_notices "$dir" "$package/licenses/modules/$module@$module_version" ||
        fail "No license text found for $module@$module_version."
done < "$work/module-dirs"

go_notices=$package/licenses/go/$toolchain
mkdir -p -- "$go_notices"
cp -- "$goroot/LICENSE" "$goroot/PATENTS" "$go_notices/"
copy_notices "$goroot/src/vendor" "$go_notices/src/vendor"
# These Go sources carry notices inline rather than in a separate license file.
(
    cd -- "$goroot/src"
    awk '
        FNR == 1 { notice = 0 }
        /^\/\/[[:blank:]]+(Cephes Math Library Release|Copyright .* (Sun Microsystems|The fiat-crypto Authors))/ {
            printf "\n%s\n", FILENAME
            notice = 1
        }
        !/^\/\// || /^\/\/ ===+/ { notice = 0 }
        notice { sub(/^\/\/ ?/, ""); print }
    ' math/*.go math/cmplx/*.go crypto/internal/fips140/edwards25519/scalar.go
) > "$go_notices/EMBEDDED-NOTICES.txt"
[[ -s $go_notices/EMBEDDED-NOTICES.txt ]] || fail 'Go inline notices are missing.'

# Anchor the exact notice paths and bytes in the executable's Go build settings.
# SHA256SUMS alone cannot detect an omitted notice after its own regeneration.
(
    cd -- "$package"
    find LICENSE licenses -type f -print0 | sort -z | xargs -0 sha256sum > LICENSES.sha256
)
license_digest=$(sha256sum "$package/LICENSES.sha256" | cut -d ' ' -f 1)
# Go retains -tags with -trimpath, whereas it omits -ldflags from build info.
# This reserved tag binds metadata only; no source file selects on it.
release_flags=(-buildmode=exe "-tags=tgsh_licenses_sha256_$license_digest")
if [[ $goos == windows ]]; then
    release_flags=(-buildmode=exe "-tags=timetzdata,tgsh_licenses_sha256_$license_digest")
fi
release_go build -mod=readonly -trimpath -buildvcs=false "${release_flags[@]}" \
    -ldflags "-X main.releaseVersion=$version" \
    -o "$package/$executable" ./cmd/tgsh-open
sha256sum --check --strict "$work/source.sums"

if [[ $goos == linux ]]; then
    readelf -h -l -d "$package/$executable" > "$work/elf.txt"
    grep -Eq 'Class:[[:space:]]+ELF64' "$work/elf.txt"
    grep -Eq 'Machine:.*X86-64' "$work/elf.txt"
    if grep -Eq '(^[[:space:]]*INTERP[[:space:]]|\(NEEDED\))' "$work/elf.txt"; then
        fail 'The release executable must be static.'
    fi
else
    offline_go GO111MODULE=off go build -trimpath -o "$work/artifact" ./scripts/release/internal/artifact
    "$work/artifact" check-binary "$target" "$package/$executable"
fi
for private_path in "$repo" "$work" "$modcache" "$buildcache" "$goroot"; do
    if grep -aFq -- "$private_path" "$package/$executable"; then
        fail 'The executable contains a local source, toolchain or cache path.'
    fi
done

# Take the module inventory from the executable built for this exact target.
release_go version -m "$package/$executable" > "$work/build-info"
grep -Fxq -- $'\tbuild\tGOOS='"$goos" "$work/build-info" &&
    grep -Fxq -- $'\tbuild\tGOARCH='"$goarch" "$work/build-info" &&
    grep -Fxq -- $'\tbuild\tCGO_ENABLED=0' "$work/build-info" ||
    fail 'The executable build settings do not match the selected target.'
awk -F '\t' '
    $2 == "=>" { invalid = 1 }
    $2 == "dep" {
        if ($3 == "" || $4 == "" || $5 !~ /^h1:/) invalid = 1
        print $3 "\t" $4 "\t" $5
    }
    END { if (invalid) exit 1 }
' "$work/build-info" | sort > "$package/MODULES.tsv"
[[ -s $package/MODULES.tsv ]] || fail 'The executable has no module inventory.'
cut -f 1,2 "$package/MODULES.tsv" > "$work/expected-modules"
cut -f 1,2 "$work/module-dirs" | cmp -s -- - "$work/expected-modules" ||
    fail 'The package dependency modules do not match the executable module inventory.'

# This standard-library-only checker also works without a customer module cache.
offline_go GO111MODULE=off go build -trimpath -o "$work/verify-package" ./scripts/release/verify-binary.go
if [[ $goos == linux ]]; then
    # The host checker above may be running on a different Linux architecture.
    # A single-file GOPATH build can retain its temporary source path in build IDs.
    # Only the packaged checker needs this; package hashes still cover its bytes.
    offline_go GO111MODULE=off GOOS="$goos" GOARCH="$goarch" GOAMD64=v1 go build -trimpath -buildmode=exe \
        -ldflags=-buildid= -o "$package/verify-package" ./scripts/release/verify-binary.go
fi

{
    printf 'source=https://github.com/tgsh-app/tgsh-open\ncommit=%s\n' "$commit"
    printf 'version=%s\n' "$version"
    if [[ -n $tag ]]; then
        printf 'tag=%s\n' "$tag"
    fi
    printf 'source_epoch=%s\ntoolchain=%s\n' "$epoch" "$toolchain"
    printf 'goos=%s\ngoarch=%s\n' "$goos" "$goarch"
    case $goarch in
        amd64) printf 'goamd64=v1\n' ;;
        arm64) printf 'goarm64=v8.0\n' ;;
    esac
    printf 'cgo_enabled=0\nbuild_flags=-mod=readonly -trimpath -buildvcs=false'
    printf ' %s' "${release_flags[@]}"
    printf ' -ldflags "-X main.releaseVersion=%s"\n' "$version"
    if $private_publisher; then
        printf 'publisher_qr=enabled\n'
    fi
} > "$package/PROVENANCE.txt"

(
    cd -- "$package"
    find . -type f ! -path './SHA256SUMS' -print0 | sort -z | xargs -0 sha256sum > SHA256SUMS
)
"$work/verify-package" -package-dir -target "$target" -expected-version "$version" "$package"
if $private_publisher; then
    mkdir -- "$output"
    cp -R -- "$package/." "$output/"
    printf 'Created private publisher candidate directory.\n'
    exit 0
fi
archive=$name.$archive_extension
if [[ $archive_extension == zip ]]; then
    "$work/artifact" zip "$package" "$work/$archive" "$epoch"
else
    tar --format=gnu --sort=name --mtime="@$epoch" --numeric-owner --owner=0 --group=0 \
        --mode='a=rX,u+w' -C "$work" -cf - "$name" | gzip -n > "$work/$archive"
fi
(
    cd -- "$work"
    sha256sum -- "$archive" > "$archive.sha256"
)
mkdir -- "$output"
cp -- "$work/$archive" "$work/$archive.sha256" "$output/"
printf 'Created %s and %s.sha256\n' "$archive" "$archive"
