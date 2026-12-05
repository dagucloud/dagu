#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Applies the system preset to dagu.service on the first install, as Fedora
# and RHEL packages do. Their default preset leaves it disabled.
if [ "$1" -eq 1 ] && command -v systemctl >/dev/null 2>&1; then
	systemctl --no-reload preset dagu.service >/dev/null 2>&1 || :
fi
