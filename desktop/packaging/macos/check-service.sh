#!/bin/sh
# Copyright The Dagu Authors
# SPDX-License-Identifier: GPL-3.0-or-later

# Checks the background service of a built Dagu Desktop on a hosted
# macOS runner: opening the app copies the service, registers it and
# adds a login item, the app lives in the menu bar, Cmd+Q and the quit
# Apple Event only close its windows, a window opens in front, the Edit
# and Window menus handle their keys, Pause Schedules and Resume
# Schedules set the scheduler pause, the open menu of the icon stays
# open when the pause changes, Quit stops Dagu until the app opens
# again also when launchd restarts the host, launchd restarts the host
# after kill -9 also once the app is gone, and unregistering stops it.
# Given a second build of the same version, both signed with a Developer
# ID, it also checks that the service keeps running when an update
# replaces the app and the copy. It registers a login item, so it never
# runs on a developer's Mac. It drives the app through System Events,
# which the runner lets osascript control, clicks the menu bar icon with
# a posted mouse event, and reads the active app from LaunchServices.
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
login_item="$HOME/Library/LaunchAgents/sh.dagu.desktop.plist"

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

host_status() {
  printf '{"command": "status"}\n' | nc -w 5 -U "$desktop/run/host.sock" 2>/dev/null
}

service_runs() {
  host_status | grep -q '"state":"running"'
}

service_stopped() {
  host_status | grep -q '"state":"stopped"'
}

app_pid() {
  pgrep -f "$app/Contents/MacOS/dagu-desktop"
}

app_gone() {
  ! app_pid >/dev/null
}

# Runs the AppleScript statements in System Events, where dagu is the
# process of the app.
tell_app() {
  {
    echo 'tell application "System Events"'
    echo "set dagu to first process whose unix id is $(app_pid)"
    printf '%s\n' "$@"
    echo 'end tell'
  } | osascript -
}

has_windows() {
  [ "$(tell_app 'count windows of dagu')" -gt 0 ] 2>/dev/null
}

no_windows() {
  [ "$(tell_app 'count windows of dagu')" = 0 ]
}

# LaunchServices lists foreground apps in the Dock and the app switcher.
app_type() {
  lsappinfo info -only ApplicationType "$(lsappinfo find pid="$(app_pid)")" | grep -q "\"$1\""
}

window_in_front_is() {
  [ "$(tell_app 'name of front window of dagu')" = "$1" ]
}

# Reports whether the process $1 is the active app, as LaunchServices
# reports it. System Events names Finder as frontmost while an app of the
# menu bar is active.
in_front() {
  lsappinfo info "$(lsappinfo find pid="$1")" | head -n 1 | grep -q '(in front)'
}

window_in_front() {
  in_front "$(app_pid)" && has_windows
}

# Fails unless the app and Dagu still run, and no stop was recorded, after
# $1.
kept_running() {
  app_pid >/dev/null || fail "$1 ended the app"
  service_runs || fail "$1 stopped Dagu"
  ! grep -q stoppedByQuit "$desktop/settings.json" || fail "$1 recorded a stop"
}

# Copies the page in front with Cmd+A and Cmd+C, and reports whether the
# copy holds $1. The page writes the copy after the keys return, so the
# copy has five seconds to arrive.
copies() {
  printf '' | pbcopy
  tell_app 'keystroke "a" using command down' 'keystroke "c" using command down'
  for _ in 1 2 3 4 5; do
    pbpaste | grep -q "$1" && return
    sleep 1
  done
  return 1
}

pasteboard_holds() {
  [ "$(pbpaste)" = "$1" ]
}

# Reports whether the field in focus holds a port. Cmd+A and Cmd+C copy
# the value of a field, and the whole page outside one.
port_in_focus() {
  printf '' | pbcopy
  tell_app 'keystroke "a" using command down' 'keystroke "c" using command down'
  for _ in 1 2 3; do
    case $(pbpaste) in
      '' | *[!0-9]*) sleep 1 ;;
      *) return ;;
    esac
  done
  return 1
}

# Presses Tab until the port field has the focus. Tab saves nothing, and
# whether it stops at the controls before the field, about twenty,
# depends on the keyboard navigation setting.
focus_port() {
  for _ in $(seq 40); do
    tell_app 'key code 48' && port_in_focus && return
  done
  return 1
}

# Posts a left click at the point $1 $2 of the screen.
click_at() {
  osascript -l JavaScript - "$1" "$2" <<'EOF'
ObjC.import('CoreGraphics')
function run([x, y]) {
  // A left mouse down and up, event types 1 and 2, at the HID event tap.
  for (const type of [1, 2]) {
    $.CGEventPost(0, $.CGEventCreateMouseEvent(null, type, { x: Number(x), y: Number(y) }, 0))
  }
}
EOF
}

