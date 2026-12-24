#!/bin/sh
# Copyright The Dagu Authors
# SPDX-License-Identifier: GPL-3.0-or-later

# Stops dagu.service before the package is removed, and unloads its
# AppArmor profile. An upgrade restarts it from postinst instead.
set -e

if [ "$1" = remove ] && [ -d /run/systemd/system ]; then
	deb-systemd-invoke stop dagu.service >/dev/null || true
fi
if [ "$1" = remove ] && [ -e /etc/apparmor.d/dagu ] && aa-enabled --quiet 2>/dev/null; then
	apparmor_parser -R /etc/apparmor.d/dagu >/dev/null 2>&1 || true
fi
