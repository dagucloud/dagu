#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Stops and disables dagu.service when the package is erased, not when it is
# upgraded.
if [ "$1" -eq 0 ] && command -v systemctl >/dev/null 2>&1; then
	systemctl --no-reload disable --now dagu.service >/dev/null 2>&1 || :
fi
