#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Checks a Dagu Desktop .deb or .rpm in a container of a distribution that
# runs systemd: the installed files, the service of a user, an upgrade, and
# removal. It runs a privileged container, so it runs only on a hosted
# runner.
#
#   check-package.sh <image> <package>
set -eu

unit=dagu-desktop.service
folder=/usr/lib/dagu-desktop
marker=/run/dagu-desktop-removal
user=alice
log=/tmp/package.log

# Runs the checks in a new container of the image, with systemd as its init.
outside() {
	image=$1
	package=$2
	case $package in
	*.deb) setup='apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq systemd procps' ;;
	*.rpm) setup='dnf install -y -q systemd procps-ng shadow-utils util-linux' ;;
	*)
		echo "Not a .deb or .rpm: $package" >&2
		exit 2
		;;
	esac
	docker build --quiet --tag dagu-desktop-check - <<EOF
FROM $image
ENV container=docker
RUN $setup
CMD ["/lib/systemd/systemd"]
EOF
	name=$(basename "$package")
	container=$(docker run --detach --privileged --cgroupns=private \
		--tmpfs /run --tmpfs /run/lock --tmpfs /tmp dagu-desktop-check)
	docker cp "$0" "$container:/check-package.sh"
	docker cp "$package" "$container:/$name"
	docker exec "$container" sh /check-package.sh --inside "/$name"
}

fail() {
	echo "FAIL: $*"
	if [ -n "${uid:-}" ]; then
		as_user systemctl --user status "$unit" --no-pager 2>&1 | head -n 30 || :
	fi
	journalctl --no-pager --lines=40 _SYSTEMD_USER_UNIT="$unit" 2>/dev/null || :
	tail -n 40 "/home/$user/.local/share/dagu-desktop/logs/service.log" 2>/dev/null || :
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

as_user() {
	setpriv --reuid="$uid" --regid="$gid" --init-groups \
		env HOME="/home/$user" XDG_RUNTIME_DIR="/run/user/$uid" "$@"
}

unit_active() {
	as_user systemctl --user is-active --quiet "$unit"
}

unit_stopped() {
	! unit_active
}

main_pid() {
	as_user systemctl --user show --property=MainPID --value "$unit"
}

# Prints the PID of the service that the host with the PID $1 started.
service_of() {
	pgrep -P "$1" -f 'start-all --lifeline=stdin'
}

host_runs_service() {
	service_of "$(main_pid)" >/dev/null
}

no_service() {
	! pgrep -u "$user" -f 'start-all --lifeline=stdin' >/dev/null
}

# Reports whether the service listens on its local socket, which it opens
# while it holds the start lock of its profile.
service_listens() {
	lock=$(echo "/home/$user/.local/share/dagu-desktop/run/"*.start.lock)
	[ -S "${lock%.start.lock}.sock" ]
}

# Takes the start lock as the user once the listening service released it,
# and keeps it until the process $holder ends. flock starts sleep once it
# holds the lock.
hold_start_lock() {
	wait_for 60 service_listens || fail "the service did not listen on its socket"
	holder=$(as_user sh -c 'flock -o "$0" sleep 600 >/dev/null 2>&1 & echo $!' "$lock")
	wait_for 30 pgrep -P "$holder" sleep >/dev/null || fail "the check did not get the start lock"
}

upgrade() {
	case $owner in
	apt) dpkg -i "$package" ;;
	dnf) rpm -U --replacepkgs "$package" ;;
	esac
}

remove() {
	case $owner in
	apt) apt-get remove -y -qq dagu-desktop ;;
	dnf) rpm -e dagu-desktop ;;
	esac
}

installed() {
	case $owner in
	apt) dpkg-query -W -f '${db:Status-Abbrev}' dagu-desktop | grep -q '^ii' ;;
	dnf) rpm -q dagu-desktop >/dev/null ;;
	esac
}

