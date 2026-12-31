#!/bin/sh
# Copyright The Dagu Authors
# SPDX-License-Identifier: GPL-3.0-or-later

# Writes the third-party notices that the bundles of Dagu Desktop carry and
# Settings opens: the notices of the dagu that it ships, which open with the
# GPL that Dagu Desktop is under too, then the licenses of the Rust crates
# and standard library that the app links and of its Lucide menu icons. A
# crate under a license that about.toml does not accept fails it. Runs from
# desktop/ with cargo-about on PATH; tauri.macos.conf.json,
# tauri.linux.conf.json, packaging/linux/nfpm.yaml and
# packaging/windows/hooks.nsh put the file into the bundles.
#
#   DAGU_NOTICES  the notices of the dagu to ship (scripts/notices/generate.sh)
set -eu

: "${DAGU_NOTICES:?Set DAGU_NOTICES to the notices of the dagu to ship}"

notices=src-tauri/gen/notices/THIRD-PARTY-NOTICES.txt
config=packaging/notices
double=$(printf '%80s' '' | tr ' ' =)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# Prints the heading of a part.
part() {
	printf '\n%s\n%s\n%s\n' "$double" "$1" "$double"
}

{
	cat <<'EOF'
Third-party notices of Dagu Desktop

Dagu Desktop and the dagu that it ships are licensed under the GNU General
Public License, version 3 or later, whose text is the first part below.
They include the third-party software in the other parts, each under the
license reproduced with it. The source code of each Rust crate, Go module
and npm package listed is available from crates.io, proxy.golang.org or
the npm registry under its name and version.
EOF

	# The parts of the notices of dagu, from the GPL on, without their
	# opening.
	printf '\n'
	awk -v double="$double" '$0 == double { found = 1 } found' "$DAGU_NOTICES"

	part "Rust crates of Dagu Desktop"
	# On Windows, cargo-about can refuse to write to a redirected output.
	cargo about generate --locked --fail --manifest-path src-tauri/Cargo.toml \
		--config "$config/about.toml" --output-file "$tmp/crates" "$config/about.hbs"
	cat "$tmp/crates"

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
} >"$tmp/notices"

mkdir -p "${notices%/*}"
mv "$tmp/notices" "$notices"
