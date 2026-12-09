#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Writes the third-party notices that every distribution of dagu carries:
# the GPL that dagu is under, then the licenses of what the executable
# holds. Those are its Go modules and standard library, PDFium, which
# go-pdfium embeds as WebAssembly, the Zig standard library in its
# keepalive programs, and the npm packages that its web UI is built from.
# A Go module or npm package under a license that GO_ACCEPTED or
# UI_ACCEPTED does not accept fails it, so that none ships unnoticed, and
# so does a dagu that embeds other Go modules than ./cmd builds here, which
# the notices would not describe. The web UI part needs the dependencies of
# the UI installed, so it is written first, apart:
#
#   generate.sh ui <ui> <part>                 the web UI part, once pnpm
#                                              installed the UI in <ui>
#   generate.sh dagu <dagu> <part> <notices>   the notices of the dagu
#                                              executable <dagu>
#
# Runs with go, pnpm and jq on PATH. .goreleaser.yaml, the Dockerfiles and
# desktop/packaging/notices/generate.sh take the notices.
set -eu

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
# The go-pdfium whose WebAssembly licenses/pdfium describes: PDFium
# chromium/8165, built with Emscripten 6.0.13. The files are licenses/ of
# pdfium-wasm.tgz in
# https://github.com/bblanchon/pdfium-binaries/releases/tag/chromium%2F8165,
# plus brotli.txt, which that misses, from the brotli revision in PDFium's
# DEPS, and emscripten.txt and musl.txt from that Emscripten, whose C
# library the module links. freetype.txt is converted from Latin-1 to UTF-8,
# the encoding of the notices. Another version fails until they are checked
# for it.
PDFIUM_CHECKED="github.com/klippa-app/go-pdfium v1.21.5"
# The licenses that the npm packages may use, as SPDX names them
# (LICENSING.md, Dependencies). An expression passes when one of its
# alternatives holds accepted licenses alone.
UI_ACCEPTED=0BSD,Apache-2.0,BSD-2-Clause,BSD-3-Clause,CC0-1.0,ISC,MIT,MPL-2.0,OFL-1.1,Python-2.0,Unlicense
# Packages whose package.json declares no license, at the versions checked,
# with the license of their license file. Another version fails until it is
# checked too.
UI_UNDECLARED="
khroma 2.1.0 MIT
"
# The build tools whose own code the webpack build puts into the bundle: the
# webpack runtime, the runtimes of the CSS loaders, the helpers of esbuild,
# the base styles of Tailwind and the worker setup of Monaco.
UI_BUILD="css-loader esbuild monaco-editor-webpack-plugin style-loader tailwindcss webpack"

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
line=$(printf '%80s' '' | tr ' ' -)
double=$(printf '%80s' '' | tr ' ' =)
tab=$(printf '\t')
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

usage() {
	sed -n 's/^#   //p' "$0" >&2
	exit 2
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

# Tells a license, copyright or notice file by its name.
is_notice() {
	case $1 in
	*.go | *.js | *.cjs | *.mjs) return 1 ;;
	[Ll][Ii][Cc][Ee][Nn][CcSs][Ee]* | [Cc][Oo][Pp][Yy][Ii][Nn][Gg]* | \
		[Cc][Oo][Pp][Yy][Rr][Ii][Gg][Hh][Tt]* | *[Nn][Oo][Tt][Ii][Cc][Ee]*) return 0 ;;
	esac
	return 1
}

# Prints the build setting $1 of the executable that buildinfo describes.
setting() {
	awk -v key="$1=" '$1 == "build" && index($2, key) == 1 { print substr($2, length(key) + 1) }' "$tmp/buildinfo"
}

# Runs go-licenses on the packages of ./cmd for the system of the executable.
# It tells the standard library by GOROOT.
go_licenses() {
	(cd "$root" && GOOS=$goos GOARCH=$goarch CGO_ENABLED=$cgo GOROOT=$(go env GOROOT) \
		"$tmp/go-licenses" "$@" ./cmd --ignore "$ignored")
}

# Writes what pnpm lists of the packages of the UI in $1 with option $2 to
# $3. pnpm reports its errors there too.
list_licenses() {
	if ! (cd "$1" && pnpm licenses list "$2" --json) >"$3"; then
		cat "$3" >&2
		exit 1
	fi
}

