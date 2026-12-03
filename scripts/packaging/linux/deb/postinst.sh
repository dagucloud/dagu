#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Enables and starts dagu.service on the first install and restarts it on an
# upgrade, as debhelper does for Debian packages. An administrator who
# disabled the service keeps it disabled.
set -e

case "$1" in
configure | abort-upgrade | abort-deconfigure | abort-remove)
	# was-enabled holds for a unit the helper has not seen yet.
	if deb-systemd-helper --quiet was-enabled dagu.service; then
		deb-systemd-helper enable dagu.service >/dev/null || true
	else
		deb-systemd-helper update-state dagu.service >/dev/null || true
	fi
	if [ -d /run/systemd/system ]; then
		systemctl --system daemon-reload >/dev/null || true
		# deb-systemd-invoke leaves a disabled service stopped.
		if [ -n "$2" ]; then
			deb-systemd-invoke restart dagu.service >/dev/null || true
		else
			deb-systemd-invoke start dagu.service >/dev/null || true
		fi
	fi
	;;
esac
