#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Adds to the third-party notices (packaging/notices/generate.sh) the
# libraries that a first bundle copied from this system into the AppImage
# whose AppDir is given: the copyright files of the Debian packages that
# hold them, and the common licenses those files cite. A library that no
# package holds, or a package without a copyright file, fails it. Runs from
# desktop/; the next bundle carries the notices.
#
#   appimage-notices.sh <AppDir>
set -eu

appdir=${1:?usage: appimage-notices.sh <AppDir>}
notices=src-tauri/gen/notices/THIRD-PARTY-NOTICES.txt
line=$(printf '%80s' '' | tr ' ' -)
double=$(printf '%80s' '' | tr ' ' =)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# The ELF files under usr/lib came from the system; the caches that the gtk
# plugin writes there are data.
find "$appdir/usr/lib" -type f | sort | while read -r file; do
	if [ "$(head -c 4 "$file" | od -An -tx1 | tr -d ' \n')" = 7f454c46 ]; then
		printf '%s\n' "${file#"$appdir"/}"
	fi
done >"$tmp/libraries"

# One query finds the packages that hold a file of each name. A name that
# none holds is missing from its output.
sed 's|.*/|*/|' "$tmp/libraries" | sort -u | xargs dpkg -S >"$tmp/owners" 2>/dev/null || true
awk -F ': /' '!/^diversion/ {
	name = $2
	sub(/.*\//, "", name)
	n = split($1, packages, /, /)
	for (i = 1; i <= n; i++) {
		sub(/:.*/, "", packages[i])
		print name, packages[i]
	}
}' "$tmp/owners" | sort -u >"$tmp/held"
awk '
	NR == FNR { held[$1] = ($1 in held) ? held[$1] ", " $2 : $2; next }
	{
		name = $0
		sub(/.*\//, "", name)
		if (name in held) {
			print $0 " (" held[name] ")"
		} else {
			print "appimage-notices.sh: no package holds " $0 >"/dev/stderr"
			failed = 1
		}
	}
	END { exit failed }
' "$tmp/held" "$tmp/libraries" >"$tmp/listing"
cut -d ' ' -f 2 "$tmp/held" | sort -u >"$tmp/packages"

: >"$tmp/cited"
while read -r package; do
	copyright=/usr/share/doc/$package/copyright
	if [ ! -f "$copyright" ]; then
		echo "appimage-notices.sh: $package has no copyright file" >&2
		exit 1
	fi
	grep -o '/usr/share/common-licenses/[A-Za-z0-9._+-]*' "$copyright" | sed 's/\.*$//' >>"$tmp/cited"
done <"$tmp/packages"
sort -u "$tmp/cited" -o "$tmp/cited"

{
	printf '\n%s\n%s\n%s\n' "$double" "Libraries in the AppImage of Dagu Desktop" "$double"
	printf '\n%s\n%s\n%s\n\n' "The AppImage carries these libraries of the system that built it, under" \
		"the licenses in the copyright files of their Debian packages and in the" \
		"common licenses that those files cite, all below."
	cat "$tmp/listing"
	while read -r package; do
		printf '\n%s\n%s\n\n' "$line" "/usr/share/doc/$package/copyright"
		cat "/usr/share/doc/$package/copyright"
	done <"$tmp/packages"
	while read -r license; do
		if [ -f "$license" ]; then
			printf '\n%s\n%s\n\n' "$line" "$license"
			cat "$license"
		fi
	done <"$tmp/cited"
} >>"$notices"
