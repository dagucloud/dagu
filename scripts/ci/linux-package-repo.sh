#!/usr/bin/env bash
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Builds the signed apt and dnf repository of the .deb and .rpm packages and
# publishes it to a bucket. Each run rebuilds the whole repository from the
# newest GitHub releases, so a run needs nothing from the run before it.
#
#   scripts/ci/linux-package-repo.sh fetch DIR
#   scripts/ci/linux-package-repo.sh build DIR OUT
#   scripts/ci/linux-package-repo.sh publish OUT
#
# fetch downloads the packages of the newest stable releases into DIR/stable
# and of the newest prereleases into DIR/preview. It needs GH_TOKEN and
# GITHUB_REPOSITORY.
#
# build writes the repository to OUT and signs it with the secret key in the
# GnuPG keyring. It needs REPO_URL, the URL that serves the repository.
#
# publish uploads OUT to the bucket and then deletes what OUT no longer has.
# It needs BUCKET and the AWS_* variables of the bucket's S3 API.
#
# The repository, with one channel per directory:
#
#   gpg.key                          public key of every signature
#   apt/dists/<channel>/InRelease    apt suite
#   apt/pool/<channel>/*.deb
#   rpm/dagu.repo                    dnf repo file; preview is disabled
#   rpm/<channel>/repodata/          dnf metadata, with repomd.xml.asc
#   rpm/<channel>/Packages/*.rpm
#
# The preview channel holds prereleases only, so a host that wants them
# enables it next to stable and gets whichever version is newer.

set -euo pipefail

readonly CHANNELS=(stable preview)
readonly DEB_ARCHES=(amd64 arm64)
# Releases kept in each channel, so a host can still install a recent version
# other than the newest.
readonly KEEP=5
# Packages, hash-named indexes and hash-named metadata never change once
# written. The files that point at them must be fetched fresh.
readonly IMMUTABLE="public, max-age=31536000, immutable"
readonly MUTABLE="no-cache"

usage() {
  echo "usage: $0 fetch DIR | build DIR OUT | publish OUT" >&2
  exit 2
}

fetch() {
  local dir="$1"
  : "${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository}"

  # "<channel> <tag>" for the newest releases that carry packages, newest
  # first, as the API lists them.
  local releases
  releases="$(
    gh api --paginate "repos/${GITHUB_REPOSITORY}/releases?per_page=100" --jq '
      .[]
      | select((.draft | not) and any(.assets[]; .name | endswith(".deb")))
      | "\(if .prerelease then "preview" else "stable" end) \(.tag_name)"' |
      awk -v keep="$KEEP" '++count[$1] <= keep'
  )"

  local channel tag
  for channel in "${CHANNELS[@]}"; do
    mkdir -p "$dir/$channel"
  done
  while read -r channel tag; do
    [ -n "$tag" ] || continue
    gh release download "$tag" --repo "$GITHUB_REPOSITORY" --dir "$dir/$channel" \
      --pattern '*.deb' --pattern '*.rpm'
  done <<<"$releases"
}

build() {
  local dir="$1" out="$2"
  : "${REPO_URL:?REPO_URL must hold the URL that serves the repository}"

  mkdir -p "$out"
  gpg --batch --armor --export >"$out/gpg.key"

  local channel
  for channel in "${CHANNELS[@]}"; do
    build_apt "$dir/$channel" "$out/apt" "$channel"
    build_rpm "$dir/$channel" "$out/rpm/$channel"
  done
  write_repo_file "$out/rpm/dagu.repo"
}

build_apt() {
  local packages="$1" apt="$2" channel="$3"
  local suite="dists/$channel" arch index

  mkdir -p "$apt/pool/$channel"
  find "$packages" -maxdepth 1 -name '*.deb' -exec cp -t "$apt/pool/$channel" {} +
  for arch in "${DEB_ARCHES[@]}"; do
    index="$apt/$suite/main/binary-$arch"
    mkdir -p "$index"
    (cd "$apt" && apt-ftparchive --arch "$arch" packages "pool/$channel") >"$index/Packages"
    gzip -9n <"$index/Packages" >"$index/Packages.gz"
  done

  # DoByHash also writes each index under by-hash/, where apt fetches it by
  # the hash in the Release file, so a host never pairs a new Release file
  # with an old index. Release is written aside, since the scan would hash a
  # Release file that is still being written.
  (cd "$apt" && apt-ftparchive \
    -o APT::FTPArchive::DoByHash=true \
    -o APT::FTPArchive::Release::Origin=Dagu \
    -o APT::FTPArchive::Release::Label=Dagu \
    -o APT::FTPArchive::Release::Suite="$channel" \
    -o APT::FTPArchive::Release::Codename="$channel" \
    -o APT::FTPArchive::Release::Architectures="${DEB_ARCHES[*]}" \
    -o APT::FTPArchive::Release::Components=main \
    -o APT::FTPArchive::Release::MD5=false \
    -o APT::FTPArchive::Release::SHA1=false \
    -o APT::FTPArchive::Release::SHA512=false \
    release "$suite") >"$apt/$suite/Release.new"
  mv "$apt/$suite/Release.new" "$apt/$suite/Release"

  sign --armor --detach-sign --output "$apt/$suite/Release.gpg" "$apt/$suite/Release"
  sign --clearsign --output "$apt/$suite/InRelease" "$apt/$suite/Release"
}

