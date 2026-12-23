#!/bin/sh
# Runs a command in Firecracker without root:
#   run-linux.sh <image disk> [supervisor options] -- <command>
# Needs BUILD (binaries and firecracker) and KERNEL.
# Set SCRATCH to an empty ext4 disk to run on a disk instead of memory.
# Set DAGU_JAIL_BARE=1 to run in a container with only --device /dev/kvm.
set -eu
image=$1
shift
dir=$(mktemp -d /tmp/dagu-sbx.XXXXXX)
trap 'rm -rf "$dir"' EXIT
scratch=
drive=
args="scratch=tmpfs"
if [ -n "${SCRATCH:-}" ]; then
  cp --sparse=always "$SCRATCH" "$dir.disk"
  trap 'rm -rf "$dir" "$dir.disk"' EXIT
  scratch="rw-disk=$dir.disk"
  drive=', {"drive_id": "run", "path_on_host": "/rw-disk", "is_root_device": false, "is_read_only": false}'
  args=
fi
kernel=/kernel initrd=/initrd disk=/image vsock=/v
if [ -n "${DAGU_JAIL_BARE:-}" ]; then
  kernel=$KERNEL initrd=$BUILD/initrd disk=$image vsock=$dir/v
  [ -z "$drive" ] || drive=$(echo "$drive" | sed "s|/rw-disk|$dir.disk|")
fi
cat > "$dir/vm.json" <<JSON
{
  "boot-source": {"kernel_image_path": "$kernel", "initrd_path": "$initrd",
    "boot_args": "quiet panic=-1 reboot=k $args 8250.nr_uarts=0"},
  "drives": [{"drive_id": "image", "path_on_host": "$disk", "is_root_device": false, "is_read_only": true}$drive],
  "machine-config": {"vcpu_count": 2, "mem_size_mib": 1024},
  "vsock": {"guest_cid": 3, "uds_path": "$vsock"}
}
JSON
"$BUILD/supervisor" -sockets "$dir" \
  -vmm "'$BUILD/jail' '$dir' '$BUILD/firecracker' 'kernel=$KERNEL' 'initrd=$BUILD/initrd' 'image=$image' $scratch >/dev/null" "$@"
