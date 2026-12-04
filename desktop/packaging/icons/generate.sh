#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Regenerates desktop/src-tauri/icons: the app icon from the brand mark
# (assets/images/brand-mark.png) and the tray template from tray.svg.
# Runs on macOS after `pnpm install` in desktop/.
set -eu

desktop="$(cd "$(dirname "$0")/../.." && pwd)"
brand_mark="$desktop/../assets/images/brand-mark.png"
icons="$desktop/src-tauri/icons"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

cd "$desktop"

pnpm -s tauri icon "$brand_mark" -o "$work/app"
for icon in 32x32.png 128x128.png 128x128@2x.png icon.ico; do
  cp "$work/app/$icon" "$icons/$icon"
done

# macOS draws app icons inside a margin of about a tenth of the canvas, so
# the round mark is padded to the size of other Dock icons.
sips --padToHeightWidth 640 640 "$brand_mark" --out "$work/macos.png" >/dev/null
pnpm -s tauri icon "$work/macos.png" -o "$work/macos"
cp "$work/macos/icon.icns" "$icons/icon.icns"

pnpm -s tauri icon packaging/icons/tray.svg --png 64 -o "$work/tray"
cp "$work/tray/64x64.png" "$icons/tray.png"
