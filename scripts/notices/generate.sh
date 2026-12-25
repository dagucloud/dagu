#!/bin/sh
# Copyright The Dagu Authors
# SPDX-License-Identifier: GPL-3.0-or-later

# Writes the third-party notices that every distribution of dagu carries:
# the GPL that dagu is under, then the licenses of what the executable
# holds. Those are its Go modules and standard library, PDFium, which
# go-pdfium embeds as WebAssembly, the Zig standard library in its
# keepalive programs, and the npm packages that its web UI is built from.
# A Go module or npm package under a license that GO_ACCEPTED or
# UI_ACCEPTED does not accept fails it, as does a package that ships no
# license text and is not checked, so that none ships unnoticed, and so
# does a dagu that embeds other Go modules than ./cmd builds here, which
# the notices would not describe. The web UI part needs the dependencies of
# the UI installed, so it is written first, apart:
#
#   generate.sh ui <ui> <part>                 the web UI part, once pnpm
#                                              installed the UI in <ui>
#   generate.sh dagu <dagu> <part> <notices>   the notices of the dagu
#                                              executable <dagu>
#   generate.sh sandbox-linux <dir> <notices>  the notices of the programs
#                                              of sandboxes on Linux in <dir>
#   generate.sh sandbox-vm <init> <notices>    the notices of the programs
#                                              of the VM of sandboxes on a
#                                              Mac, whose RAM disk holds <init>
#
# The programs of sandboxes are gVisor, the guest kernel of the VM, and
# mke2fs with the GNU C library, each with the license texts that
# licenses/gvisor and licenses/vm hold for the version checked, and init,
# which is built from this module. Runs with go, pnpm and jq on PATH.
# .goreleaser.yaml, the Dockerfiles, desktop/packaging/notices/generate.sh
# and scripts/packaging/sandbox-programs.sh take the notices.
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
# Packages that ship no license file, at the versions checked, with the
# repository, ref and path of the license file that covers them there,
# vendored as licenses/npm/<repository name>.txt. Another version fails
# until it is checked too.
UI_VENDORED="
@headlessui/vue 1.7.23 tailwindlabs/headlessui @headlessui/vue@v1.7.23 LICENSE
@radix-ui/number 1.1.1 radix-ui/primitives 46235ece7893 LICENSE
@radix-ui/react-compose-refs 1.1.2 radix-ui/primitives 46235ece7893 LICENSE
@radix-ui/react-context 1.1.2 radix-ui/primitives 46235ece7893 LICENSE
@radix-ui/react-direction 1.1.1 radix-ui/primitives 46235ece7893 LICENSE
@radix-ui/react-id 1.1.1 radix-ui/primitives 46235ece7893 LICENSE
@radix-ui/react-use-callback-ref 1.1.1 radix-ui/primitives 46235ece7893 LICENSE
@radix-ui/react-use-escape-keydown 1.1.1 radix-ui/primitives 46235ece7893 LICENSE
@radix-ui/react-use-layout-effect 1.1.1 radix-ui/primitives 46235ece7893 LICENSE
@radix-ui/react-use-previous 1.1.1 radix-ui/primitives 46235ece7893 LICENSE
@radix-ui/react-use-rect 1.1.1 radix-ui/primitives 46235ece7893 LICENSE
@radix-ui/react-use-size 1.1.1 radix-ui/primitives 46235ece7893 LICENSE
@radix-ui/rect 1.1.1 radix-ui/primitives 46235ece7893 LICENSE
@redocly/openapi-core 1.34.3 Redocly/redocly-cli @redocly/openapi-core@1.34.3 LICENSE.md
@rjsf/core 6.5.1 rjsf-team/react-jsonschema-form v6.5.1 LICENSE.md
@rjsf/shadcn 6.5.1 rjsf-team/react-jsonschema-form v6.5.1 LICENSE.md
@rjsf/utils 6.5.1 rjsf-team/react-jsonschema-form v6.5.1 LICENSE.md
@rjsf/validator-ajv8 6.5.1 rjsf-team/react-jsonschema-form v6.5.1 LICENSE.md
@scalar/openapi-types 0.2.3 scalar/scalar 4c2e2c98303d LICENSE
@scalar/postman-to-openapi 0.2.17 scalar/scalar 8c0bc8b98f01 LICENSE
@vue/devtools-api 6.6.4 vuejs/devtools-v6 v6.6.4 LICENSE
change-case 5.4.4 blakeembrey/change-case change-case@5.4.4 LICENSE
react-arborist 3.5.0 jameskerr/react-arborist v3.5.0 LICENSE
victory-vendor 37.3.6 FormidableLabs/victory v37.3.6 LICENSE.txt
"
# Packages that ship no license file and whose repositories held none at the
# versions checked; the notices name the licenses that they declare. Another
# version fails until it is checked too.
UI_UNLICENSED="
@replit/codemirror-css-color-picker 6.3.0
highlightjs-vue 1.0.0
packrup 0.1.2
react-remove-scroll-bar 2.3.8
ts-deepmerge 7.0.3
uri-js-replace 1.0.1
zhead 2.2.4
"
# The build tools whose own code the webpack build puts into the bundle: the
# webpack runtime, the runtimes of the CSS loaders, the helpers of esbuild,
# the base styles of Tailwind and the worker setup of Monaco.
UI_BUILD="css-loader esbuild monaco-editor-webpack-plugin style-loader tailwindcss webpack"
# The gVisor release whose LICENSE licenses/gvisor holds, from
# https://github.com/google/gvisor/blob/release-20261223.0/LICENSE, and the
# Go modules that its runsc and gvisor_sentry embed, whose licenses were
# checked. Another release, or other modules, fail until they are checked.
GVISOR_CHECKED=20261223.0
GVISOR_MODULES="
github.com/cenkalti/backoff v2.2.1+incompatible
github.com/coreos/go-systemd/v22 v22.6.0
github.com/creack/pty v1.1.24
github.com/godbus/dbus/v5 v5.1.0
github.com/gofrs/flock v0.8.0
github.com/google/btree v1.1.2
github.com/google/subcommands v1.0.2-0.20190508160503-636abe8753b8
github.com/moby/sys/capability v0.4.0
github.com/mohae/deepcopy v0.0.0-20170308212314-bb9b5e7adda9
github.com/opencontainers/runtime-spec v1.2.1
github.com/vishvananda/netlink v1.3.1-0.20250303224720-0e7078ed04c8
github.com/vishvananda/netns v0.0.5
golang.org/x/exp v0.0.0-20250711185948-6ae5c78190dc
golang.org/x/mod v0.43.0
golang.org/x/sync v0.25.0
golang.org/x/sys v0.50.0
golang.org/x/time v0.15.0
google.golang.org/protobuf v1.36.11
"
# The SHA-256 digest of internal/sandbox/vm/kernel/SHA256SUMS whose parts
# licenses/vm describes: Linux 6.18.71, e2fsprogs 1.47.4, and the GNU C
# library 2.41 of Debian that mke2fs links statically. The files are
# COPYING, LICENSES/preferred/GPL-2.0 and LICENSES/exceptions/Linux-syscall-note
# of Linux, NOTICE and lib/uuid/COPYING of e2fsprogs, the copyright in the
# headers of the sources of its lib/uuid, the license in the header of its
# lib/et/com_err.c, and COPYING.LIB and LICENSES of the C
# library, from the sources in source-<this digest>.tar of the sandbox-vm
# release. Another kernel or mke2fs fails until they are checked for it.
VM_CHECKED=6337f0a6c67ee3eb451e8d446d9678934aee95312dab17e6691274ac61f970be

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

