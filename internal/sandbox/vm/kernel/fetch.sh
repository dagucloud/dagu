#!/bin/sh
# Downloads the guest kernel and mke2fs that SHA256SUMS names to a folder,
# from the release of this repository where CI publishes them, unless the
# folder holds them already. Only a file with the digest of SHA256SUMS takes
# its name in the folder.
#
#   internal/sandbox/vm/kernel/fetch.sh DIR
set -eu

release=https://github.com/dagucloud/dagu/releases/download/sandbox-vm
sums="$(cd "$(dirname "$0")" && pwd)/SHA256SUMS"
dir=${1:?usage: fetch.sh DIR}

# matches reports whether a file has a digest.
matches() {
  [ -f "$2" ] && echo "$1  $2" | shasum -a 256 -c -s
}

mkdir -p "$dir"
cd "$dir"
while read -r digest name; do
  matches "$digest" "$name" && continue
  curl -fsSL --retry 3 -o "$name.part" "$release/$name-$digest"
  if ! matches "$digest" "$name.part"; then
    echo "fetch.sh: $name-$digest of $release does not match SHA256SUMS" >&2
    exit 1
  fi
  mv "$name.part" "$name"
done <"$sums"
