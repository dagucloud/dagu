#!/usr/bin/env bash
# Writes an SPDX SBOM next to each release archive in the given directory,
# named <archive>.spdx.json, from the modules recorded in the archive's
# executable.
set -euo pipefail

dist="${1:?usage: release-sboms.sh <dist-dir>}"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

shopt -s nullglob
archives=("$dist"/dagu_*.tar.gz)
if [ "${#archives[@]}" -eq 0 ]; then
  echo "no release archives in ${dist}" >&2
  exit 1
fi

for archive in "${archives[@]}"; do
  root="${work}/$(basename "$archive" .tar.gz)"
  mkdir -p "$root"
  tar -xzf "$archive" -C "$root"
  trivy rootfs --quiet --format spdx-json --output "${archive}.spdx.json" "$root"
done
