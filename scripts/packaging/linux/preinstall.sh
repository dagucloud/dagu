#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Creates the system account that dagu.service runs as. It runs before the
# files are unpacked, so the package can give /var/lib/dagu to that account.
# It stops when the account name belongs to a login user, and a fresh install
# stops when it would take over another Dagu installation, such as the system
# service that the install script sets up.
set -e

# useradd gives system accounts UIDs below UID_MIN.
uid_min=$(sed -n 's/^UID_MIN[[:space:]][[:space:]]*\([0-9][0-9]*\).*/\1/p' /etc/login.defs 2>/dev/null || true)
uid=$(getent passwd dagu | cut -d: -f3)
if [ -z "$uid" ]; then
	if ! getent group dagu >/dev/null; then
		groupadd --system dagu
	fi
	useradd --system --gid dagu --home-dir /var/lib/dagu --no-create-home \
		--shell /usr/sbin/nologin --comment "Dagu workflow engine" dagu
elif [ "$uid" -eq 0 ] || [ "$uid" -ge "${uid_min:-1000}" ]; then
	echo "dagu: The account dagu (UID $uid) is not a system account, and the service would run workflows with its access." >&2
	echo "dagu: Rename or remove it, then install again." >&2
	exit 1
fi

# dpkg passes "install" without an old version, and rpm passes 1, only when
# the package is not installed yet. Once it is, these paths are its own.
if { [ "$1" = install ] && [ -z "$2" ]; } || [ "$1" = 1 ]; then
	found=""
	for path in /etc/systemd/system/dagu.service /etc/dagu/dagu.env; do
		if [ -f "$path" ]; then
			found="$found $path"
		fi
	done
	data_owner=$(stat -c %U /var/lib/dagu 2>/dev/null || true)
	if [ -n "$data_owner" ] && [ "$data_owner" != dagu ]; then
		found="$found /var/lib/dagu"
	fi
	if [ -n "$found" ]; then
		echo "dagu: Another Dagu installation already uses:" >&2
		for path in $found; do
			echo "dagu:   $path" >&2
		done
		echo "dagu: If the install script set it up, remove it with the script's --uninstall option, which keeps the data." >&2
		if [ -n "$data_owner" ] && [ "$data_owner" != dagu ]; then
			echo "dagu: To keep the data, give it to the dagu account: chown -R dagu:dagu /var/lib/dagu" >&2
		fi
		echo "dagu: Then install again." >&2
		exit 1
	fi
fi
