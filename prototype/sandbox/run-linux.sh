#!/bin/sh
# Runs a command in Firecracker without root:
#   run-linux.sh <image disk> [supervisor options] -- <command>
# Needs BUILD (binaries and firecracker) and KERNEL.
#
# Firecracker gets a new user, mount, PID, IPC, and network namespace, and a
# root folder that holds only its own files and /dev/kvm. Its seccomp filter
# is on by default.
set -eu
image=$1
shift
dir=$(mktemp -d /tmp/dagu-sbx.XXXXXX)
trap 'rm -rf "$dir"' EXIT
mkdir "$dir/dev" "$dir/old"
: > "$dir/dev/kvm"
for f in "$BUILD/firecracker:fc" "$KERNEL:kernel" "$BUILD/initrd:initrd" "$image:image"; do
  : > "$dir/${f##*:}"
done
cat > "$dir/vm.json" <<JSON
{
  "boot-source": {"kernel_image_path": "/kernel", "initrd_path": "/initrd",
    "boot_args": "quiet panic=-1 reboot=k scratch=tmpfs 8250.nr_uarts=0"},
  "drives": [{"drive_id": "image", "path_on_host": "/image", "is_root_device": false, "is_read_only": true}],
  "machine-config": {"vcpu_count": 2, "mem_size_mib": 1024},
  "vsock": {"guest_cid": 3, "uds_path": "/v"}
}
JSON
cat > "$dir/enter.sh" <<SH
set -eu
mount --make-rprivate /
mount --bind "$dir" "$dir"
cd "$dir"
mount --bind /dev/kvm dev/kvm
mount --bind "$BUILD/firecracker" fc
mount --bind "$KERNEL" kernel
mount --bind "$BUILD/initrd" initrd
mount --bind "$image" image
pivot_root . old
umount -l /old
exec /fc --no-api --config-file /vm.json
SH
"$BUILD/supervisor" -sockets "$dir" \
  -vmm "unshare --user --map-root-user --mount --pid --ipc --net --fork --kill-child sh '$dir/enter.sh' >/dev/null" "$@"
