#!/usr/bin/env bash
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Plans one shard of a named Go test suite for CI.
#
#   scripts/ci/go-test-suite.sh SUITE INDEX TOTAL [PATTERN]...
#
#   go           every package except the conformance suite, and on Windows
#                the distributed integration tests
#   conformance  the binary-level specification tests under conformance
#
# PATTERNs limit the suite to the packages they match; the default is ./...
#
# Prints the plan described in go-test-shard.sh and a summary on stderr.

set -euo pipefail

[[ $# -ge 3 ]] || {
  echo "usage: $0 SUITE INDEX TOTAL [PATTERN]..." >&2
  exit 2
}
suite=$1
index=$2
total=$3
shift 3
patterns=("$@")
[[ ${#patterns[@]} -gt 0 ]] || patterns=(./...)

module="$(go list -m)"
case "${suite}" in
  go)
    # The distributed integration tests check coordination that does not
    # depend on the system. On Windows they run one at a time for over ten
    # minutes, while the conformance suite runs distributed workers there.
    skip_windows="${module}/internal/intg/distr"
    [[ "$(go env GOOS)" == "windows" ]] || skip_windows=""
    packages="$(
      go list "${patterns[@]}" | awk -v conformance="${module}/conformance" -v skip="${skip_windows}" '
        $0 != conformance && index($0, conformance "/") != 1 && $0 != skip
      '
    )"
    # Each of these runs for minutes on its own, longer than a whole shard.
    split=(
      --split ./internal/cmd
      --split ./internal/intg/...
      --split ./internal/runtime
      --split ./internal/runtime/builtin/browser
      --split ./internal/runtime/builtin/computer
      --split ./internal/service/frontend/api/v1
    )
    ;;
  conformance)
    packages="$(go list "${patterns[@]}" | awk -v conformance="${module}/conformance" '
      $0 == conformance || index($0, conformance "/") == 1
    ')"
    # Each shard links only the test binaries of its packages, so packages
    # run whole except these, which each run for minutes.
    split=(
      --split ./conformance/spec072_browser
      --split ./conformance/spec079_browser_session
      --split ./conformance/spec085_scheduler_ha
      --split ./conformance/spec100_service_run_history
      --split ./conformance/spec108_peer_transport
    )
    ;;
  *)
    echo "unknown test suite: ${suite}" >&2
    exit 2
    ;;
esac

# The patterns can leave a suite without packages, as a pull request's
# Windows packages often leave out the conformance suite.
if [[ -z "${packages}" ]]; then
  echo "no ${suite} packages match ${patterns[*]}" >&2
  exit 0
fi

# shellcheck disable=SC2086 # packages is a newline-separated list.
plan="$("$(dirname "$0")/go-test-shard.sh" "${split[@]}" "${index}" "${total}" ${packages})"
if [[ -z "${plan}" ]]; then
  echo "shard ${index}/${total} of the ${suite} suite has no tests" >&2
  exit 1
fi
printf '%s\n' "${plan}"
awk -F'\t' '{
  printf "%s tests in %s\n", ($2 == "" || $2 == "." ? "all" : split($2, names, "|")), $1
}' <<<"${plan}" >&2
