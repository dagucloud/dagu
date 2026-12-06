#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Builds Dagu Desktop Service.app, the bundle whose copy launchd starts at
# login (RFC 033), and stages the dagu that the app ships beside it. Tauri
# runs it from desktop/ before bundling; tauri.macos.conf.json puts both
# into the app.
#
#   DAGU_BINARY             the dagu to ship, built for the app's targets
#   APPLE_SIGNING_IDENTITY  the identity that signs both; ad hoc without it
set -eu

: "${DAGU_BINARY:?Set DAGU_BINARY to the dagu executable to ship}"

profile=release
if [ "${TAURI_ENV_DEBUG:-}" = true ]; then
  profile=debug
fi
target_dir=${CARGO_TARGET_DIR:-src-tauri/target}
host="$target_dir/$TAURI_ENV_TARGET_TRIPLE/$profile/dagu-desktop"
if [ ! -f "$host" ]; then
  host="$target_dir/$profile/dagu-desktop"
fi
version=$(sed -n 's/^version = "\(.*\)"$/\1/p' src-tauri/Cargo.toml | head -n 1)

out=src-tauri/gen/service
bundle="$out/Dagu Desktop Service.app"
rm -rf "$out"
mkdir -p "$bundle/Contents/MacOS" "$bundle/Contents/Library/LaunchAgents"
cp "$host" "$bundle/Contents/MacOS/dagu-desktop"
cp packaging/macos/service/Info.plist "$bundle/Contents/Info.plist"
plutil -replace CFBundleShortVersionString -string "$version" "$bundle/Contents/Info.plist"
plutil -replace CFBundleVersion -string "$version" "$bundle/Contents/Info.plist"
cp packaging/macos/service/sh.dagu.desktop.service.plist "$bundle/Contents/Library/LaunchAgents/"
cp "$DAGU_BINARY" "$out/dagu"
chmod 755 "$out/dagu"

# Code inside the app is signed before the app.
identity=${APPLE_SIGNING_IDENTITY:--}
if [ "$identity" = - ]; then
  set -- --sign -
else
  set -- --sign "$identity" --timestamp
fi
codesign --force --options runtime "$@" "$out/dagu"
codesign --force --options runtime "$@" "$bundle"
