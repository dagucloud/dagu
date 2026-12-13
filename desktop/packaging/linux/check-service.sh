#!/bin/sh
# Copyright The Dagu Authors
# SPDX-License-Identifier: GPL-3.0-or-later

# Checks the background service of a built Dagu Desktop AppImage on a
# hosted Linux runner. Without a systemd user manager, the app runs Dagu
# until it quits. With one, started with no login session as at boot, the
# app copies the image, enables its user unit, adds a login item that
# starts the copy through the link, and turns on lingering without
# sudo. systemd restarts the host after kill -9 also once the image
# is gone. At a boot, the unit runs Dagu without the variable of a locked
# keychain until a login unlocks it, and keeps Dagu stopped after Stop
# Dagu. A stop ends only the host, whose service then stops on its
# lifeline. With a tray, which a stand-in StatusNotifierWatcher gives, the
# app shows its icon with the menu of RFC 033 §Everyday use. The app turns
# on lingering and enables a user unit, so the check never runs on a
# developer's computer.
#
#   check-service.sh <AppImage>
set -eu

unit=dagu-desktop-appimage.service
desktop="$HOME/.local/share/dagu-desktop"
log="$desktop/logs/service.log"
image="$RUNNER_TEMP/Dagu Desktop.AppImage"
logs="$RUNNER_TEMP/dagu-desktop-check"
user=$(id -un)
uid=$(id -u)
manager_cgroup="/sys/fs/cgroup/user.slice/user-$uid.slice/user@$uid.service"
# The password of the login keyring, which a login unlocks.
keyring_password=check-keyring-1
# A variable that the host keeps in the keychain for the service.
secret_name=DAGU_CHECK_SECRET
secret_value=check-secret-1

