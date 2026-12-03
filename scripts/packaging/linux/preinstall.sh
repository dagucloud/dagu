#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Creates the system account that dagu.service runs as. It runs before the
# files are unpacked, so the package can give /var/lib/dagu to that account.
set -e

if ! getent group dagu >/dev/null; then
	groupadd --system dagu
fi
if ! getent passwd dagu >/dev/null; then
	useradd --system --gid dagu --home-dir /var/lib/dagu --no-create-home \
		--shell /usr/sbin/nologin --comment "Dagu workflow engine" dagu
fi
