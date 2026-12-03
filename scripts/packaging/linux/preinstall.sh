#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Creates the system account that dagu.service runs as. It runs before the
# files are unpacked, so the package can give /var/lib/dagu to that account,
# and it stops the install when the name or the directory is already in use.
set -e

# Accounts below UID_MIN are system accounts.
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

# The install script runs Dagu as the user who installed it, with its data in
# /var/lib/dagu. Taking over the directory would lock that user out, and the
# files inside would stay out of reach of the dagu account.
owner=$(stat -c %U /var/lib/dagu 2>/dev/null || true)
if [ -n "$owner" ] && [ "$owner" != dagu ]; then
	echo "dagu: /var/lib/dagu belongs to $owner, not to the dagu account that this package runs Dagu as." >&2
	echo "dagu: If the install script installed Dagu there, remove it with the script's --uninstall option, which keeps the data." >&2
	echo "dagu: Then hand the data to the dagu account and install again: chown -R dagu:dagu /var/lib/dagu" >&2
	exit 1
fi
