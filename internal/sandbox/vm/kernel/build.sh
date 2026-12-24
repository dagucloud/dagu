#!/bin/sh
# Builds, in the container of Dockerfile, the guest kernel and a static
# mke2fs, and writes them to the folder $1 as kernel and mke2fs.
set -eu

out=$1
jobs=$(nproc)
mkdir -p "$out" /build

# The kernel embeds who built it and when. These make two builds equal.
export KBUILD_BUILD_TIMESTAMP="${SNAPSHOT%%T*}"
export KBUILD_BUILD_USER=dagu
export KBUILD_BUILD_HOST=dagu
export KBUILD_BUILD_VERSION=1

cd /build
tar -xf "/src/linux-$LINUX_VERSION.tar.xz"
cd "linux-$LINUX_VERSION"
make ARCH=arm64 allnoconfig KCONFIG_ALLCONFIG=/src/config
# Kconfig leaves out an option whose dependencies are not set, and says
# nothing.
missing=$(grep '^CONFIG_' /src/config | while read -r option; do
	grep -qxF "$option" .config || echo "$option"
done)
if [ -n "$missing" ]; then
	echo "The kernel's configuration lacks:" "$missing" >&2
	exit 1
fi
make ARCH=arm64 -j"$jobs" Image
cp arch/arm64/boot/Image "$out/kernel"

cd /build
tar -xf "/src/e2fsprogs-$E2FSPROGS_VERSION.tar.xz"
cd "e2fsprogs-$E2FSPROGS_VERSION"
# Only mke2fs is built, with the private copies of libuuid and libblkid, so
# that it needs no library at run time.
./configure --disable-nls --disable-fuse2fs --disable-debugfs --disable-imager \
	--disable-resizer --disable-defrag --disable-uuidd --disable-tdb \
	--disable-backtrace --without-libarchive --enable-libuuid --enable-libblkid
make -j"$jobs" libs
make -C misc -j"$jobs" mke2fs LDFLAGS=-static
if readelf -l misc/mke2fs | grep -q INTERP; then
	echo "mke2fs is not static" >&2
	exit 1
fi
strip -o "$out/mke2fs" misc/mke2fs
