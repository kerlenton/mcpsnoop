#!/usr/bin/env bash
# Stage only the release executables and license in a fresh Docker context.
set -euo pipefail

tag=$1
context=$2
dist=${3:-}
if [[ ! $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z][0-9A-Za-z.-]*)?$ || ${#tag} -gt 129 ]]; then
    echo "Expected a release tag such as v0.32.0 or v0.32.0-rc.1" >&2
    exit 1
fi

# A local release directory can be supplied for offline testing.
if [[ -z $dist ]]; then
    dist=$(mktemp -d)
    trap 'rm -rf "$dist"' EXIT
    gh release download "$tag" --repo "$GITHUB_REPOSITORY" --dir "$dist" \
        --pattern checksums.txt \
        --pattern "mcpsnoop_${tag#v}_linux_amd64.tar.gz" \
        --pattern "mcpsnoop_${tag#v}_linux_arm64.tar.gz"
fi

mkdir "$context"
for arch in amd64 arm64; do
    archive="mcpsnoop_${tag#v}_linux_${arch}.tar.gz"
    sum=$(awk -v name="$archive" '$2 == name || $2 == "*" name { print $1; n++ }
        END { if (n != 1) exit 1 }' "$dist/checksums.txt") || {
        echo "Expected one checksum for $archive" >&2
        exit 1
    }
    [[ $sum =~ ^[0-9a-f]{64}$ ]] || { echo "Invalid SHA-256 for $archive" >&2; exit 1; }
    (cd "$dist" && printf '%s  %s\n' "$sum" "$archive" | sha256sum -c -)
    mkdir "$context/$arch"
    tar -xOzf "$dist/$archive" mcpsnoop > "$context/$arch/mcpsnoop"
    test -s "$context/$arch/mcpsnoop"
    chmod 755 "$context/$arch/mcpsnoop"
    if [[ $arch == amd64 ]]; then
        tar -xOzf "$dist/$archive" LICENSE > "$context/LICENSE"
        test -s "$context/LICENSE"
    fi
done
