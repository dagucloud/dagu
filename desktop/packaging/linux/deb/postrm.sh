#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Clears the removal marker once the package is removed. The data of each
# user stays.
set -e

if [ "$1" = remove ]; then
	rm -f /run/dagu-desktop-removal
fi
