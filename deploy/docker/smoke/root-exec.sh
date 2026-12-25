#!/usr/bin/env bash
# Copyright The Dagu Authors
# SPDX-License-Identifier: GPL-3.0-or-later

# Checks which user a dagu command that root runs with docker exec ends up as.

set -euo pipefail

image="${DAGU_IMAGE:-dagu-ci:dev}"
name="dagu-root-exec-smoke-$$"
# The entrypoint hands a new volume at this path to PUID.
home=/data
dag=$home/dags/smoke.yaml

cleanup() {
  status=$?
  if [ "$status" -ne 0 ]; then
    timeout 10 docker logs "$name" 2>&1 | tail -50 || true
  fi
  timeout 20 docker rm -fv "$name" >/dev/null 2>&1 || true
  exit "$status"
}
trap cleanup EXIT

# start runs the service with the given docker run options and waits for it.
start() {
  timeout 20 docker rm -fv "$name" >/dev/null 2>&1 || true
  timeout 20 docker run -d --name "$name" -v "$home" -e "DAGU_HOME=$home" \
    -e DAGU_AUTH_MODE=none -e DAGU_SKIP_EXAMPLES=true \
    -e DAGU_COORDINATOR_ENABLED=false "$@" >/dev/null
  for ((attempt = 0; attempt < 30; attempt++)); do
    if docker exec "$name" curl -fsS http://localhost:8080/api/v1/health >/dev/null 2>&1; then
      return
    fi
    sleep 1
  done
  echo "Dagu did not start" >&2
  return 1
}

# write_dag writes a DAG whose step records its UID, GID, groups, and HOME.
write_dag() {
  docker exec -i --user "$1" "$name" sh -c "mkdir -p ${dag%/*} && cat > $dag" <<'YAML'
steps:
  - name: identity
    command: sh -c 'echo "$(id -u):$(id -g):$(id -G):$HOME" > /tmp/$DAG_RUN_ID'
YAML
}

# not_owned_by lists the state that the UID does not own.
not_owned_by() {
  docker exec "$name" find "$home" -mindepth 1 ! -user "$1"
}

expect() {
  if [ "$2" != "$3" ]; then
    echo "$1: expected '$3', got '$2'" >&2
    return 1
  fi
}

# run_identity runs the DAG as the given run and prints what its step recorded.
run_identity() {
  local run_id=$1
  shift
  docker exec "$@" "$name" dagu start --run-id "$run_id" "$dag" >/dev/null || return
  docker exec "$name" cat "/tmp/$run_id"
}

echo "Service as PUID: root commands join it"
start -e PUID=1234 -e PGID=2345 "$image"
write_dag 1234:2345
notice=$(docker exec "$name" dagu enqueue "$dag" 2>&1 >/dev/null | grep -c "^Running as UID 1234,")
expect "notices of the switch" "$notice" "1"
identity=$(run_identity joined)
expect "step of dagu start" "$identity" "1234:2345:2345:/home/dagu"
others=$(not_owned_by 1234)
expect "state of another user" "$others" ""
docker exec --user 1234:2345 "$name" dagu enqueue "$dag"

echo "PUID=0 for one command: it stays root"
identity=$(run_identity root -e PUID=0)
expect "UID of a step of dagu start" "${identity%%:*}" "0"

# The chart keeps state right in the volume, which stays owned by root and is
# writable through fsGroup. The DAG directories of namespaces then need a folder
# apart from the state in it.
echo "Volume writable through fsGroup: root commands join the service"
start -e PUID=1234 -e PGID=2345 -e "DAGU_DATA_DIR=$home" \
  -e "DAGU_NAMESPACES_DIR=$home/dag-namespaces" "$image"
docker exec "$name" sh -c "chown 0:2345 $home && chmod 2775 $home"
write_dag 1234:2345
docker exec "$name" dagu enqueue "$dag"
others=$(not_owned_by 1234)
expect "state of another user" "$others" ""
docker exec --user 1234:2345 "$name" dagu enqueue "$dag"

echo "Service as root: root commands stay root"
start --entrypoint /usr/local/bin/tini "$image" -g -- dagu start-all
write_dag 0:0
docker exec "$name" dagu enqueue "$dag"
others=$(not_owned_by 0)
expect "state of another user" "$others" ""
