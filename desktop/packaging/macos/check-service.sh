#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Checks the background service of a built Dagu Desktop on a hosted macOS
# runner: opening the app copies the service and registers it, launchd
# restarts the host after kill -9 also once the app is gone, and
# unregistering stops it. Given a second build of the same version, it also
# checks that launchd starts the service after an update replaced the app
# and the copy. It registers a login item, so it never runs on a
# developer's Mac.
#
#   check-service.sh <Dagu Desktop.app> [<second build of Dagu Desktop.app>]
set -eu

label=sh.dagu.desktop.service
job="gui/$(id -u)/$label"
desktop="$HOME/Library/Application Support/Dagu Desktop"
app="$RUNNER_TEMP/Dagu Desktop.app"
version=$(plutil -extract CFBundleShortVersionString raw "$1/Contents/Info.plist")
copy="$desktop/versions/$version"
host="$copy/Dagu Desktop Service.app/Contents/MacOS/dagu-desktop"

report() {
  launchctl print "$job" 2>&1 || true
  cat "$desktop/settings.json" 2>/dev/null || true
  tail -n 40 "$desktop/logs/service.log" 2>/dev/null || true
}

fail() {
  echo "FAIL: $*"
  report
  exit 1
}

# Runs the command until it succeeds, for at most $1 seconds.
wait_for() {
  seconds=$1
  shift
  while ! "$@"; do
    seconds=$((seconds - 1))
    [ "$seconds" -gt 0 ] || return 1
    sleep 1
  done
}

host_pid() {
  launchctl print "$job" 2>/dev/null | awk '$1 == "pid" && $2 == "=" {print $3; exit}'
}

host_runs() {
  [ -n "$(host_pid)" ]
}

host_moved_from() {
  current=$(host_pid)
  [ -n "$current" ] && [ "$current" != "$1" ]
}

service_runs() {
  printf '{"command": "status"}\n' | nc -w 5 -U "$desktop/run/host.sock" 2>/dev/null |
    grep -q '"state":"running"'
}

job_gone() {
  ! launchctl print "$job" >/dev/null 2>&1
}

# Prints the code hash of the native architecture of $1.
cdhash() {
  codesign --display --verbose=3 "$1" 2>&1 | sed -n 's/^CDHash=//p'
}

ditto "$1" "$app"
open "$app"
wait_for 60 host_runs || fail "launchd did not start the host after the app opened"
codesign --verify --deep --strict "$copy/Dagu Desktop Service.app" || fail "the copy lost its signature"
codesign --verify --strict "$copy/dagu" || fail "the copied dagu lost its signature"
cmp -s "$copy/dagu" "$1/Contents/MacOS/dagu" || fail "the copied dagu differs from the app's"
[ "$(cat "$copy/install-owner")" = managed-copy ] || fail "the copied dagu has no managed-copy marker"
[ "$(plutil -extract activeVersion raw "$desktop/settings.json")" = "$version" ] ||
  fail "settings.json does not name $version as active"
wait_for 90 service_runs || fail "the host did not report Dagu running"
launchctl print "$job" | grep -E '^[[:space:]]*(state|program|path) =' || true

pkill -f "$app/Contents/MacOS/dagu-desktop" || true
rm -rf "$app"
pid=$(host_pid)
kill -9 "$pid"
wait_for 40 host_moved_from "$pid" || fail "launchd did not restart the host after kill -9"
wait_for 90 service_runs || fail "the restarted host did not report Dagu running"
echo "restarted without the app: host $pid, then $(host_pid)"

# The update replaces the copy in place, which the app never does, so that
# launchd starts other code for the registered job. launchd starts it only
# when the job's code requirement (LWCR) names the signer, as for a
# Developer ID build, and not the code hash, as for an ad hoc build, which
# fails with EX_CONFIG.
if [ $# -gt 1 ]; then
  replaced=$(cdhash "$copy/Dagu Desktop Service.app")
  ditto "$2" "$app"
  rm -rf "$copy/Dagu Desktop Service.app" "$copy/dagu"
  ditto --noqtn "$2/Contents/Helpers/Dagu Desktop Service.app" "$copy/Dagu Desktop Service.app"
  ditto --noqtn "$2/Contents/MacOS/dagu" "$copy/dagu"
  chmod 700 "$copy/dagu"
  codesign --verify --deep --strict "$copy/Dagu Desktop Service.app" || fail "the update's copy does not verify"
  [ "$(cdhash "$copy/Dagu Desktop Service.app")" != "$replaced" ] || fail "the update has the code of the build it replaces"
  pid=$(host_pid)
  kill -9 "$pid"
  wait_for 40 host_moved_from "$pid" || fail "launchd did not start the updated host"
  wait_for 90 service_runs || fail "the updated host did not report Dagu running"
  echo "updated in place: host $pid, then $(host_pid)"
fi

[ "$("$host" --unregister-service)" = not-registered ] || fail "unregistering reported another status"
wait_for 20 job_gone || fail "launchd kept the job after it was unregistered"
echo "unregistered"
