#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Restarts the service of each user after an upgrade, so that it runs the
# new version. Clears the removal marker when a removal failed.
set -e

case "$1" in
configure)
	# An upgrade passes the version that it replaced.
	if [ -n "$2" ]; then
		/usr/lib/dagu-desktop/package-service.sh restart
	fi
	;;
abort-remove)
	rm -f /run/dagu-desktop-removal
	;;
esac
