#!/bin/sh
# Copyright The Dagu Authors
# SPDX-License-Identifier: GPL-3.0-or-later

# Runs a command on a virtual display of its own, with the window manager and
# the D-Bus session that computer steps need. Each runs in a session of its
# own, so a signal that asks the command to finish its work leaves the display
# up until it has.
set -eu

started=$(mktemp -d)
mkfifo "$started/display"
setsid Xvfb -displayfd 3 -screen 0 "${DAGU_DESKTOP_SIZE:-1280x800}x24" -nolisten tcp \
  3>"$started/display" >"$started/log" 2>&1 &
if ! read -r number <"$started/display"; then
  cat "$started/log" >&2
  echo "dagu-desktop: the virtual display did not start" >&2
  exit 1
fi
rm -r "$started"

export DISPLAY=":$number"
DBUS_SESSION_BUS_ADDRESS=$(dbus-daemon --session --fork --print-address)
export DBUS_SESSION_BUS_ADDRESS
setsid openbox >/dev/null 2>&1 &

exec "$@"
