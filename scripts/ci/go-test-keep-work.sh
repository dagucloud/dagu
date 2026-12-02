#!/usr/bin/env bash
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Runs go test -json with -work, so go keeps its build directory, and drops
# the event that reports that directory (WORK=...). gotestsum would
# otherwise list it as an error in its summary.
#
#   scripts/ci/go-test-keep-work.sh -json [GO TEST FLAGS] [PACKAGES]
#
# Exits with go test's status.

set -uo pipefail

go test -work "$@" | { grep --line-buffered -v '"Action":"build-output","Output":"WORK=' || true; }
