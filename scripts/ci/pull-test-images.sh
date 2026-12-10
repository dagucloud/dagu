#!/usr/bin/env bash
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Pulls the images the integration tests run, all at once, and tags each
# with the Docker Hub name the tests use, so tests find them locally.
#
#   scripts/ci/pull-test-images.sh start
#   scripts/ci/pull-test-images.sh wait
#
# start pulls in the background and returns at once, so the pulls overlap
# the steps that follow; wait prints their output and fails when any image
# could not be pulled.
#
# Docker Hub rate-limits pulls per account and per runner IP, and the shared
# account runs out under parallel jobs. The images come from Google's Docker
# Hub mirror, which has no pull limit, and Docker Hub stays as the fallback
# for a tag the mirror lacks.

set -euo pipefail

images=(
  "alpine:3"
  "alpine:3.20"
  "alpine:latest"
  "busybox:latest"
  "nginx:alpine"
  "redis:7-alpine"
  "bitnamilegacy/minio:2025.7.23-debian-12-r5"
)

log="${RUNNER_TEMP}/test-images.log"
status="${RUNNER_TEMP}/test-images.status"

pull() {
  for attempt in 1 2 3; do
    if docker pull --quiet "$1"; then
      return 0
    fi
    if [[ "${attempt}" -lt 3 ]]; then
      sleep "$((attempt * 5))"
    fi
  done
  return 1
}

pull_image() {
  local image=$1 repo=$1 mirror
  [[ "${repo}" == */* ]] || repo="library/${repo}"
  mirror="mirror.gcr.io/${repo}"
  if pull "${mirror}"; then
    docker tag "${mirror}" "${image}"
  elif ! pull "${image}"; then
    echo "failed to pull ${image}" >&2
    return 1
  fi
}

pull_all() {
  local pids=() failed=0 pid
  for image in "${images[@]}"; do
    pull_image "${image}" &
    pids+=("$!")
  done
  for pid in "${pids[@]}"; do
    wait "${pid}" || failed=1
  done
  return "${failed}"
}

case "${1:-}" in
  start)
    rm -f "${status}"
    nohup "$0" pull > /dev/null 2>&1 &
    ;;
  pull)
    # Run by start. The status file appears only once every pull has ended.
    code=0
    pull_all > "${log}" 2>&1 || code=1
    echo "${code}" > "${status}.tmp"
    mv "${status}.tmp" "${status}"
    ;;
  wait)
    # The bound only ends a wait for pulls that hang.
    deadline=$((SECONDS + 600))
    until [[ -f "${status}" ]]; do
      if ((SECONDS >= deadline)); then
        echo "image pulls did not finish" >&2
        exit 1
      fi
      sleep 1
    done
    cat "${log}"
    exit "$(cat "${status}")"
    ;;
  *)
    echo "usage: $0 start|wait" >&2
    exit 2
    ;;
esac
