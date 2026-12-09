#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Writes the third-party notices that the bundles of Dagu Desktop carry and
# Settings opens: the licenses of the Rust crates that the app links, of its
# Lucide menu icons, and of the Go modules and standard library of the dagu
# that it ships, as ../cmd builds for this system. A crate or module under a
# license that about.toml or GO_ACCEPTED does not accept fails it, so that
# none ships unnoticed. Runs from desktop/ with cargo-about on PATH;
# tauri.macos.conf.json, tauri.linux.conf.json and packaging/linux/nfpm.yaml
# put the file into the bundles.
set -eu

GO_LICENSES=github.com/google/go-licenses/v2@v2.0.1
# The licenses that the Go modules may use, as go-licenses names them
# (LICENSING.md, Dependencies).
GO_ACCEPTED=Apache-2.0,BSD-2-Clause,BSD-3-Clause,ISC,MIT,MPL-2.0
# Modules that ship no license file. Their repositories license them under
# Apache-2.0.
GO_UNLICENSED="
github.com/alibabacloud-go/alibabacloud-gateway-pop
github.com/alibabacloud-go/darabonba-array
github.com/alibabacloud-go/darabonba-encode-util
github.com/alibabacloud-go/darabonba-map
github.com/alibabacloud-go/darabonba-signature-util
github.com/alibabacloud-go/darabonba-string
github.com/alibabacloud-go/endpoint-util
"

notices=src-tauri/gen/notices/THIRD-PARTY-NOTICES.txt
config=packaging/notices
line=$(printf '%80s' '' | tr ' ' -)
double=$(printf '%80s' '' | tr ' ' =)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

ignored=github.com/dagucloud/dagu/v2
for module in $GO_UNLICENSED; do
	ignored="$ignored,$module"
done

# Runs go-licenses on the packages that dagu links when built without cgo,
# as releases build it. go-licenses tells the standard library by GOROOT.
go_licenses() {
	(cd .. && CGO_ENABLED=0 GOROOT=$(go env GOROOT) go run "$GO_LICENSES" "$@" ./cmd --ignore "$ignored")
}

# Prints the heading of a part.
part() {
	printf '\n%s\n%s\n%s\n' "$double" "$1" "$double"
}

go_licenses check --allowed_licenses "$GO_ACCEPTED"
(cd .. && CGO_ENABLED=0 go list -deps \
	-f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd) >"$tmp/packages"
sort -u "$tmp/packages" >"$tmp/modules"
for module in $GO_UNLICENSED; do
	awk -v module="$module" '$1 == module { print $1, $2 }' "$tmp/modules"
done >"$tmp/unlicensed"

{
	cat <<'EOF'
Third-party notices of Dagu Desktop

Dagu Desktop includes the third-party software below, each under the
license reproduced with it. The source code of each Rust crate and Go
module listed is available from crates.io or proxy.golang.org under its
name and version.
EOF

	part "Rust crates of Dagu Desktop"
	cargo about generate --locked --fail --manifest-path src-tauri/Cargo.toml \
		--config "$config/about.toml" "$config/about.hbs"

	part "Lucide icons (https://lucide.dev) in the menus of Dagu Desktop"
	cat src-tauri/icons/menu/LICENSE

	part "Go modules of dagu"
	go_licenses report --template "desktop/$config/go.tpl"
	# Apache-2.0 asks that a NOTICE file go with the module's copies.
	while read -r path version dir; do
		for notice in "$dir"/NOTICE*; do
			if [ -f "$notice" ]; then
				printf '\n%s\n%s %s, %s\n\n' "$line" "$path" "$version" "${notice##*/}"
				cat "$notice"
			fi
		done
	done <"$tmp/modules"
	if [ -s "$tmp/unlicensed" ]; then
		printf '\n%s\n' "$line"
		cat "$tmp/unlicensed"
		printf '\n%s\n%s\n' "These modules ship no license file. Their repositories license them" \
			"under the Apache License 2.0, whose text appears above."
	fi

	part "Go standard library in dagu"
	cat "$(go env GOROOT)/LICENSE"
} >"$tmp/notices"

mkdir -p "${notices%/*}"
mv "$tmp/notices" "$notices"
