#!/bin/sh
# Copyright The Dagu Authors
# SPDX-License-Identifier: GPL-3.0-or-later

# Writes the programs of sandboxes that a release of dagu ships beside the
# executable of each target (Spec 117, "Hosts"), in
# <out>/<target>/dagu-sandbox with their third-party notices, and the flags
# of the linker that pin their digests in that executable, in
# <out>/<target>/ldflags. .goreleaser.yaml and the Dockerfiles take both.
#
#   sandbox-programs.sh <out> <target>...
#
# A target is linux_amd64, linux_arm64 or darwin_arm64. darwin_arm64 takes
# the helper of the VM from the path in DAGU_SANDBOX_VM_HELPER, as the
# release signs it, and the guest kernel and mke2fs that
# internal/sandbox/vm/kernel/SHA256SUMS names from the sandbox-vm release.
# Runs from the repository root, with go and curl on PATH.
set -eu

GVISOR_PKG=github.com/dagucloud/dagu/v2/internal/sandbox/gvisor
VM_PKG=github.com/dagucloud/dagu/v2/internal/sandbox/vm

usage() {
	sed -n 's/^#   //p' "$0" >&2
	exit 2
}

# Prints the SHA-256 digest of the file $1 in hex.
digest() {
	if command -v sha256sum >/dev/null; then
		sha256sum "$1"
	else
		shasum -a 256 "$1"
	fi | cut -d ' ' -f 1
}

[ $# -ge 2 ] || usage
out=$1
shift
for target in "$@"; do
	dir=$out/$target/dagu-sandbox
	rm -rf "${out:?}/$target"
	mkdir -p "$dir"
	case $target in
	linux_amd64 | linux_arm64)
		# The tool runs on this host, whatever system the caller builds for.
		init=$(GOOS= GOARCH= go run ./internal/sandbox/gvisor/fetch -arch "${target#linux_}" -dir "$dir")
		printf -- '-X %s.initSHA256=%s' "$GVISOR_PKG" "$init" >"$out/$target/ldflags"
		sh scripts/notices/generate.sh sandbox-linux "$dir" "$dir/THIRD-PARTY-NOTICES.txt"
		;;
	darwin_arm64)
		helper=${DAGU_SANDBOX_VM_HELPER:?set DAGU_SANDBOX_VM_HELPER to the path of the signed helper of the VM}
		parts=$out/vm
		internal/sandbox/vm/kernel/fetch.sh "$parts"
		CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o "$parts/init" ./internal/sandbox/init
		cp "$helper" "$dir/dagu-sandbox-vm"
		chmod 0755 "$dir/dagu-sandbox-vm"
		cp "$parts/kernel" "$dir/vm-kernel"
		GOOS= GOARCH= go run ./internal/sandbox/vm/initrd -init "$parts/init" -mke2fs "$parts/mke2fs" -o "$dir/vm-initrd"
		printf -- '-X %s.helperSHA256=%s -X %s.initrdSHA256=%s' \
			"$VM_PKG" "$(digest "$dir/dagu-sandbox-vm")" "$VM_PKG" "$(digest "$dir/vm-initrd")" >"$out/$target/ldflags"
		sh scripts/notices/generate.sh sandbox-vm "$parts/init" "$dir/THIRD-PARTY-NOTICES.txt"
		;;
	*)
		echo "sandbox-programs.sh: sandboxes do not run on $target" >&2
		exit 2
		;;
	esac
	# Packages keep these modes. Every user may run the programs, as the
	# account of a system service does those that a package installs as
	# root, whatever the umask of the build.
	chmod -R u+rwX,go+rX,go-w "$dir"
done
