#!/bin/sh
# Runs a command in a VM: run-macos.sh <image disk> [supervisor options] -- <command>
# Needs BUILD (binaries), KERNEL, and optionally SCRATCH (an empty ext4 disk).
set -eu
image=$1
shift
dir=$(mktemp -d /tmp/dagu-sbx.XXXXXX)
trap 'rm -rf "$dir"' EXIT
cmdline="console=hvc0 quiet panic=-1"
scratch=
if [ -n "${SCRATCH:-}" ]; then
  cp -c "$SCRATCH" "$dir/scratch.ext4"
  scratch=$dir/scratch.ext4
else
  cmdline="$cmdline scratch=tmpfs"
fi
"$BUILD/supervisor" -sockets "$dir" -vmm "'$BUILD/dagu-vmm' '$KERNEL' '$BUILD/initrd' '$dir' '$cmdline' '$image' $scratch" "$@"
