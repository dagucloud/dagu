#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Checks the background service of a built Dagu Desktop AppImage on a
# hosted Linux runner. Without a systemd user manager, the app runs Dagu
# until it quits. With one, the app copies the image and enables its user
# unit; systemd restarts the host after kill -9 also once the image is
# gone, and a stop ends only the host, whose service then stops on its
# lifeline. It turns on lingering and enables a user unit, so it never runs
# on a developer's computer.
#
#   check-service.sh <AppImage>
set -eu

unit=dagu-desktop-appimage.service
desktop="$HOME/.local/share/dagu-desktop"
log="$desktop/logs/service.log"
image="$RUNNER_TEMP/Dagu Desktop.AppImage"
logs="$RUNNER_TEMP/dagu-desktop-check"

report() {
  systemctl --user status "$unit" --no-pager 2>&1 | head -n 30 || true
  cat "$desktop/settings.json" 2>/dev/null || true
  tail -n 40 "$log" 2>/dev/null || true
  for app_log in "$logs"/app-*.log; do
    if [ -f "$app_log" ]; then
      echo "== $app_log"
      tail -n 40 "$app_log"
    fi
  done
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

service_runs() {
  python3 - "$desktop/run/host.sock" 2>/dev/null <<'EOF' | grep -q '"state":"running"'
import socket, sys
connection = socket.socket(socket.AF_UNIX)
connection.settimeout(5)
connection.connect(sys.argv[1])
connection.sendall(b'{"command": "status"}\n')
print(connection.makefile().readline())
EOF
}

no_host() {
  ! pgrep -f -- 'dagu-desktop --service' >/dev/null
}

no_service() {
  ! pgrep -f -- 'start-all --lifeline=stdin' >/dev/null
}

unit_active() {
  systemctl --user is-active --quiet "$unit"
}

main_pid() {
  systemctl --user show --property=MainPID --value "$unit"
}

main_pid_moved_from() {
  current=$(main_pid)
  [ "$current" != 0 ] && [ "$current" != "$1" ]
}

mkdir -p "$logs"
cp "$1" "$image"
chmod 755 "$image"
Xvfb :99 -screen 0 1280x800x24 >/dev/null 2>&1 &
export DISPLAY=:99
wait_for 30 test -S /tmp/.X11-unix/X99 || fail "Xvfb did not start"

env -u XDG_RUNTIME_DIR -u DBUS_SESSION_BUS_ADDRESS "$image" >"$logs/app-1.log" 2>&1 &
app=$!
wait_for 180 service_runs || fail "the app did not run Dagu without a user manager"
[ ! -e "$HOME/.config/systemd/user/$unit" ] || fail "the app wrote its unit without a user manager"
kill "$app"
wait_for 30 no_host || fail "the host outlived the app"
wait_for 60 no_service || fail "the service outlived its lifeline"
echo "ran Dagu while the app was open"

sudo loginctl enable-linger "$(id -un)"
XDG_RUNTIME_DIR="/run/user/$(id -u)"
export XDG_RUNTIME_DIR
wait_for 60 test -S "$XDG_RUNTIME_DIR/systemd/private" || fail "no systemd user manager started"
# What the first service left, such as its registry entries, goes stale,
# so that the app does not ask whether another Dagu runs.
sleep 35

"$image" >"$logs/app-2.log" 2>&1 &
app=$!
wait_for 180 unit_active || fail "the app did not start its unit"
systemctl --user is-enabled --quiet "$unit" || fail "the app did not enable its unit"
copy=$(readlink -f "$desktop/dagu-desktop.AppImage")
version=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["activeVersion"])' "$desktop/settings.json")
[ "$copy" = "$desktop/versions/$version/dagu-desktop.AppImage" ] || fail "the link does not name the active version"
cmp -s "$image" "$copy" || fail "the active version is not a copy of the image"
wait_for 90 service_runs || fail "the host of the unit did not report Dagu running"
tr '\0' '\n' <"/proc/$(main_pid)/environ" | grep -qxF "APPIMAGE=$copy" ||
  fail "the unit does not run the copy"
echo "registered $unit, running $copy"

kill "$app"
rm -f "$image"
pid=$(main_pid)
kill -9 "$pid"
wait_for 40 main_pid_moved_from "$pid" || fail "systemd did not restart the host after kill -9"
wait_for 90 service_runs || fail "the restarted host did not report Dagu running"
echo "restarted without the app and its image: host $pid, then $(main_pid)"

[ "$(systemctl --user show --property=KillMode --value "$unit")" = process ] ||
  fail "a stop of the unit ends more than the host"
lines=$(wc -l <"$log")
systemctl --user stop "$unit"
wait_for 60 no_service || fail "the service kept running after the unit stopped"
stopped=$(tail -n "+$((lines + 1))" "$log")
echo "$stopped" | grep -qF "Standard input closed" || fail "the service did not stop on its lifeline"
! echo "$stopped" | grep -qF "Received shutdown signal" || fail "systemd signaled the service"
echo "stopped the host; the service stopped on its lifeline"
