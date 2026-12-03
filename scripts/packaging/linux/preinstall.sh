#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Creates the system account that dagu.service runs as. It runs before the
# files are unpacked, so the package can give /var/lib/dagu to that account.
# It stops instead of adopting a login account, or of taking over the files of
# another Dagu installation, such as the system service of the install script.
set -e

say() {
	echo "dagu: $*" >&2
}

# is_system_id reports whether id is in the range that useradd and groupadd
# give system accounts: above 0 and below the login.defs setting name.
is_system_id() {
	limit=$(sed -n "s/^$2[[:space:]][[:space:]]*\([0-9][0-9]*\).*/\1/p" /etc/login.defs 2>/dev/null || true)
	[ "$1" -gt 0 ] && [ "$1" -lt "${limit:-1000}" ]
}

uid=$(getent passwd dagu | cut -d: -f3)
gid=$(getent group dagu | cut -d: -f3)
if [ -n "$uid" ] && ! is_system_id "$uid" UID_MIN; then
	say "The user dagu (UID $uid) is not a system account, and the service would run workflows with its access."
	say "Rename or remove it, then install again."
	exit 1
fi
if [ -n "$gid" ] && ! is_system_id "$gid" GID_MIN; then
	say "The group dagu (GID $gid) is not a system group, and its members would get access to the Dagu data."
	say "Rename or remove it, then install again."
	exit 1
fi
if [ -z "$gid" ]; then
	groupadd --system dagu
fi
if [ -z "$uid" ]; then
	useradd --system --gid dagu --home-dir /var/lib/dagu --no-create-home \
		--shell /usr/sbin/nologin --comment "Dagu workflow engine" dagu
fi

# dpkg passes "install" and rpm passes 1 while the package is not installed,
# so nothing at these paths is the package's own. Once it is installed, the
# install script leaves them alone.
case "$1" in
install | 1)
	found=""
	# A dagu command in any directory of the system PATH, which would run in
	# place of the package's or be replaced by it. /bin and /sbin link to /usr
	# on the supported distributions. Then the other paths the package installs,
	# apart from its config file, which dpkg keeps after a remove, and its data
	# directory, which is checked below.
	for path in /usr/local/sbin/dagu /usr/local/bin/dagu /usr/sbin/dagu /usr/bin/dagu \
		/usr/lib/dagu /usr/lib/systemd/system/dagu.service; do
		if [ -e "$path" ] || [ -L "$path" ]; then
			found="$found $path"
		fi
	done
	# A unit masked with systemctl mask links to /dev/null and is no install.
	if [ -f /etc/systemd/system/dagu.service ]; then
		found="$found /etc/systemd/system/dagu.service"
	fi
	data_owner=$(stat -L -c %U /var/lib/dagu 2>/dev/null || true)
	if [ -n "$data_owner" ] && [ "$data_owner" != dagu ]; then
		found="$found /var/lib/dagu"
	fi
	if [ -n "$found" ]; then
		say "Another Dagu installation already uses:"
		for path in $found; do
			say "  $path"
		done
		say "If the install script set it up, remove it with the script's --uninstall option, which keeps the data."
		if [ -n "$data_owner" ] && [ "$data_owner" != dagu ]; then
			say "To keep the data, give it to the dagu account: chown -R dagu:dagu /var/lib/dagu"
		fi
		say "Then install again."
		exit 1
	fi
	;;
esac
