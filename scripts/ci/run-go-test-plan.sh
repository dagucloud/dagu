#!/usr/bin/env bash
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Runs a plan that go-test-shard.sh printed.
#
#   scripts/ci/run-go-test-plan.sh PLAN COMMAND [ARG]...
#
# Each line of PLAN runs as COMMAND ARG... [-run REGEXP] PACKAGES. The line of
# packages that run whole and the lines of tests split by name run in two
# lanes side by side, so the few long split packages overlap the many short
# ones. When ON_FAILURE is set, bash runs it after each line that fails.
#
# Exits 1 when any line fails.

set -euo pipefail

[[ $# -ge 2 ]] || {
  echo "usage: $0 PLAN COMMAND [ARG]..." >&2
  exit 2
}
plan=$1
shift

run_lane() {
  local status=0 packages run args
  while IFS=$'\t' read -r packages run; do
    args=()
    if [[ -n "${run}" ]]; then
      args=(-run "${run}")
    fi
    # shellcheck disable=SC2086 # packages is a space-separated list.
    if ! "$@" ${args[@]+"${args[@]}"} ${packages}; then
      status=1
      if [[ -n "${ON_FAILURE:-}" ]]; then
        bash -c "${ON_FAILURE}" || true
      fi
    fi
  done
  return "${status}"
}

awk -F'\t' '$2 == ""' "${plan}" | run_lane "$@" &
whole=$!
awk -F'\t' '$2 != ""' "${plan}" | run_lane "$@" &
split=$!

status=0
wait "${whole}" || status=1
wait "${split}" || status=1
exit "${status}"
