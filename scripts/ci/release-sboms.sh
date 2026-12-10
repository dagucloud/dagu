#!/usr/bin/env bash
# Writes an SPDX SBOM next to each release archive in the given directory,
# named <archive>.spdx.json, from the modules recorded in the archive's
# executable.
set -euo pipefail

dist="${1:?usage: release-sboms.sh <dist-dir>}"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

shopt -s nullglob
archives=("$dist"/dagu_*.tar.gz "$dist"/dagu_*.zip)
if [ "${#archives[@]}" -eq 0 ]; then
  echo "no release archives in ${dist}" >&2
  exit 1
fi

for archive in "${archives[@]}"; do
  root="${work}/root"
  mkdir -p "$root"
  case "$archive" in
    *.zip) unzip -q "$archive" -d "$root" ;;
    *) tar -xzf "$archive" -C "$root" ;;
  esac
  trivy rootfs --quiet --format spdx-json --output "${archive}.spdx.json" "$root"
  # The archives together are larger than the disk a runner has to spare.
  rm -rf "$root"
done
