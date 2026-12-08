#!/bin/bash
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Notarizes a DMG and staples the ticket to it. Prints the notary log when
# Apple does not accept it.
#
#   APPLE_API_KEY_PATH  the App Store Connect API key
#   APPLE_API_KEY       its key ID
#   APPLE_API_ISSUER    its issuer ID
#
#   notarize-dmg.sh <dmg>
set -euo pipefail

dmg=${1:?usage: notarize-dmg.sh <dmg>}
: "${APPLE_API_KEY_PATH:?}" "${APPLE_API_KEY:?}" "${APPLE_API_ISSUER:?}"
auth=(--key "$APPLE_API_KEY_PATH" --key-id "$APPLE_API_KEY" --issuer "$APPLE_API_ISSUER")
result=$(mktemp)
xcrun notarytool submit "$dmg" "${auth[@]}" --wait --timeout 30m --output-format json >"$result"
if [ "$(plutil -extract status raw "$result")" != Accepted ]; then
	xcrun notarytool log "$(plutil -extract id raw "$result")" "${auth[@]}"
	exit 1
fi
xcrun stapler staple "$dmg"
