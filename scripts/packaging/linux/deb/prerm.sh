#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Stops dagu.service before the package is removed. An upgrade restarts it
# from postinst instead.
set -e

if [ "$1" = remove ] && [ -d /run/systemd/system ]; then
	deb-systemd-invoke stop dagu.service >/dev/null || true
fi
