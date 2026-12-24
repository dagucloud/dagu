#!/bin/sh
# Copyright The Dagu Authors
# SPDX-License-Identifier: GPL-3.0-or-later

# Leaves dagu.service disabled and stopped after the first install, because
# the first visitor of a new Dagu server creates its admin account. An upgrade
# keeps the state an administrator chose and restarts a running service. This
# follows debhelper's snippets for --no-enable --no-start.
#
# Before that, it adds the AppArmor profile that lets dagu and the programs
# of sandboxes make user namespaces, where AppArmor parses it, and loads it
# where AppArmor runs, as dh_apparmor does.
set -e

case "$1" in
configure | abort-upgrade | abort-deconfigure | abort-remove)
	if [ -e /etc/apparmor.d/abi/4.0 ]; then
		install -m 0644 /usr/lib/dagu/apparmor /etc/apparmor.d/dagu
		if aa-enabled --quiet 2>/dev/null &&
			! apparmor_parser -r -T -W /etc/apparmor.d/dagu; then
			echo "AppArmor did not load /etc/apparmor.d/dagu, which sandboxed steps need." >&2
		fi
	fi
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
