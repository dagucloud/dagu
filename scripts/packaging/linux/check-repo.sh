#!/usr/bin/env bash
# Copyright The Dagu Authors
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Checks the apt and dnf repository that scripts/ci/linux-package-repo.sh
# builds, without publishing it. The dagu and Dagu Desktop packages, built
# as a release builds them but around stub programs, are served as made-up
# releases to its fetch step, and its build step signs the repository with
# a throwaway key. A container of each package manager then installs both
# packages from the repository, as a host that added it does, and upgrades
# Dagu Desktop to the prerelease once the preview component is enabled.
#
#   check-repo.sh
#
# Runs from the repository root, with goreleaser, nfpm, yq, jq, gpg,
# apt-ftparchive, createrepo_c and docker.

set -euo pipefail

readonly STABLE=2.1.0
readonly PREVIEW=2.2.0-rc.1
readonly IMAGES=(ubuntu:22.04 fedora:44)

outside() {
	work=$(mktemp -d)
	trap 'rm -rf "$work"' EXIT
	export GNUPGHOME="$work/gnupg"
	install -d -m 0700 "$GNUPGHOME"
	gpg --batch --passphrase '' --quick-gen-key "Dagu Packages Test <packages@dagu.invalid>" rsa4096 sign never
	gpg --batch --armor --export-secret-keys >"$work/key.asc"
	# Signs each .rpm, as the release does with the repository key.
	export RPM_SIGNING_KEY_FILE="$work/key.asc"

	export RELEASES="$work/releases"
	build_dagu "$RELEASES/v$STABLE"
	build_desktop "$RELEASES/v$STABLE" "$STABLE"
	build_desktop "$RELEASES/v$PREVIEW" "$PREVIEW"
	serve_releases "v$PREVIEW" "v$STABLE"

	PATH="$work/bin:$PATH" GITHUB_REPOSITORY=dagucloud/dagu \
		scripts/ci/linux-package-repo.sh fetch "$work/packages"
	REPO_URL=file:///repo scripts/ci/linux-package-repo.sh build "$work/packages" "$work/repo"

	local image
	for image in "${IMAGES[@]}"; do
		echo "Installing from the repository on $image"
		docker run --rm --volume "$work/repo:/repo:ro" \
			--volume "$(realpath "$0"):/check-repo.sh:ro" "$image" bash /check-repo.sh --inside
	done
}