# Opens the menu of the app's menu bar icon. The icon opens its menu on a
# mouse down, which an accessibility press does not send, so the click is
# posted at its center.
open_tray_menu() {
  center=$(tell_app 'set {x, y} to position of menu bar item 1 of menu bar 2 of dagu' \
    'set {w, h} to size of menu bar item 1 of menu bar 2 of dagu' \
    'return ((x + w div 2) as text) & " " & ((y + h div 2) as text)')
  # shellcheck disable=SC2086 # The center splits into its x and y.
  click_at $center
}

# Reports whether a menu of the app is on screen: the window server lists
# a window of the app at the level of pop-up menus, 101.
tray_menu_open() {
  osascript -l JavaScript - "$(app_pid)" <<'EOF' | grep -qx true
ObjC.import('CoreGraphics')
function run([pid]) {
  // The windows on screen, option 1.
  const windows = ObjC.deepUnwrap(ObjC.castRefToObject($.CGWindowListCopyWindowInfo(1, 0)))
  return windows.some(w => w.kCGWindowOwnerPID == Number(pid) && w.kCGWindowLayer == 101)
}
EOF
}

# Chooses $1 in the menu of the app's menu bar icon.
choose_in_tray() {
  open_tray_menu
  wait_for 10 osascript -e 'on run {appPid, itemName}' \
    -e 'tell application "System Events" to click menu item itemName of menu 1 of menu bar item 1 of menu bar 2 of (first process whose unix id is (appPid as integer))' \
    -e 'end run' "$(app_pid)" "$1"
}

# Calls the server's scheduler pause API as the desktop user, over the
# local socket, with the further arguments of curl.
scheduler_pause() {
  key=$(plutil -extract profile.id raw "$desktop/settings.json" | cut -c 1-16)
  curl -sf -m 5 --unix-socket "$desktop/run/$key.sock" "$@" http://localhost/api/v1/services/scheduler/pause
}

# Reports whether the server tells the desktop user that the scheduler
# pause is $1: true or false.
scheduler_paused() {
  scheduler_pause | grep -q "\"paused\":$1"
}

# Reports whether the tooltip of the menu bar icon, which the app sets with
# the menu after each poll, shows $1.
tray_shows() {
  [ "$(tell_app 'help of menu bar item 1 of menu bar 2 of dagu')" = "Dagu Desktop: $1" ]
}

job_gone() {
  ! launchctl print "$job" >/dev/null 2>&1
}

# Prints the code hash of the native architecture of $1.
cdhash() {
  codesign --display --verbose=3 "$1" 2>&1 | sed -n 's/^CDHash=//p'
}

