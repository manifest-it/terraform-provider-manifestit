#!/usr/bin/env bash
set -euo pipefail

version=v2.20.5
archive=goreleaser_Linux_x86_64.tar.gz
# SHA-256 from the upstream signed release manifest.
checksum=ec0820f23721d75a7ab89286ef21d5bcc4693c499c8a4e2872de34bc7289fa7f
download_dir=$(mktemp -d "${RUNNER_TEMP:?Runner temp directory is required}/goreleaser.XXXXXX")
trap 'rm -rf -- "$download_dir"' EXIT

cd "$download_dir"
curl --fail --silent --show-error --location --retry 3 \
  "https://github.com/goreleaser/goreleaser/releases/download/$version/$archive" \
  --output "$archive"
printf '%s  %s\n' "$checksum" "$archive" | sha256sum --check

bin_dir="$RUNNER_TEMP/goreleaser-bin"
mkdir -p "$bin_dir"
tar -xzf "$archive" -C "$bin_dir" goreleaser
printf '%s\n' "$bin_dir" >> "${GITHUB_PATH:?GitHub Actions path file is required}"
