#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Writes the third-party notices that the bundles of Dagu Desktop carry and
# Settings opens: the GPL that Dagu Desktop and dagu are under, then the
# licenses of the Rust crates and standard library that the app links, of
# its Lucide menu icons, and of the Go modules and standard library of the
# dagu that it ships. A crate or module under a license that about.toml or
# GO_ACCEPTED does not accept fails it, so that none ships unnoticed, and so
# does a dagu that embeds other Go modules than ../cmd builds here, which
# the notices would not describe. Runs from desktop/ with cargo-about on
# PATH; tauri.macos.conf.json, tauri.linux.conf.json and
# packaging/linux/nfpm.yaml put the file into the bundles.
#
#   DAGU_BINARY  the dagu to ship, built for this system
set -eu

: "${DAGU_BINARY:?Set DAGU_BINARY to the dagu executable to ship}"

GO_LICENSES=github.com/google/go-licenses/v2@v2.0.1
# The licenses that the Go modules may use, as go-licenses names them
# (LICENSING.md, Dependencies).
GO_ACCEPTED=Apache-2.0,BSD-0-Clause,BSD-2-Clause,BSD-3-Clause,ISC,LicenseRef-MIT-Lucent,MIT,MPL-2.0
# Modules that ship no license file, at the versions checked: Alibaba Cloud
# publishes their repositories under Apache-2.0. Another version fails until
# it is checked too.
GO_UNLICENSED="
github.com/alibabacloud-go/alibabacloud-gateway-pop v0.0.8
github.com/alibabacloud-go/darabonba-array v0.1.0
github.com/alibabacloud-go/darabonba-encode-util v0.0.2
github.com/alibabacloud-go/darabonba-map v0.0.2
github.com/alibabacloud-go/darabonba-signature-util v0.0.7
github.com/alibabacloud-go/darabonba-string v1.0.2
github.com/alibabacloud-go/endpoint-util v1.1.0
"

notices=src-tauri/gen/notices/THIRD-PARTY-NOTICES.txt
config=packaging/notices
line=$(printf '%80s' '' | tr ' ' -)
double=$(printf '%80s' '' | tr ' ' =)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

printf '%s\n' "$GO_UNLICENSED" | awk NF >"$tmp/checked"
ignored=github.com/dagucloud/dagu/v2$(awk '{ printf ",%s", $1 }' "$tmp/checked")

# Runs go-licenses on the packages that dagu links when built without cgo,
# as releases build it. go-licenses tells the standard library by GOROOT.
go_licenses() {
	(cd .. && CGO_ENABLED=0 GOROOT=$(go env GOROOT) go run "$GO_LICENSES" "$@" ./cmd --ignore "$ignored")
}

# Prints the heading of a part.
part() {
	printf '\n%s\n%s\n%s\n' "$double" "$1" "$double"
}

# Prints the file $2 under the heading $1.
entry() {
	printf '\n%s\n%s\n\n' "$line" "$1"
	cat "$2"
}

go_licenses check --allowed_licenses "$GO_ACCEPTED"
go_licenses report --template "desktop/$config/go.tpl" >"$tmp/libraries"
cut -d ' ' -f 3 "$tmp/libraries" >"$tmp/printed"
(cd .. && CGO_ENABLED=0 go list -deps \
	-f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd) >"$tmp/packages"
sort -u "$tmp/packages" >"$tmp/modules"
go version -m "$DAGU_BINARY" >"$tmp/buildinfo"
awk '$1 == "dep" { print $2, $3 }' "$tmp/buildinfo" | sort >"$tmp/shipped"
cut -d ' ' -f 1,2 "$tmp/modules" | sort >"$tmp/built"
if ! cmp -s "$tmp/built" "$tmp/shipped"; then
	echo "generate.sh: $DAGU_BINARY embeds other Go modules than ../cmd builds:" >&2
	diff "$tmp/built" "$tmp/shipped" >&2 || true
	exit 1
fi
# go-licenses ignores every package whose path starts with an ignored one,
# so each module that it ignored must be one of those checked.
awk '
	NR == FNR { checked[$1 " " $2] = 1; paths[$1] = 1; next }
	{
		for (path in paths) {
			if (index($1, path) != 1) continue
			if (($1 " " $2) in checked) {
				print $1, $2
			} else {
				print "generate.sh: check the license of " $1 " " $2 " for GO_UNLICENSED" >"/dev/stderr"
				failed = 1
			}
		}
	}
	END { exit failed }
' "$tmp/checked" "$tmp/modules" >"$tmp/unlicensed"

{
	cat <<'EOF'
Third-party notices of Dagu Desktop

Dagu Desktop and the dagu that it ships are licensed under the GNU General
Public License, version 3 or later, whose text is the first part below.
They include the third-party software in the other parts, each under the
license reproduced with it. The source code of each Rust crate and Go
module listed is available from crates.io or proxy.golang.org under its
name and version.
EOF

	part "GNU General Public License, version 3"
	cat ../LICENSE

	part "Rust crates of Dagu Desktop"
	cargo about generate --locked --fail --manifest-path src-tauri/Cargo.toml \
		--config "$config/about.toml" "$config/about.hbs"

	part "Rust standard library in Dagu Desktop"
	rust_licenses=$(rustc --print sysroot)/share/doc/rust/licenses
	printf '\n%s\n%s\n%s\n\n' "The standard library of Rust $(rustc --version | cut -d ' ' -f 2) is licensed under the" \
		"Apache License 2.0 below, or the MIT license. Its Unicode tables are under" \
		"the Unicode License v3 after it."
	cat "$rust_licenses/Apache-2.0.txt"
	printf '\n'
	cat "$rust_licenses/Unicode-3.0.txt"

	part "Lucide icons (https://lucide.dev) in the menus of Dagu Desktop"
	cat src-tauri/icons/menu/LICENSE

	part "Go modules of dagu"
	while read -r path version license; do
		entry "$path $version" "$license"
	done <"$tmp/libraries"
	# A module may keep more licenses, copyright notices, and a NOTICE file,
	# which Apache-2.0 asks to pass on, beside the license file that
	# go-licenses read.
	while read -r path version dir; do
		for file in "$dir"/*; do
			case ${file##*/} in
			[Ll][Ii][Cc][Ee][Nn][CcSs][Ee]* | [Cc][Oo][Pp][Yy][Ii][Nn][Gg]* | \
				[Cc][Oo][Pp][Yy][Rr][Ii][Gg][Hh][Tt]* | [Nn][Oo][Tt][Ii][Cc][Ee]*) ;;
			*) continue ;;
			esac
			if [ -f "$file" ] && ! grep -qxF "$file" "$tmp/printed"; then
				entry "$path $version, ${file##*/}" "$file"
			fi
		done
	done <"$tmp/modules"
	if [ -s "$tmp/unlicensed" ]; then
		printf '\n%s\n' "$line"
		cat "$tmp/unlicensed"
		printf '\n%s\n%s\n' "These modules ship no license file. Alibaba Cloud publishes their" \
			"repositories under the Apache License 2.0, whose text appears above."
	fi

	part "Go standard library in dagu"
	cat "$(go env GOROOT)/LICENSE"
} >"$tmp/notices"

mkdir -p "${notices%/*}"
mv "$tmp/notices" "$notices"
