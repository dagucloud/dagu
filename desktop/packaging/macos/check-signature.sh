#!/bin/sh
# Copyright The Dagu Authors
# SPDX-License-Identifier: GPL-3.0-or-later

# Checks a signed Dagu Desktop DMG as Gatekeeper sees it: the DMG and the
# app in it notarized and stapled; the app, its service bundle, and its
# dagu universal, signed with the Developer ID of the team, with the
# hardened runtime and a secure timestamp; only the service host entitled,
# to send Apple Events; the helper of sandbox VMs signed so too, and
# entitled to run VMs; the programs of sandboxes as they are in <programs>,
# the dagu-sandbox folder that the app was built with, whose digests its
# dagu pins, or none without it, as for a release older than they are; and
# the install-owner marker of the app's dagu.
#
#   check-signature.sh <DMG> <team identifier> [<programs>]
set -eu

dmg=$1
team=$2
programs=${3:-}
volume=$(mktemp -d)
app="$volume/Dagu Desktop.app"
service="$app/Contents/Helpers/Dagu Desktop Service.app"
dagu="$app/Contents/MacOS/dagu"
helper="$app/Contents/Resources/dagu-sandbox/dagu-sandbox-vm"
apple_events='{"com.apple.security.automation.apple-events":true}'
virtualization='{"com.apple.security.virtualization":true}'

fail() {
  echo "FAIL: $*"
  exit 1
}

# Checks that Gatekeeper accepts the notarized Developer ID signature of
# the file that ends the spctl arguments $@.
assess() {
  verdict=$(spctl --assess --verbose=2 "$@" 2>&1) || true
  echo "$verdict"
  echo "$verdict" | grep -q ': accepted$' && echo "$verdict" | grep -qx 'source=Notarized Developer ID'
}

# Prints the entitlements of $1 as JSON, {} for none.
entitlements() {
  xml=$(codesign --display --entitlements - --xml "$1" 2>/dev/null)
  if [ -n "$xml" ]; then
    printf '%s' "$xml" | plutil -convert json -o - -
  else
    printf '{}'
  fi
}

# Checks that the code $1 holds the architectures $2, by default both, each
# signed with the team's Developer ID, the hardened runtime, and a secure
# timestamp.
check_code() {
  codesign --verify --deep --strict --verbose=2 "$1" || fail "$1 does not verify"
  executable=$1
  if [ -d "$1" ]; then
    executable="$1/Contents/MacOS/$(plutil -extract CFBundleExecutable raw "$1/Contents/Info.plist")"
  fi
  for arch in ${2:-x86_64 arm64}; do
    lipo "$executable" -verify_arch "$arch" || fail "$executable lacks $arch"
    shown=$(codesign --display --verbose=2 --arch "$arch" "$1" 2>&1)
    echo "$shown" | grep -qx "TeamIdentifier=$team" || fail "$1 ($arch) is not signed by team $team"
    echo "$shown" | grep -q '^Authority=Developer ID Application: ' ||
      fail "$1 ($arch) is not signed with a Developer ID Application certificate"
    echo "$shown" | grep -Eq '^CodeDirectory .*flags=0x[0-9a-f]+\([^)]*runtime' ||
      fail "$1 ($arch) lacks the hardened runtime"
    echo "$shown" | grep -q '^Timestamp=' || fail "$1 ($arch) has no secure timestamp"
  done
  echo "signed: $1"
}

hdiutil attach -nobrowse -noautoopen -readonly -mountpoint "$volume" "$dmg" >/dev/null
trap 'hdiutil detach -quiet "$volume"; rmdir "$volume"' EXIT

codesign --verify --strict --verbose=2 "$dmg" || fail "the DMG does not verify"
codesign --display --verbose=2 "$dmg" 2>&1 | grep -qx "TeamIdentifier=$team" || fail "the DMG is not signed by team $team"
xcrun stapler validate "$dmg" || fail "the DMG has no stapled ticket"
assess --type open --context context:primary-signature "$dmg" || fail "Gatekeeper does not accept the DMG"

check_code "$app"
check_code "$service"
check_code "$dagu"
if [ -n "$programs" ]; then
  # Sandbox VMs run only on Apple silicon.
  check_code "$helper" arm64
fi
xcrun stapler validate "$app" || fail "the app has no stapled ticket"
assess --type exec "$app" || fail "Gatekeeper does not accept the app"

[ "$(entitlements "$app")" = '{}' ] || fail "the app has entitlements: $(entitlements "$app")"
[ "$(entitlements "$dagu")" = '{}' ] || fail "dagu has entitlements: $(entitlements "$dagu")"
[ "$(entitlements "$service")" = "$apple_events" ] ||
  fail "the service host has entitlements $(entitlements "$service"), not $apple_events"
if [ -n "$programs" ]; then
  [ "$(entitlements "$helper")" = "$virtualization" ] ||
    fail "the helper of sandbox VMs has entitlements $(entitlements "$helper"), not $virtualization"
  # Signing the app must not sign the programs again, which changes them.
  diff -r "$programs" "$app/Contents/Resources/dagu-sandbox" ||
    fail "the programs of sandboxes in the app differ from those in $programs"
elif [ -n "$(ls -A "$app/Contents/Resources/dagu-sandbox")" ]; then
  fail "the app has programs of sandboxes, but none were given to compare"
fi
for bundle in "$app" "$service"; do
  [ "$(plutil -extract LSMinimumSystemVersion raw "$bundle/Contents/Info.plist")" = 13.0 ] ||
    fail "$bundle does not run on macOS 13"
done
[ "$(cat "$app/Contents/Resources/install-owner")" = desktop ] || fail "the app's dagu has no desktop marker"
echo "the DMG and the app are notarized and stapled"
