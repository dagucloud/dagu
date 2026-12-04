#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Leaves dagu.service disabled and stopped after the first install, because
# the first visitor of a new Dagu server creates its admin account. An upgrade
# keeps the state an administrator chose and restarts a running service. This
# follows debhelper's snippets for --no-enable --no-start.
set -e

case "$1" in
configure | abort-upgrade | abort-deconfigure | abort-remove)
	# debian-installed holds once the helper has recorded the unit's state.
	if deb-systemd-helper debian-installed dagu.service &&
		deb-systemd-helper --quiet was-enabled dagu.service; then
		deb-systemd-helper enable dagu.service >/dev/null || true
	fi
	deb-systemd-helper update-state dagu.service >/dev/null || true
	if [ -d /run/systemd/system ]; then
		systemctl --system daemon-reload >/dev/null || true
		if [ -n "$2" ]; then
			deb-systemd-invoke try-restart dagu.service >/dev/null || true
		fi
	fi
	if [ -z "$2" ]; then
		echo "Start Dagu with: systemctl enable --now dagu"
		echo "Then open http://localhost:8080 and create the admin account."
	fi
	;;
esac
