#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Restarts or stops the user unit of the Dagu Desktop package in every
# running systemd user manager, for the package scripts (RFC 033, Linux
# packages and repositories).
#
#   package-service.sh restart   after an upgrade, where the unit runs
#   package-service.sh stop      before the package is removed
#
# stop writes the removal marker, which keeps hosts of the package from
# starting, stops the unit, and waits until no service process remains.
# A service process is one that the kernel reports in the unit's cgroup and
# executing from the package folder: the host, or start-all, which holds
# the lifeline, the pipe that the host passes only to it as standard input.
# Runs and the command line tool keep running and do not count. When one
# remains, stop clears the marker, names its user, and fails.
set -eu

unit=dagu-desktop.service
folder=/usr/lib/dagu-desktop
marker=/run/dagu-desktop-removal
# systemd stops a user unit within 90 seconds, and a stopping service may
# wait 30 more for its start lock.
stop_seconds=120

say() {
	echo "dagu-desktop: $*" >&2
}

# Prints the UID of each running user manager.
user_managers() {
	[ -d /run/systemd/system ] || return 0
	systemctl list-units --no-legend --plain --state=running 'user@*.service' |
		sed -n 's/^user@\([0-9][0-9]*\)\.service .*/\1/p'
}

# Prints the name of the user with the UID $1, or the UID.
user_name() {
	name=$(getent passwd "$1" | cut -d: -f1)
	echo "${name:-UID $1}"
}

# Runs systemctl --user with the remaining arguments as the user with the
# UID $1. It reaches the user's manager on its private socket, which needs
# no session bus.
user_systemctl() {
	uid=$1
	shift
	gid=$(getent passwd "$uid" | cut -d: -f4)
	[ -n "$gid" ] || return 1
	setpriv --reuid="$uid" --regid="$gid" --clear-groups \
		env XDG_RUNTIME_DIR="/run/user/$uid" systemctl --user "$@"
}

restart() {
	for uid in $(user_managers); do
		if ! user_systemctl "$uid" daemon-reload || ! user_systemctl "$uid" try-restart "$unit"; then
			say "Cannot restart the Dagu Desktop service of $(user_name "$uid"); it runs the previous version until it restarts."
		fi
	done
}

# Prints "<UID> <PID>" for each service process.
service_processes() {
	for process in /proc/[0-9]*; do
		executable=$(readlink "$process/exe" 2>/dev/null) || continue
		case $executable in
		"$folder/dagu-desktop" | "$folder/dagu-desktop (deleted)") ;;
		"$folder"/*)
			case $(readlink "$process/fd/0" 2>/dev/null) in
			pipe:*) ;;
			*) continue ;;
			esac
			;;
		*) continue ;;
		esac
		# cgroup v2 lists one line, v1 one per hierarchy, each ending in
		# the path of the cgroup.
		uid=$(sed -n 's|^[0-9]*:[^:]*:.*/user@\([0-9][0-9]*\)\.service/\(.*/\)\{0,1\}dagu-desktop\.service$|\1|p' \
			"$process/cgroup" 2>/dev/null | head -n 1)
		if [ -n "$uid" ]; then
			echo "$uid ${process#/proc/}"
		fi
	done
}

stop() {
	# The marker outlasts only a stop that succeeds; the package scripts
	# clear it once the package is gone.
	trap 'rm -f "$marker"' EXIT
	trap 'exit 1' HUP INT TERM
	: >"$marker"
	# The wait below tells whether the service stopped.
	for uid in $(user_managers); do
		user_systemctl "$uid" stop --no-block "$unit" 2>/dev/null || :
	done
	deadline=$(($(date +%s) + stop_seconds))
	remaining=$(service_processes)
	while [ -n "$remaining" ]; do
		if [ "$(date +%s)" -ge "$deadline" ]; then
			echo "$remaining" | while read -r uid pid; do
				say "The Dagu Desktop service of $(user_name "$uid") did not stop: process $pid still runs."
			done
			say "End it, for example with kill, then remove dagu-desktop again."
			exit 1
		fi
		sleep 1
		remaining=$(service_processes)
	done
	trap - EXIT HUP INT TERM
}

case ${1:-} in
restart) restart ;;
stop) stop ;;
*)
	echo "usage: $0 restart | stop" >&2
	exit 2
	;;
esac