build_rpm() {
  local packages="$1" repo="$2"

  mkdir -p "$repo/Packages"
  find "$packages" -maxdepth 1 -name '*.rpm' -exec cp -t "$repo/Packages" {} +
  # gzip rather than zstd, which older dnf releases cannot read. The metadata
  # files are named by their hash, so a host never pairs a new repomd.xml
  # with old metadata.
  createrepo_c --quiet --no-database --general-compress-type=gz "$repo"
  sign --armor --detach-sign --output "$repo/repodata/repomd.xml.asc" "$repo/repodata/repomd.xml"
}

write_repo_file() {
  cat >"$1" <<EOF
[dagu]
name=Dagu
baseurl=${REPO_URL}/rpm/stable
enabled=1
gpgcheck=1
repo_gpgcheck=1
gpgkey=${REPO_URL}/gpg.key

[dagu-preview]
name=Dagu prereleases
baseurl=${REPO_URL}/rpm/preview
enabled=0
gpgcheck=1
repo_gpgcheck=1
gpgkey=${REPO_URL}/gpg.key
EOF
}

sign() {
  gpg --batch --yes --digest-algo SHA256 "$@"
}

publish() {
  : "${BUCKET:?BUCKET must name the bucket}"
  local bucket="s3://${BUCKET}"
  cd "$1"

  local existing
  existing="$(aws s3api list-objects-v2 --bucket "$BUCKET" --output json | jq -r '.Contents[]?.Key')"

  # The hashes that the indexes being replaced point at. Their files stay
  # until the next run, so a host that read an index just before this run
  # can still fetch what it names.
  local previous channel key
  previous="$(
    for channel in "${CHANNELS[@]}"; do
      for key in "apt/dists/$channel/InRelease" "rpm/$channel/repodata/repomd.xml"; do
        if grep -qxF "$key" <<<"$existing"; then
          aws s3 cp --quiet "$bucket/$key" -
        fi
      done
    done | { grep -oE '[0-9a-f]{64}' || true; } | sort -u
  )"

  # An upload that stops part way can leave dnf's repomd.xml without its
  # signature, and uploading the same tree again completes it. The retry
  # keeps the hashes read above, those of the indexes this run replaces.
  local attempt
  for attempt in 1 2 3; do
    if upload "$bucket"; then
      break
    fi
    if [ "$attempt" -eq 3 ]; then
      return 1
    fi
    echo "Upload attempt ${attempt} failed, retrying." >&2
    sleep 30
  done

  prune "$bucket" "$existing" "$previous"
}

# Uploads the tree in the current directory, the files before the indexes
# that point at them. It runs where set -e does not apply, so each command
# returns its own failure.
upload() {
  local bucket="$1" key
  aws s3 sync . "$bucket" --no-progress --size-only --cache-control "$IMMUTABLE" \
    --exclude '*' \
    --include 'apt/pool/*' --include 'apt/dists/*/by-hash/*' \
    --include 'rpm/*/Packages/*' --include 'rpm/*/repodata/*' \
    --exclude 'rpm/*/repodata/repomd.xml*' || return
  for key in gpg.key \
    apt/dists/*/main/binary-*/Packages apt/dists/*/main/binary-*/Packages.gz \
    apt/dists/*/Release apt/dists/*/Release.gpg apt/dists/*/InRelease \
    rpm/*/repodata/repomd.xml rpm/*/repodata/repomd.xml.asc rpm/dagu.repo; do
    aws s3 cp --no-progress --cache-control "$MUTABLE" "$key" "$bucket/$key" || return
  done
}

# Deletes the packages that left the channels at once, and the hash-named
# indexes and metadata once neither the new nor the replaced indexes name
# them.
prune() {
  local bucket="$1" existing="$2" previous="$3" key name
  while read -r key; do
    [ -n "$key" ] && [ ! -e "$key" ] || continue
    case "$key" in
    apt/pool/* | rpm/*/Packages/*) ;;
    apt/dists/*/by-hash/* | rpm/*/repodata/*)
      name="${key##*/}"
      if grep -qxF "${name%%-*}" <<<"$previous"; then
        continue
      fi
      ;;
    *) continue ;;
    esac
    aws s3 rm --quiet "$bucket/$key"
  done <<<"$existing"
}

case "${1:-}" in
fetch) [ $# -eq 2 ] || usage; fetch "$2" ;;
build) [ $# -eq 3 ] || usage; build "$2" "$3" ;;
publish) [ $# -eq 2 ] || usage; publish "$2" ;;
*) usage ;;
esac
