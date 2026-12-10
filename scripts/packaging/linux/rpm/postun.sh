#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Restarts dagu.service after an upgrade if it is running. rpm runs this from
# the package being replaced, after the new files are in place. The dagu
# account and the data in /var/lib/dagu stay after an erase.
if [ "$1" -ge 1 ] && [ -d /run/systemd/system ]; then
	systemctl daemon-reload >/dev/null 2>&1 || :
	systemctl try-restart dagu.service >/dev/null 2>&1 || :
fi
