#!/bin/sh
# Keep the download and extraction paths used by install.sh and install.ps1.
set -eu
cd "$(dirname "$0")/../dist"
sha256sum -c checksums.txt
version=$(jq -er '.version' metadata.json)
for os in linux darwin windows; do
    for arch in amd64 arm64; do
        dir="endmin-v$version-$os-$arch"
        if [ "$os" = windows ]; then
            archive="$dir.zip"
            files=$(unzip -Z1 "$archive")
            bin=endmin-cli.exe
        else
            archive="$dir.tar.gz"
            files=$(tar -tzf "$archive")
            bin=endmin-cli
        fi
        awk -v name="$archive" '$2 == name { found=1 } END { exit !found }' checksums.txt
        printf '%s\n' "$files" | grep -Fx "$dir/$bin"
        printf '%s\n' "$files" | grep -Fx "$dir/README.md"
    done
done
