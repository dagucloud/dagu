#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Stages the dagu that the AppImage ships beside the app, which the service
# host starts, with the marker that leaves updating it to Dagu Desktop
# (Spec 110, Install Ownership). Tauri runs it from desktop/ before
# bundling; tauri.linux.conf.json puts both into usr/bin of the image.
#
#   DAGU_BINARY  the dagu to ship, built for the app's target
set -eu

: "${DAGU_BINARY:?Set DAGU_BINARY to the dagu executable to ship}"

out=src-tauri/gen/linux
rm -rf "$out"
mkdir -p "$out"
cp "$DAGU_BINARY" "$out/dagu"
chmod 755 "$out/dagu"
printf 'desktop\n' >"$out/install-owner"