# Builds the dagu .deb and .rpm with the nfpms block of .goreleaser.yaml, for
# linux/amd64 alone and around a stub program and stub notices, with the
# programs of sandboxes that a release ships.
build_dagu() {
	local out=$1 stub="$work/stub"
	mkdir -p "$stub" "$out"
	sh scripts/packaging/sandbox-programs.sh .local/sandbox linux_amd64
	printf 'module stub\n\ngo 1.21\n' >"$stub/go.mod"
	printf 'package main\n\nfunc main() {}\n' >"$stub/main.go"
	STUB="$stub" DIST="$work/dist" VERSION="$STABLE" yq '
		.builds = [.builds[] | select(.id == "dagu-linux") | .dir = strenv(STUB) | .goarch = ["amd64"]
			| .hooks.post = [{"cmd": "touch {{ dir .Path }}/THIRD-PARTY-NOTICES.txt"}]]
		| .dist = strenv(DIST)
		| .snapshot.version_template = strenv(VERSION)
		| del(.before, .brews, .scoops)' .goreleaser.yaml >"$work/goreleaser.yaml"
	goreleaser release --snapshot --clean --config "$work/goreleaser.yaml"
	cp "$work"/dist/*.deb "$work"/dist/*.rpm "$out"
}

# Builds the Dagu Desktop .deb and .rpm of version $2 as the release does,
# around stub executables and notices.
build_desktop() {
	local out=$1 version=$2 stub="$work/stub.sh"
	printf '#!/bin/sh\n' >"$stub"
	(cd desktop && DAGU_DESKTOP_BINARY="$stub" DAGU_BINARY="$stub" DAGU_DESKTOP_NOTICES="$stub" \
		VERSION="$version" sh packaging/linux/build-packages.sh "$out")
}

# Lists the releases in $RELEASES, given newest first, as the GitHub API
# does, and puts a gh on PATH that serves the list and their packages.
serve_releases() {
	local tag
	for tag in "$@"; do
		find "$RELEASES/$tag" -type f -printf '%f\n' | jq -R . |
			jq -s --arg tag "$tag" \
				'{tag_name: $tag, draft: false, prerelease: ($tag | contains("-")), assets: map({name: .})}'
	done | jq -s . >"$RELEASES/list.json"

	mkdir -p "$work/bin"
	cat >"$work/bin/gh" <<'EOF'
#!/usr/bin/env bash
# gh api --jq EXPR prints the list; gh release download TAG copies its assets.
set -euo pipefail
case "$1" in
api)
	while [ "$1" != --jq ]; do shift; done
	jq -r "$2" "$RELEASES/list.json"
	;;
release)
	tag=$3
	shift 3
	while [ $# -gt 0 ]; do
		case $1 in
		--dir) dir=$2 ;;
		--pattern) find "$RELEASES/$tag" -name "$2" -exec cp -t "${dir:?--dir comes first}" {} + ;;
		esac
		shift 2
	done
	;;
esac
EOF
	chmod +x "$work/bin/gh"
}

fail() {
	echo "FAIL: $*" >&2
	exit 1
}

# Checks that package $1 is installed at version $2, as the package manager
# writes a prerelease.
installed_version() {
	local want got
	want=$(tr - '~' <<<"$2")
	if command -v dpkg-query >/dev/null; then
		got=$(dpkg-query -W -f '${Version}' "$1")
	else
		got=$(rpm -q --qf '%{VERSION}' "$1")
	fi
	[ "$got" = "$want" ] || fail "$1 is $got, not $want"
	echo "$1 $got is installed"
}

# Checks that the dagu package installed the programs of sandboxes, which
# the account of its service runs.
installed_programs() {
	local program
	for program in runsc gvisor-bin/gvisor_sentry gvisor-bin/gvisor-sentry-prewarmer init; do
		su -s /bin/sh -c "test -x /usr/lib/dagu/dagu-sandbox/$program" dagu ||
			fail "the dagu account cannot run /usr/lib/dagu/dagu-sandbox/$program"
	done
	echo "the programs of sandboxes are installed"
}

# Adds the suite $1 with the repository key. apt refuses a suite whose
# signature does not verify with it.
add_suite() {
	echo "deb [signed-by=/etc/apt/keyrings/dagu.asc] file:/repo/apt $1 main" >>/etc/apt/sources.list.d/dagu.list
	apt-get update 2>&1 | tee /tmp/update.log
	if grep -E '^(W|E):' /tmp/update.log; then
		fail "apt-get update reported a problem"
	fi
}

inside_apt() {
	export DEBIAN_FRONTEND=noninteractive
	install -d -m 0755 /etc/apt/keyrings
	cp /repo/gpg.key /etc/apt/keyrings/dagu.asc
	add_suite stable
	# Recommended packages would only add download time.
	apt-get install -y -qq --no-install-recommends dagu dagu-desktop
	installed_version dagu "$STABLE"
	installed_version dagu-desktop "$STABLE"
	installed_programs

	add_suite preview
	apt-get install -y -qq --only-upgrade dagu-desktop
	installed_version dagu-desktop "$PREVIEW"
}

# With gpgcheck and repo_gpgcheck in both repositories of dagu.repo, dnf
# verifies the metadata and each package with the key the file names.
inside_dnf() {
	cp /repo/rpm/dagu.repo /etc/yum.repos.d/dagu.repo
	[ "$(grep -cxE '(repo_)?gpgcheck=1' /etc/yum.repos.d/dagu.repo)" = 4 ] ||
		fail "dagu.repo does not turn on every signature check"
	# Weak dependencies would only add download time.
	dnf install -y --setopt=install_weak_deps=False dagu dagu-desktop
	installed_version dagu "$STABLE"
	installed_version dagu-desktop "$STABLE"
	installed_programs

	dnf upgrade -y -q --enablerepo=dagu-preview dagu-desktop
	installed_version dagu-desktop "$PREVIEW"
}

if [ "${1:-}" = --inside ]; then
	if command -v apt-get >/dev/null; then
		inside_apt
	else
		inside_dnf
	fi
else
	outside
fi
