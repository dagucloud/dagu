#!/usr/bin/env bash
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Fails the release before the build when the Developer ID certificate is set
# but a notarization credential is not. GoReleaser would then sign the macOS
# binaries without notarizing them, and Gatekeeper still blocks those. With no
# certificate the release stays unsigned, as .goreleaser.yaml intends.
#
#   scripts/ci/check-macos-notary.sh

set -euo pipefail

if [ -z "${MACOS_SIGN_P12:-}" ]; then
  exit 0
fi

missing=()
for name in MACOS_NOTARY_ISSUER_ID MACOS_NOTARY_KEY_ID MACOS_NOTARY_KEY; do
  if [ -z "${!name:-}" ]; then
    missing+=("$name")
  fi
done

if [ "${#missing[@]}" -gt 0 ]; then
  echo "check-macos-notary: MACOS_SIGN_P12 is set but these are empty: ${missing[*]}. The macOS binaries would ship signed but not notarized." >&2
  exit 1
fi