# Tells whether the directory $1 holds a license, copyright or notice file.
has_notice() {
	for file in "$1"/*; do
		if [ -f "$file" ] && is_notice "${file##*/}"; then
			return 0
		fi
	done
	return 1
}

# Prints the build setting $1 of the executable that buildinfo describes.
setting() {
	awk -v key="$1=" '$1 == "build" && index($2, key) == 1 { print substr($2, length(key) + 1) }' "$tmp/buildinfo"
}

# Runs go-licenses on the packages of $pkg for the system of the executable.
# It tells the standard library by GOROOT.
go_licenses() {
	(cd "$root" && GOOS=$goos GOARCH=$goarch CGO_ENABLED=$cgo GOROOT=$(go env GOROOT) \
		"$tmp/go-licenses" "$@" "$pkg" --ignore "$ignored")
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
	# A package that ships no license file must be checked in UI_VENDORED or
	# UI_UNLICENSED.
	while IFS=$tab read -r name version license dir; do
		has_notice "$dir" || printf '%s %s %s\n' "$name" "$version" "$license"
	done <"$tmp/packages" >"$tmp/bare"
	printf '%s\n' "$UI_VENDORED" | awk NF >"$tmp/vendored"
	printf '%s\n' "$UI_UNLICENSED" | awk NF >"$tmp/unlicensed"
	awk '
		FILENAME != ARGV[3] { textless[$1 " " $2] = (FILENAME == ARGV[2]); next }
		!(($1 " " $2) in textless) {
			print "generate.sh: " $1 " " $2 " ships no license file; check its repository for UI_VENDORED" >"/dev/stderr"
			failed = 1
		}
		textless[$1 " " $2] { print }
		END { exit failed }
	' "$tmp/vendored" "$tmp/unlicensed" "$tmp/bare" >"$tmp/textless"

	{
		part "npm packages of the web UI of dagu"
		printf '\n%s\n%s\n%s\n%s\n%s\n\n' "The web UI of dagu holds code of these npm packages, its production" \
			"dependencies and the build tools whose code the bundle carries, under the" \
			"licenses named. The license, copyright and notice files that they ship, or" \
			"those of their repositories where a package ships none, follow the list," \
			"and the license of PrismJS, whose theme the web UI adapts, comes last."
		awk -F "$tab" '{ print $1, $2, $3 }' "$tmp/packages"
		while IFS=$tab read -r name version _ dir; do
			shipped=
			for file in "$dir"/*; do
				if [ -f "$file" ] && is_notice "${file##*/}"; then
					entry "$name $version, ${file##*/}" "$file"
					shipped=1
				fi
			done
			[ -n "$shipped" ] && continue
			awk -v name="$name" -v version="$version" '$1 == name && $2 == version { print $3, $4, $5 }' \
				"$tmp/vendored" | while read -r repo ref path; do
				entry "$name $version, $path of $repo at $ref" "$here/licenses/npm/${repo##*/}.txt"
			done
		done <"$tmp/packages"
		if [ -s "$tmp/textless" ]; then
			printf '\n%s\n' "$line"
			cat "$tmp/textless"
			printf '\n%s\n%s\n' "These packages ship no license file, and their repositories held none at" \
				"these versions. They are under the licenses named, as they declare."
		fi
		# The LICENSE of PrismJS 1.29.0
		# (https://github.com/PrismJS/prism/blob/v1.29.0/LICENSE), whose
		# prism-tomorrow theme ui/src/styles/prism.css adapts.
		entry "PrismJS 1.29.0, LICENSE" "$here/licenses/prismjs.txt"
	} >"$tmp/part"
	mv "$tmp/part" "$2"
}

