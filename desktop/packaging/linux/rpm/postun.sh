#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Clears the removal marker once the package is erased. The data of each
# user stays.
if [ "$1" -eq 0 ]; then
	rm -f /run/dagu-desktop-removal
fi