inside() {
	package=$1
	wait_for 60 test -S /run/systemd/private || fail "systemd did not start"
	systemctl is-system-running --wait >/dev/null || :
	case $package in
	*.deb)
		owner=apt
		apt-get update -qq
		DEBIAN_FRONTEND=noninteractive apt-get install -y -qq "$package"
		;;
	*.rpm)
		owner=dnf
		dnf install -y -q "$package"
		;;
	esac

	[ -x "$folder/dagu-desktop" ] && [ -x "$folder/dagu" ] || fail "the app or dagu is missing"
	[ "$(cat "$folder/install-owner")" = "$owner" ] || fail "the install-owner marker is not $owner"
	[ "$(readlink /usr/bin/dagu-desktop)" = "$folder/dagu-desktop" ] ||
		fail "/usr/bin/dagu-desktop does not link to the app"
	[ -f "/usr/lib/systemd/user/$unit" ] || fail "the user unit is missing"
	[ ! -e /usr/bin/dagu ] || fail "the package installed /usr/bin/dagu"
	if ldd "$folder/dagu-desktop" | grep 'not found'; then
		fail "the app misses libraries"
	fi
	ldconfig -p | grep -q 'libayatana-appindicator3\.so\.1' || fail "the tray library is missing"
	if "$folder/dagu" upgrade >"$log" 2>&1; then
		fail "dagu upgrade did not defer to $owner"
	fi
	grep -qF "Installed with $owner. Update with $owner." "$log" || fail "dagu upgrade did not name $owner"
	echo "installed with $owner"

	useradd --create-home "$user"
	uid=$(id -u "$user")
	gid=$(id -g "$user")
	# Lingering keeps the user manager while the user has no session, as a
	# login does; systemd-logind ends it otherwise.
	mkdir -p /var/lib/systemd/linger
	touch "/var/lib/systemd/linger/$user"
	systemctl start "user@$uid.service"
	as_user systemctl --user enable --now "$unit"
	wait_for 90 host_runs_service || fail "the unit did not run Dagu"
	echo "the unit of $user runs Dagu"

	: >"$marker"
	as_user systemctl --user restart "$unit"
	wait_for 30 unit_stopped || fail "a host started during a removal"
	wait_for 60 no_service || fail "the service started during a removal"
	rm "$marker"
	as_user systemctl --user start "$unit"
	wait_for 90 host_runs_service || fail "the unit did not run Dagu after the removal marker"
	echo "no host started during a removal"

	host=$(main_pid)
	upgrade
	[ ! -e "$marker" ] || fail "the upgrade left the removal marker"
	[ "$(main_pid)" != "$host" ] || fail "the upgrade did not restart the unit"
	wait_for 90 host_runs_service || fail "the restarted unit did not run Dagu"
	echo "the upgrade restarted host $host as $(main_pid)"

	# A run in the unit's cgroup, which no removal waits for or ends.
	cgroup=/sys/fs/cgroup$(as_user systemctl --user show --property=ControlGroup --value "$unit")
	run=$(as_user sh -c 'sleep 3600 >/dev/null 2>&1 & echo $!')
	echo "$run" >"$cgroup/cgroup.procs"

	# A stopping service waits up to 30 seconds for the start lock of its
	# profile, which the check holds meanwhile. Frozen once its host is gone,
	# the service keeps running.
	service=$(service_of "$(main_pid)")
	hold_start_lock
	remove >"$log" 2>&1 &
	removal=$!
	wait_for 30 unit_stopped || fail "the removal did not stop the unit"
	kill -STOP "$service" || fail "the service stopped before the check froze it"
	if wait "$removal"; then
		cat "$log"
		fail "the removal went on while the service ran"
	fi
	cat "$log"
	grep -qF "service of $user did not stop" "$log" || fail "the removal did not name the user"
	installed || fail "the failed removal removed the package"
	[ ! -e "$marker" ] || fail "the failed removal left the removal marker"
	kill "$holder"
	kill -CONT "$service"
	wait_for 60 no_service || fail "the service did not stop once it continued"
	echo "the removal failed while the service ran"

	as_user systemctl --user start "$unit"
	wait_for 90 host_runs_service || fail "the unit did not run Dagu after the failed removal"
	service=$(service_of "$(main_pid)")
	hold_start_lock
	remove >"$log" 2>&1 &
	removal=$!
	sleep 5
	kill -0 "$removal" 2>/dev/null || fail "the removal did not wait for the service"
	kill "$holder"
	wait "$removal" || {
		cat "$log"
		fail "the removal failed after the service stopped"
	}
	! kill -0 "$service" 2>/dev/null || fail "the service outlived the removal"
	[ ! -e "$folder" ] || fail "the removal left $folder"
	[ ! -e "$marker" ] || fail "the removal left the removal marker"
	kill -0 "$run" || fail "the removal ended a run"
	[ -d "/home/$user/.local/share/dagu-desktop" ] || fail "the removal deleted the data"
	echo "the removal waited for the service and left the run and the data"
}

if [ "${1:-}" = --inside ]; then
	inside "$2"
else
	outside "${1:?usage: check-package.sh <image> <package>}" "${2:?usage: check-package.sh <image> <package>}"
fi
