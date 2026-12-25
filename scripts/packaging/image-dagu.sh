#!/bin/sh
# Copyright The Dagu Authors
# SPDX-License-Identifier: GPL-3.0-or-later

# Builds the dagu of a container image, for Linux on the CPU architecture
# <arch>, in <out>/dagu, with the linker flags in LDFLAGS, if set. On the
# CPU architectures that sandboxes run on, the programs of sandboxes go
# beside it in <out>/dagu-sandbox, and its build pins their digests
# (Spec 117, "Hosts"). The Dockerfiles run it from the root of the tree.
#
#   image-dagu.sh <arch> <out>
#
# .github/workflows/docker-manual.yaml builds the tree of an older release
# with the Dockerfiles and this script of today. A tree without
# scripts/packaging/sandbox-programs.sh is of a release before sandboxes,
# and its dagu goes alone.
set -eu

if [ $# -ne 2 ]; then
	sed -n 's/^#   //p' "$0" >&2
	exit 2
fi
arch=$1
out=$2
pins=
mkdir -p "$out"
if [ -f scripts/packaging/sandbox-programs.sh ]; then
	case $arch in
	amd64 | arm64)
		programs=$(mktemp -d)
		sh scripts/packaging/sandbox-programs.sh "$programs" "linux_$arch"
		pins=$(cat "$programs/linux_$arch/ldflags")
		mv "$programs/linux_$arch/dagu-sandbox" "$out/"
		rm -rf "$programs"
		;;
	esac
fi
CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -ldflags="${LDFLAGS:-} $pins" -o "$out/dagu" ./cmd
