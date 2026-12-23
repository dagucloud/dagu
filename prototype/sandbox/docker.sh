#!/bin/bash
# Runs the sandbox in Dagu's own image with different docker options.
# Needs BUILD, KERNEL, and a host with /dev/kvm.
repo=$(cd "$(dirname "$0")" && pwd)
image=ghcr.io/dagucloud/dagu:latest
kvm=$(stat -c %g /dev/kvm)
chmod a+r "$BUILD/initrd" # the user of the container is another one
logs=$(mktemp -d)

try() { # <name> <launcher: jail or bare> <docker options>
  name=$1; bare=; [ "$2" = bare ] && bare=1
  shift 2
  timeout 50 docker run --rm -v "$BUILD:$BUILD:ro" -v "$repo:$repo:ro" -w "$repo" \
    -e BUILD="$BUILD" -e KERNEL="$KERNEL" -e DAGU_JAIL_BARE=$bare "$@" "$image" \
    sh -c 'id; ls -l /dev/kvm; ./run-linux.sh "$BUILD/alpine-3.22.ext4" -timeout 20s -env PATH=/bin:/sbin -- uname -r' \
    > "$logs/$name" 2>&1
  code=$?
  { echo "=== $name: $([ $code = 0 ] && echo WORKS || echo "FAILS ($code)")   docker run $*"; tail -7 "$logs/$name"; } > "$logs/$name.out"
}

dev="--device /dev/kvm"
user="--user 1000:1000 --group-add $kvm"
open="--security-opt seccomp=unconfined --security-opt apparmor=unconfined"
try 01-jail-plain jail &
try 02-jail-device jail $dev $user &
try 03-jail-seccomp jail $dev $user --security-opt seccomp=unconfined &
try 04-jail-seccomp-apparmor jail $dev $user $open &
wait
try 05-jail-privileged jail --privileged &
try 06-bare-default-user bare $dev &
try 07-bare-group-add bare $dev --group-add "$kvm" &
try 08-bare-user bare $dev $user &
wait
try 09-bare-docker-gid bare $dev -e DOCKER_GID="$kvm" &
try 10-bare-least bare $dev $user --cap-drop ALL --security-opt no-new-privileges &
wait
cat "$logs"/*.out

echo "=== network rules, in a container with the least rights"
docker run --rm --name sbx -v "$BUILD:$BUILD:ro" -v "$repo:$repo:ro" -w "$repo" -e BUILD="$BUILD" -e KERNEL="$KERNEL" \
  -e DAGU_JAIL_BARE=1 $dev $user --cap-drop ALL --security-opt no-new-privileges "$image" \
  ./run-linux.sh "$BUILD/node-22.ext4" -timeout 50s -env PATH=/usr/local/bin:/usr/bin:/bin:/sbin -env HOME=/root \
  -allow registry.npmjs.org -allow deb.debian.org:80 -allow localtest.me:8080 -in net.sh -- bash net.sh 2>&1

echo "=== the VM ends with its supervisor"
docker run --rm -v "$BUILD:$BUILD:ro" -v "$repo:$repo:ro" -w "$repo" -e BUILD="$BUILD" -e KERNEL="$KERNEL" \
  -e DAGU_JAIL_BARE=1 $dev $user "$image" bash -c '
  ./run-linux.sh "$BUILD/alpine-3.22.ext4" -timeout 30s -env PATH=/bin -- sleep 20 & sleep 4
  n() { cat /proc/[0-9]*/comm | grep -c "^firecracker"; }
  echo "before: $(n)"; for p in /proc/[0-9]*; do [ "$(cat $p/comm)" = supervisor ] && kill -9 ${p#/proc/}; done; sleep 1; echo "after: $(n)"' 2>&1
grep -q WORKS "$logs"/10*.out
