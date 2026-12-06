#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Stops the service of every user before the package is removed, and fails
# while one keeps running. An upgrade restarts it from postinst instead.
set -e

if [ "$1" = remove ]; then
	/usr/lib/dagu-desktop/package-service.sh stop
fi
