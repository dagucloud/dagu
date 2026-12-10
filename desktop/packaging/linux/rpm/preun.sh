#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Stops the service of every user when the package is erased, not when it
# is upgraded, and fails while one keeps running, which keeps the package.
if [ "$1" -eq 0 ]; then
	/usr/lib/dagu-desktop/package-service.sh stop
fi
