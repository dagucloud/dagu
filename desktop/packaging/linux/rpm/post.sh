#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Restarts the service of each user after an upgrade, so that it runs the
# new version. rpm passes 2 or more while the version it replaces is still
# installed.
if [ "$1" -ge 2 ]; then
	/usr/lib/dagu-desktop/package-service.sh restart
fi