# Prints the launch requirement (LWCR) of the job, which Background Task
# Management records when the copy registers.
launch_requirement() {
  sudo sh -c 'cat "$(ls -t /private/var/db/com.apple.backgroundtaskmanagement/BackgroundItems-v*.btm | head -n 1)"' |
    python3 -I "$(dirname "$0")/launch-requirement.py" "$label"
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
wait_for 30 test -f "$login_item" || fail "the app added no login item once it registered the service"
launchctl print "$job" | grep -E '^[[:space:]]*(state|program|path) =' || true

wait_for 30 has_windows || fail "the app opened no window"
wait_for 10 app_type Foreground || fail "the open app is missing from Cmd+Tab"
osascript -e 'tell application id "sh.dagu.desktop" to quit' || fail "cannot send the quit Apple Event"
wait_for 30 no_windows || fail "the quit Apple Event left a window open"
wait_for 10 app_type UIElement || fail "the windowless app stayed in Cmd+Tab"
kept_running "the quit Apple Event"

# A window opens in front of the active app on the first click.
osascript -e 'tell application "Finder" to activate'
wait_for 10 in_front "$(pgrep -x Finder)" || fail "Finder did not come to the front"
choose_in_tray "Open Dagu" || fail "cannot choose Open Dagu in the menu bar"
wait_for 30 window_in_front || fail "Open Dagu did not bring a window to the front"
wait_for 10 app_type Foreground || fail "Open Dagu did not restore Cmd+Tab"

tell_app 'keystroke "," using command down' || fail "cannot press Cmd+,"
wait_for 10 window_in_front_is "Dagu Desktop Settings" || fail "Cmd+, did not open Settings"
tell_app 'keystroke "w" using command down' || fail "cannot press Cmd+W"
wait_for 10 window_in_front_is Dagu || fail "Cmd+W did not return to Dagu"
app_type Foreground || fail "closing Settings removed the open app from Cmd+Tab"

tell_app 'keystroke "q" using command down' || fail "cannot press Cmd+Q"
wait_for 30 no_windows || fail "Cmd+Q left a window open"
wait_for 10 app_type UIElement || fail "Cmd+Q left the app in Cmd+Tab"
kept_running "Cmd+Q"

# The paste waits until Settings has filled its page, which sets the port
# and enables its field. The browser's availability shows only then.
choose_in_tray "Settings…" || fail "cannot choose Settings in the menu bar"
wait_for 30 window_in_front || fail "Settings did not come to the front"
wait_for 10 app_type Foreground || fail "Settings is missing from Cmd+Tab"
wait_for 10 copies 'Browser .*available' || fail "Cmd+A and Cmd+C did not copy the Settings page"
focus_port || fail "Tab did not reach the port field"
printf 54321 | pbcopy
# The port field saves nothing until Save. The app handles the keys in
# order, and the copy of two pastes differs from what was pasted.
tell_app 'keystroke "a" using command down' \
  'keystroke "v" using command down' 'keystroke "v" using command down' \
  'keystroke "a" using command down' 'keystroke "c" using command down' ||
  fail "cannot paste into the port field"
wait_for 30 pasteboard_holds 5432154321 || fail "Cmd+V did not paste into the port field"
tell_app 'keystroke "w" using command down' || fail "cannot press Cmd+W"
wait_for 30 no_windows || fail "Cmd+W did not close Settings"
wait_for 10 app_type UIElement || fail "Cmd+W left the app in Cmd+Tab"

# The desktop user, an administrator, pauses and resumes the scheduler.
# The menu offers Resume once a poll found the pause.
choose_in_tray "Pause Schedules" || fail "cannot choose Pause Schedules in the menu bar"
wait_for 10 scheduler_paused true || fail "Pause Schedules did not pause the scheduler"
wait_for 20 tray_shows "Dagu is running. Schedules are paused" || fail "the menu bar icon did not show the pause"
choose_in_tray "Resume Schedules" || fail "cannot choose Resume Schedules in the menu bar"
wait_for 10 scheduler_paused false || fail "Resume Schedules did not resume the scheduler"

# A poll, every 10 s, that finds a change while the menu is open leaves
# the menu open, and the menu shows the change once it closes. The menu
# shows the resume first, so that the pause is a change.
wait_for 20 tray_shows "Dagu is running. Schedules are running" ||
  fail "the menu bar icon did not show the resume"
open_tray_menu
wait_for 10 tray_menu_open || fail "the menu bar icon did not open its menu"
scheduler_pause -H 'Content-Type: application/json' -d '{"paused": true}' >/dev/null ||
  fail "cannot pause the scheduler over the socket"
for _ in $(seq 15); do
  tray_menu_open || fail "the menu closed when a poll found the pause"
  sleep 1
done
# A click in the middle of the screen, away from the menu, closes it.
click_at 512 384
wait_for 20 tray_shows "Dagu is running. Schedules are paused" ||
  fail "the menu bar icon did not show the pause once its menu closed"
choose_in_tray "Resume Schedules" || fail "cannot choose Resume Schedules in the menu bar"
wait_for 10 scheduler_paused false || fail "Resume Schedules did not resume the scheduler"

choose_in_tray "Quit Dagu Desktop" || fail "cannot choose Quit Dagu Desktop in the menu bar"
wait_for 30 app_gone || fail "the app did not quit"
wait_for 60 service_stopped || fail "Quit did not stop Dagu"
pid=$(host_pid)
kill -9 "$pid"
wait_for 40 host_moved_from "$pid" || fail "launchd did not restart the host after Quit"
# A host that wants Dagu running reports it starting from the outset.
wait_for 30 service_stopped || fail "the restarted host started Dagu after Quit"
# Each start that registers the service rewrites the login item, so that
# the item follows an app that moved.
rm "$login_item"
open "$app"
wait_for 90 service_runs || fail "opening the app did not start Dagu again"
wait_for 30 test -f "$login_item" || fail "opening the app again did not add the login item again"
echo "Quit stopped Dagu until the app opened again"

pkill -f "$app/Contents/MacOS/dagu-desktop" || true
rm -rf "$app"
pid=$(host_pid)
kill -9 "$pid"
wait_for 40 host_moved_from "$pid" || fail "launchd did not restart the host after kill -9"
wait_for 90 service_runs || fail "the restarted host did not report Dagu running"
echo "restarted without the app: host $pid, then $(host_pid)"

# launchd starts the code of an update for the registered job only when it
# meets the job's launch requirement: the signing identifier and team of a
# Developer ID build (validation category 6), but the code hashes of an ad
# hoc one, which fails with EX_CONFIG. Hosted runners do not enforce it, so
# the requirement is read too. The update replaces the copy in place, which
# the app never does, so that launchd starts other code for the same job.
if [ $# -gt 1 ]; then
  team=$(codesign --display --verbose=2 "$copy/Dagu Desktop Service.app" 2>&1 | sed -n 's/^TeamIdentifier=//p')
  requirement=$(launch_requirement) || fail "cannot read the launch requirement"
  echo "launch requirement: $requirement"
  [ "$requirement" = "{\"signing-identifier\": \"$label\", \"team-identifier\": \"$team\", \"validation-category\": 6}" ] ||
    fail "the launch requirement does not name the Developer ID signer of the service"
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
