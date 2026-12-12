#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Builds the .deb and .rpm of Dagu Desktop with nfpm (packaging/linux/
# nfpm.yaml), named as the release names its other Linux packages. Runs
# from desktop/.
#
#   DAGU_DESKTOP_BINARY  the dagu-desktop that tauri build made
#   DAGU_BINARY          the dagu to ship beside it
#   DAGU_DESKTOP_NOTICES the third-party notices, those that
#                        packaging/notices/generate.sh wrote unless set
#   VERSION              the version of the packages
#   ARCH                 the architecture, amd64 unless set
#
#   build-packages.sh <output folder>
set -eu

: "${DAGU_DESKTOP_BINARY:?Set DAGU_DESKTOP_BINARY to the dagu-desktop executable}"
: "${DAGU_BINARY:?Set DAGU_BINARY to the dagu executable to ship}"
: "${VERSION:?Set VERSION to the version of the packages}"
DAGU_DESKTOP_NOTICES=${DAGU_DESKTOP_NOTICES:-src-tauri/gen/notices/THIRD-PARTY-NOTICES.txt}
ARCH=${ARCH:-amd64}
export DAGU_DESKTOP_BINARY DAGU_BINARY DAGU_DESKTOP_NOTICES VERSION ARCH

out=${1:?usage: build-packages.sh <output folder>}
mkdir -p "$out"
for packager in deb rpm; do
	nfpm package --config packaging/linux/nfpm.yaml --packager "$packager" \
		--target "$out/dagu-desktop_${VERSION}_linux_${ARCH}.$packager"
done
