#!/bin/sh
# Copyright The Dagu Authors
# SPDX-License-Identifier: GPL-3.0-or-later

# Forgets dagu.service after removal, with the AppArmor profile that
# postinst added, and drops its enable links on purge. The dagu account and
# the data in /var/lib/dagu stay.
set -e

if [ "$1" = remove ] && [ -d /run/systemd/system ]; then
	systemctl --system daemon-reload >/dev/null || true
fi
if [ "$1" = remove ]; then
	rm -f /etc/apparmor.d/dagu
fi
if [ "$1" = purge ]; then
	deb-systemd-helper purge dagu.service >/dev/null || true
fi
