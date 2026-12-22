#!/usr/bin/env bash
# Copyright The Dagu Authors
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Runs a plan that go-test-shard.sh printed.
#
#   scripts/ci/run-go-test-plan.sh PLAN COMMAND [ARG]...
#
# Each line of PLAN runs as COMMAND ARG... [-run REGEXP] PACKAGES. The line of
# packages that run whole and the lines of tests split by name run in two
# lanes side by side, so the few long split packages overlap the many short
# ones. When ON_FAILURE is set, bash runs it after each line that fails. When
# TIMING_DIR is set, each line has gotestsum write its timing events to a file
# of its own there. When TRACE_TEST_PLAN is 1, each line prints what it runs
# as it starts and its exit status and duration as it ends, so a log cut off by
# a timeout shows the lines still running.
#
# Exits 1 when any line fails.

set -euo pipefail

[[ $# -ge 2 ]] || {
  echo "usage: $0 PLAN COMMAND [ARG]..." >&2
  exit 2
}
plan=$1
shift

trace() {
  if [[ "${TRACE_TEST_PLAN:-}" == 1 ]]; then
    printf '%s\n' "$*"
  fi
}

run_lane() {
  local lane=$1 line=0 status=0 packages run args started code
  shift
  while IFS=$'\t' read -r packages run; do
    line=$((line + 1))
    if [[ -n "${TIMING_DIR:-}" ]]; then
      export GOTESTSUM_JSONFILE_TIMING_EVENTS="${TIMING_DIR}/${lane}-${line}.json"
    fi
    args=()
    if [[ -n "${run}" ]]; then
      args=(-run "${run}")
    fi
    trace "Starting ${lane} plan line ${line}: ${run:+-run ${run} }${packages}"
    started=${SECONDS}
    code=0
    # shellcheck disable=SC2086 # packages is a space-separated list.
    "$@" ${args[@]+"${args[@]}"} ${packages} || code=$?
    trace "Finished ${lane} plan line ${line} with status ${code} after $((SECONDS - started))s"
    if ((code != 0)); then
      status=1
      if [[ -n "${ON_FAILURE:-}" ]]; then
        bash -c "${ON_FAILURE}" || true
      fi
    fi
  done
  return "${status}"
}

awk -F'\t' '$2 == ""' "${plan}" | run_lane whole "$@" &
whole=$!
awk -F'\t' '$2 != ""' "${plan}" | run_lane split "$@" &
split=$!

status=0
wait "${whole}" || status=1
wait "${split}" || status=1
exit "${status}"