# Writes the web UI part to $2 from the UI in $1.
write_ui() {
	list_licenses "$1" --prod "$tmp/prod.json"
	list_licenses "$1" --dev "$tmp/dev.json"
	# One line per package: name, version, license and directory.
	jq -n -r --slurpfile prod "$tmp/prod.json" --slurpfile dev "$tmp/dev.json" --arg build "$UI_BUILD" '
		($build | split(" ")) as $names
		| ($prod[0][][], ($dev[0][][] | select(.name | IN($names[]))))
		| . as $p | range(.versions | length)
		| [$p.name, $p.versions[.], $p.license, $p.paths[.]] | @tsv' >"$tmp/rows"
	sort -u -t "$tab" -k 1,2 "$tmp/rows" >"$tmp/listed"
	# pnpm lists the packages of the lockfile even where none is installed.
	cut -f 4 "$tmp/listed" | while read -r dir; do
		if [ ! -d "$dir" ]; then
			echo "generate.sh: $dir is missing; install the UI first" >&2
			exit 1
		fi
	done
	printf '%s\n' "$UI_UNDECLARED" | awk NF >"$tmp/undeclared"
	awk -F "$tab" -v accepted="$UI_ACCEPTED" '
		function passes(expression, alternatives, terms, n, m, i, j, all) {
			sub(/^\(/, "", expression)
			sub(/\)$/, "", expression)
			if (expression ~ /[()]/) return 0
			n = split(expression, alternatives, / OR /)
			for (i = 1; i <= n; i++) {
				m = split(alternatives[i], terms, / AND /)
				all = 1
				for (j = 1; j <= m; j++) if (!(terms[j] in ok)) all = 0
				if (all) return 1
			}
			return 0
		}
		BEGIN { n = split(accepted, names, ","); for (i = 1; i <= n; i++) ok[names[i]] = 1 }
		FILENAME == ARGV[1] { split($0, f, " "); undeclared[f[1] " " f[2]] = f[3]; next }
		{
			license = (($1 " " $2) in undeclared) ? undeclared[$1 " " $2] : $3
			if (!passes(license)) {
				print "generate.sh: " $1 " " $2 " is under " license ", which UI_ACCEPTED does not accept" >"/dev/stderr"
				failed = 1
			}
			print $1 FS $2 FS license FS $4
		}
		END { exit failed }
	' "$tmp/undeclared" "$tmp/listed" >"$tmp/packages"

	{
		part "npm packages of the web UI of dagu"
		printf '\n%s\n%s\n%s\n%s\n\n' "The web UI of dagu holds code of these npm packages, its production" \
			"dependencies and the build tools whose code the bundle carries, under the" \
			"licenses named. The license, copyright and notice files that they ship" \
			"follow the list, and the license of PrismJS, whose theme it adapts, last."
		awk -F "$tab" '{ print $1, $2, $3 }' "$tmp/packages"
		while IFS=$tab read -r name version _ dir; do
			for file in "$dir"/*; do
				if [ -f "$file" ] && is_notice "${file##*/}"; then
					entry "$name $version, ${file##*/}" "$file"
				fi
			done
		done <"$tmp/packages"
		# The LICENSE of PrismJS 1.29.0
		# (https://github.com/PrismJS/prism/blob/v1.29.0/LICENSE), whose
		# prism-tomorrow theme ui/src/styles/prism.css adapts.
		entry "PrismJS 1.29.0, LICENSE" "$here/licenses/prismjs.txt"
	} >"$tmp/part"
	mv "$tmp/part" "$2"
}

# Writes the notices of the dagu executable $1, with the web UI part $2,
# to $3.
write_dagu() {
	go version -m "$1" >"$tmp/buildinfo"
	goos=$(setting GOOS) goarch=$(setting GOARCH) cgo=$(setting CGO_ENABLED)
	GOBIN=$tmp go install "$GO_LICENSES"
	printf '%s\n' "$GO_UNLICENSED" | awk NF >"$tmp/checked"
	ignored=github.com/dagucloud/dagu/v2$(awk '{ printf ",%s", $1 }' "$tmp/checked")

	go_licenses check --allowed_licenses "$GO_ACCEPTED"
	go_licenses report --template "$here/go.tpl" >"$tmp/libraries"
	cut -d ' ' -f 3 "$tmp/libraries" >"$tmp/printed"
	(cd "$root" && GOOS=$goos GOARCH=$goarch CGO_ENABLED=$cgo go list -deps \
		-f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd) >"$tmp/packages"
	sort -u "$tmp/packages" >"$tmp/modules"
	awk '$1 == "dep" { print $2, $3 }' "$tmp/buildinfo" | sort >"$tmp/shipped"
	cut -d ' ' -f 1,2 "$tmp/modules" | sort >"$tmp/built"
	if ! cmp -s "$tmp/built" "$tmp/shipped"; then
		echo "generate.sh: $1 embeds other Go modules than ./cmd builds:" >&2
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
	if ! grep -qxF "$PDFIUM_CHECKED" "$tmp/built"; then
		echo "generate.sh: check licenses/pdfium for the go-pdfium of $1 and set PDFIUM_CHECKED" >&2
		exit 1
	fi

	{
		cat <<'EOF'
Third-party notices of dagu

dagu is licensed under the GNU General Public License, version 3 or later,
whose text is the first part below. It includes the third-party software in
the other parts, each under the license reproduced with it. The source code
of each Go module and npm package listed is available from proxy.golang.org
and the npm registry under its name and version.
EOF

		part "GNU General Public License, version 3"
		cat "$root/LICENSE"

		part "Go modules of dagu"
		while read -r path version license; do
			entry "$path $version" "$license"
		done <"$tmp/libraries"
		# A module may keep more licenses, copyright notices, and a NOTICE file,
		# which Apache-2.0 asks to pass on, beside the license file that
		# go-licenses read.
		while read -r path version dir; do
			for file in "$dir"/*; do
				if [ -f "$file" ] && is_notice "${file##*/}" && ! grep -qxF "$file" "$tmp/printed"; then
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

		part "PDFium in dagu"
		printf '\n%s\n%s\n%s\n' "go-pdfium embeds PDFium as WebAssembly, with the third-party code that" \
			"PDFium compiles in and the C library of Emscripten, which built it. They" \
			"are under the licenses below."
		for file in "$here"/licenses/pdfium/*.txt; do
			name=${file##*/}
			entry "${name%.txt}" "$file"
		done

		part "Zig standard library in dagu"
		printf '\n%s\n%s\n\n' "The keepalive programs that dagu runs in Docker containers are built with" \
			"Zig and hold parts of its standard library, under this license."
		# The LICENSE of Zig 0.14 (https://github.com/ziglang/zig/blob/0.14.1/LICENSE),
		# which built internal/runtime/builtin/docker/assets.
		cat "$here/licenses/zig.txt"

		cat "$2"
	} >"$tmp/notices"
	mv "$tmp/notices" "$3"
}

case ${1-} in
ui)
	[ $# -eq 3 ] || usage
	write_ui "$2" "$3"
	;;
dagu)
	[ $# -eq 4 ] || usage
	write_dagu "$2" "$3" "$4"
	;;
*) usage ;;
esac