# Reads the Go modules of the executable $1, built from the packages $2 of
# this module, and checks their licenses: go-licenses reports their license
# files in $tmp/libraries, and $tmp/modules and $tmp/unlicensed list them.
read_modules() {
	pkg=$2
	go version -m "$1" >"$tmp/buildinfo"
	goos=$(setting GOOS) goarch=$(setting GOARCH) cgo=$(setting CGO_ENABLED)
	GOBIN=$tmp go install "$GO_LICENSES"
	printf '%s\n' "$GO_UNLICENSED" | awk NF >"$tmp/checked"
	ignored=github.com/dagucloud/dagu/v2$(awk '{ printf ",%s", $1 }' "$tmp/checked")

	go_licenses check --allowed_licenses "$GO_ACCEPTED"
	go_licenses report --template "$here/go.tpl" >"$tmp/libraries"
	cut -d ' ' -f 3 "$tmp/libraries" >"$tmp/printed"
	(cd "$root" && GOOS=$goos GOARCH=$goarch CGO_ENABLED=$cgo go list -deps \
		-f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' "$pkg") >"$tmp/packages"
	sort -u "$tmp/packages" >"$tmp/modules"
	awk '$1 == "dep" { print $2, $3 }' "$tmp/buildinfo" | sort >"$tmp/shipped"
	cut -d ' ' -f 1,2 "$tmp/modules" | sort >"$tmp/built"
	if ! cmp -s "$tmp/built" "$tmp/shipped"; then
		echo "generate.sh: $1 embeds other Go modules than $pkg builds:" >&2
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
}

# Prints the part $1 of the Go modules that read_modules read.
print_modules() {
	part "$1"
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
}

# Writes the notices of the dagu executable $1, with the web UI part $2,
# to $3.
write_dagu() {
	read_modules "$1" ./cmd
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

		print_modules "Go modules of dagu"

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

# Prints the header of the notices of the programs of sandboxes, and then
# the text on stdin.
sandbox_header() {
	cat <<'EOF'
Third-party notices of the programs of Dagu sandboxes

These programs run the sandboxed steps of dagu, which runs only those of its
own release. init is part of dagu, under the GNU General Public License,
version 3 or later, whose text the third-party notices of dagu hold. The
other programs, and the parts of init that are not dagu, are under the
licenses in the parts below.
EOF
	cat
}

# Prints the part of the Go modules of gVisor that $tmp/gvisor lists: the
# license and notice files of each, which it downloads. It fails for a
# module that it cannot download or that has no such file.
print_gvisor_modules() {
	part "Go modules of gVisor"
	while read -r path version; do
		if ! info=$(cd "$root" && go mod download -json "$path@$version"); then
			printf 'generate.sh: download %s@%s for its license:\n%s\n' "$path" "$version" "$info" >&2
			exit 1
		fi
		dir=$(printf '%s\n' "$info" | sed -n 's/^[[:space:]]*"Dir": "\(.*\)",$/\1/p')
		if [ -z "$dir" ] || ! has_notice "$dir"; then
			echo "generate.sh: $path $version of gVisor has no license file; check its license" >&2
			exit 1
		fi
		for file in "$dir"/*; do
			if [ -f "$file" ] && is_notice "${file##*/}"; then
				entry "$path $version, ${file##*/}" "$file"
			fi
		done
	done <"$tmp/gvisor"
}

# Writes the notices of the programs of sandboxes on Linux in $1 to $2:
# gVisor, and init.
write_sandbox_linux() {
	if ! grep -qxF "const Version = \"$GVISOR_CHECKED\"" "$root/internal/sandbox/gvisor/programs.go"; then
		echo "generate.sh: check licenses/gvisor and GVISOR_MODULES for the gVisor that internal/sandbox/gvisor pins, and set GVISOR_CHECKED" >&2
		exit 1
	fi
	for exe in "$1/runsc" "$1/gvisor-bin/gvisor_sentry"; do
		go version -m "$exe" | awk '$1 == "dep" { print $2, $3 }'
	done | sort -u >"$tmp/gvisor"
	printf '%s\n' "$GVISOR_MODULES" | awk NF | sort >"$tmp/gvisor-checked"
	if ! cmp -s "$tmp/gvisor-checked" "$tmp/gvisor"; then
		echo "generate.sh: gVisor embeds other Go modules than GVISOR_MODULES; check their licenses:" >&2
		diff "$tmp/gvisor-checked" "$tmp/gvisor" >&2 || true
		exit 1
	fi
	read_modules "$1/init" ./internal/sandbox/init
	{
		sandbox_header <<EOF

runsc and the programs in gvisor-bin are the release $GVISOR_CHECKED of gVisor,
whose source code is at
https://github.com/google/gvisor/tree/release-$GVISOR_CHECKED. The source
code of each Go module listed is available from proxy.golang.org under its
name and version.
EOF
		part "gVisor"
		cat "$here/licenses/gvisor/LICENSE.txt"

		print_gvisor_modules

		print_modules "Go modules of init"

		part "Go standard library in gVisor and init"
		cat "$(go env GOROOT)/LICENSE"
	} >"$tmp/notices"
	mv "$tmp/notices" "$2"
}

# Writes the notices of the programs of the VM of sandboxes on a Mac to $2:
# the helper, which is part of dagu, the guest kernel, and the RAM disk with
# init $1 and mke2fs.
write_sandbox_vm() {
	if ! (cd "$root/internal/sandbox/vm/kernel" && echo "$VM_CHECKED  SHA256SUMS" | shasum -a 256 -c -s); then
		echo "generate.sh: check licenses/vm for the kernel and mke2fs that internal/sandbox/vm/kernel/SHA256SUMS names, and set VM_CHECKED" >&2
		exit 1
	fi
	read_modules "$1" ./internal/sandbox/init
	{
		sandbox_header <<EOF

dagu-sandbox-vm, the helper that runs the VM, is part of dagu too. vm-kernel
is Linux 6.18.71, and vm-initrd holds init and mke2fs of e2fsprogs 1.47.4,
which links the GNU C library 2.41 of Debian statically. The source code of
Linux, e2fsprogs and the C library, with the files that built vm-kernel and
mke2fs, is in dagu-sandbox-vm-source.tar beside each release of dagu that
ships them, and in source-$VM_CHECKED.tar of
https://github.com/dagucloud/dagu/releases/tag/sandbox-vm. The source code
of each Go module listed is available from proxy.golang.org under its name
and version.
EOF
		part "Linux, in vm-kernel"
		entry "COPYING" "$here/licenses/vm/linux-COPYING.txt"
		entry "LICENSES/preferred/GPL-2.0" "$here/licenses/vm/linux-GPL-2.0.txt"
		entry "LICENSES/exceptions/Linux-syscall-note" "$here/licenses/vm/linux-Linux-syscall-note.txt"

		part "e2fsprogs, in vm-initrd"
		entry "NOTICE" "$here/licenses/vm/e2fsprogs-NOTICE.txt"
		entry "lib/uuid, the copyright in the headers of its sources" "$here/licenses/vm/e2fsprogs-libuuid-copyright.txt"
		entry "lib/uuid/COPYING" "$here/licenses/vm/e2fsprogs-libuuid-COPYING.txt"
		entry "lib/et/com_err.c, its license" "$here/licenses/vm/e2fsprogs-libcom_err.txt"

		part "GNU C library, in mke2fs"
		entry "COPYING.LIB" "$here/licenses/vm/glibc-COPYING.LIB.txt"
		entry "LICENSES" "$here/licenses/vm/glibc-LICENSES.txt"

		print_modules "Go modules of init"

		part "Go standard library in init"
		cat "$(go env GOROOT)/LICENSE"
	} >"$tmp/notices"
	mv "$tmp/notices" "$2"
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
sandbox-linux)
	[ $# -eq 3 ] || usage
	write_sandbox_linux "$2" "$3"
	;;
sandbox-vm)
	[ $# -eq 3 ] || usage
	write_sandbox_vm "$2" "$3"
	;;
*) usage ;;
esac