report() {
  systemctl --user status "$unit" --no-pager 2>&1 | head -n 30 || true
  sudo journalctl --no-pager --lines=40 _SYSTEMD_USER_UNIT="$unit" 2>&1 || true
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

# Sends the request $1 to the host and prints its answer.
request() {
  python3 - "$desktop/run/host.sock" "$1" 2>/dev/null <<'EOF'
import socket, sys
connection = socket.socket(socket.AF_UNIX)
connection.settimeout(5)
connection.connect(sys.argv[1])
connection.sendall(sys.argv[2].encode() + b'\n')
print(connection.makefile().readline())
EOF
}

service_runs() {
  request '{"command": "status"}' | grep -q '"state":"running"'
}

service_stopped() {
  request '{"command": "status"}' | grep -q '"state":"stopped"'
}

# Reports whether the newest service has the kept variable.
service_has_secret() {
  pid=$(pgrep -n -f -- 'start-all --lifeline=stdin') &&
    tr '\0' '\n' <"/proc/$pid/environ" | grep -qxF "$secret_name=$secret_value"
}

# Reports whether the host wrote $1 to its standard error, which the
# journal keeps.
host_logged() {
  sudo journalctl --no-pager _SYSTEMD_USER_UNIT="$unit" | grep -qF "$1"
}

lingers() {
  [ "$(loginctl show-user "$uid" --property=Linger --value 2>/dev/null)" = yes ]
}

manager_processes_exited() {
  [ -z "$(find "$manager_cgroup" -name cgroup.procs -exec cat {} + 2>/dev/null)" ]
}

# Stops the user manager. systemd reports it stopped while the processes
# it killed, such as the FUSE runtime of the AppImage, still exit, and can
# then leave its delegated cgroup behind. A start that finds that cgroup
# fails with 219/CGROUP. A boot has neither, so the stop waits for those
# processes and removes the empty cgroup that systemd left.
stop_user_manager() {
  sudo systemctl stop "user@$uid.service"
  wait_for 30 manager_processes_exited || fail "the processes of the stopped user manager did not exit"
  sudo find "$manager_cgroup" -depth -type d -exec rmdir {} + 2>/dev/null || :
  [ ! -d "$manager_cgroup" ] || fail "cannot remove the cgroup of the stopped user manager"
}

# Starts the user manager with no login session, as logind does at boot
# for a user who lingers.
start_user_manager() {
  sudo systemctl start "user@$uid.service" || fail "the user manager did not start"
  wait_for 60 test -S "$XDG_RUNTIME_DIR/systemd/private" || fail "no systemd user manager started"
}

boot() {
  stop_user_manager
  start_user_manager
}

# Prints whether the login keyring is locked, as the Secret Service says.
keyring_locked() {
  busctl --user get-property org.freedesktop.secrets /org/freedesktop/secrets/collection/login \
    org.freedesktop.Secret.Collection Locked 2>&1
}

# Starts GNOME Keyring with the login keyring unlocked, creating it.
create_keyring() {
  printf %s "$keyring_password" | gnome-keyring-daemon --daemonize --components=secrets --unlock >/dev/null
  [ "$(keyring_locked)" = "b false" ]
}

no_keyring_daemon() {
  ! pgrep -u "$uid" -x gnome-keyring-d >/dev/null
}

# Unlocks the login keyring of the running GNOME Keyring through its
# control socket, as PAM does at login, which no D-Bus signal announces.
unlock_keyring() {
  python3 - "$XDG_RUNTIME_DIR/keyring/control" "$keyring_password" <<'EOF'
import socket, struct, sys
UNLOCK = 1
password = sys.argv[2].encode()
packet = struct.pack(">II", UNLOCK, len(password)) + password
connection = socket.socket(socket.AF_UNIX)
connection.settimeout(10)
connection.connect(sys.argv[1])
# A zero byte first, with which the daemon checks the peer's credentials.
connection.sendall(b"\0" + struct.pack(">I", 4 + len(packet)) + packet)
answer = connection.makefile("rb").read(8)
sys.exit(len(answer) != 8 or struct.unpack(">II", answer)[1] != 0)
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

# Reports whether a connection on the session bus owns the name $1.
owns_name() {
  gdbus call --session --dest org.freedesktop.DBus --object-path /org/freedesktop/DBus \
    --method org.freedesktop.DBus.NameHasOwner "$1" 2>/dev/null | grep -qF '(true,)'
}

# Prints the layout of the menu of the tray item that registered, with the
# label of each item.
tray_menu() {
  read -r tray_name tray_path <"$tray_items"
  menu=$(gdbus call --session --dest "$tray_name" --object-path "$tray_path" \
    --method org.freedesktop.DBus.Properties.Get org.kde.StatusNotifierItem Menu |
    sed -n "s/.*objectpath '\([^']*\)'.*/\1/p")
  [ -n "$menu" ] || return 1
  gdbus call --session --dest "$tray_name" --object-path "$menu" \
    --method com.canonical.dbusmenu.GetLayout 0 -1 '[]'
}

# Reports whether the tray menu shows each of the labels.
tray_shows() {
  layout=$(tray_menu) || return 1
  for label in "$@"; do
    echo "$layout" | grep -qF "<'$label" || return 1
  done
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

# The hosted runner lingers from boot. Without lingering or a session,
# logind would stop the user manager too.
sudo loginctl disable-linger "$user"
stop_user_manager
! lingers || fail "the runner lingers before the app turns lingering on"
XDG_RUNTIME_DIR="/run/user/$uid"
DBUS_SESSION_BUS_ADDRESS="unix:path=$XDG_RUNTIME_DIR/bus"
export XDG_RUNTIME_DIR DBUS_SESSION_BUS_ADDRESS
start_user_manager
create_keyring || fail "cannot create the login keyring: $(keyring_locked)"
# What the first service left, such as its registry entries, goes stale,
# so that the app does not ask whether another Dagu runs.
sleep 35

# A desktop with a tray: the app shows its icon, whose menu is read below.
tray_items="$logs/tray-items"
python3 "$(dirname "$0")/status-notifier-watcher.py" "$tray_items" >"$logs/tray-watcher.log" 2>&1 &
watcher=$!
wait_for 10 owns_name org.kde.StatusNotifierWatcher || fail "the stand-in tray did not start: $(cat "$logs/tray-watcher.log")"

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
wait_for 30 lingers || fail "the app did not turn on lingering"
wait_for 30 python3 -c 'import json, sys; sys.exit(json.load(open(sys.argv[1])).get("enabledLinger") is not True)' \
  "$desktop/settings.json" || fail "the app did not record that it turned on lingering"
[ -z "$(loginctl show-user "$uid" --property=Sessions --value)" ] || fail "the runner has a login session"
echo "the app turned on lingering without sudo; the unit runs Dagu with no login session"
wait_for 10 grep -qxF "Exec=\"$desktop/dagu-desktop.AppImage\" --hidden" "$HOME/.config/autostart/dagu-desktop.desktop" ||
  fail "the login item does not start the link to the active version"
wait_for 30 test -s "$tray_items" || fail "the app showed no tray icon"
wait_for 60 tray_shows "Dagu is running" "Schedules are running" "Open Dagu" "Settings" "Troubleshoot" \
  "Pause Schedules" "Quit Dagu Desktop" || fail "the tray menu lacks an item: $(tray_menu 2>&1 | head -c 3000)"
echo "showed the tray icon with its menu"

kill "$app"
kill "$watcher"
rm -f "$image"
pid=$(main_pid)
kill -9 "$pid"
wait_for 40 main_pid_moved_from "$pid" || fail "systemd did not restart the host after kill -9"
wait_for 90 service_runs || fail "the restarted host did not report Dagu running"
echo "restarted without the app and its image: host $pid, then $(main_pid)"

kept=$(request "{\"command\": \"restart\", \"keep\": {\"$secret_name\": \"$secret_value\"}}")
echo "$kept" | grep -q '"status"' || fail "the host did not keep the variable in the keychain: $kept"
wait_for 90 service_has_secret || fail "the service did not get the variable from the keychain"
# The keyring daemon of the check would outlive the user manager. At boot
# none runs, and the host's read starts one, locked.
pkill -u "$uid" -x gnome-keyring-d || :
wait_for 10 no_keyring_daemon || fail "the keyring daemon did not stop"
boot
wait_for 90 service_runs || fail "the unit did not run Dagu at boot"
[ "$(keyring_locked)" = "b true" ] || fail "the keyring is not locked at boot: $(keyring_locked)"
! service_has_secret || fail "the service got the variable from a locked keychain"
wait_for 10 host_logged "Dagu starts without $secret_name" || fail "the log does not name the missing variable"
echo "ran Dagu at boot without the variable of the locked keychain"
# The reads that follow the start of the host end within about a minute,
# so that only the login below can lead the host to read again.
sleep 65
# A login: logind announces the session before PAM unlocks the keychain.
sudo runuser -l "$user" -c true || fail "cannot log in"
sleep 3
unlock_keyring || fail "cannot unlock the login keyring"
wait_for 90 service_has_secret ||
  fail "the host did not restart Dagu once a login unlocked the keychain: $(keyring_locked)"
echo "restarted Dagu with the variable once a login unlocked the keychain"

request '{"command": "stop"}' >/dev/null
wait_for 60 no_service || fail "Stop Dagu did not stop the service"
boot
wait_for 60 service_stopped || fail "the host did not start at boot"
sleep 10
no_service || fail "Dagu started at boot after Stop Dagu"
request '{"command": "start"}' >/dev/null
wait_for 90 service_runs || fail "Start Dagu did not start the service"
echo "Dagu stayed stopped across a boot until Start Dagu"

[ "$(systemctl --user show --property=KillMode --value "$unit")" = process ] ||
  fail "a stop of the unit ends more than the host"
lines=$(wc -l <"$log")
systemctl --user stop "$unit"
wait_for 60 no_service || fail "the service kept running after the unit stopped"
stopped=$(tail -n "+$((lines + 1))" "$log")
echo "$stopped" | grep -qF "Standard input closed" || fail "the service did not stop on its lifeline"
! echo "$stopped" | grep -qF "Received shutdown signal" || fail "systemd signaled the service"
echo "stopped the host; the service stopped on its lifeline"
