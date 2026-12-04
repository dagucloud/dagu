#!/usr/bin/env bash
# Starts Dagu and the stand-in, then runs the probe. Spike code only.
set -u
T="$RUNNER_TEMP"
EXE=""
if [ "$RUNNER_OS" = Windows ]; then EXE=".exe"; fi
export DAGU_HOME="$T/dagu-home"
export DAGU_AUTH_MODE=none
"$T/dagu/dagu$EXE" start-all --port 8080 > "$T/dagu.log" 2>&1 &
for _ in $(seq 1 60); do
  curl -sf http://127.0.0.1:8080/api/v1/health > /dev/null && break
  sleep 1
done
curl -sf http://127.0.0.1:8080/api/v1/health
echo
export D4_SOCK="$T/d4.sock"
"$T/standin$EXE" -sock "$D4_SOCK" -upstream http://127.0.0.1:8080 > "$T/standin.log" 2>&1 &
sleep 2
APP="spike/d4/app/target/release/d4-probe$EXE"

# probe <name> <skip list> [launcher...]
probe() {
  local name=$1 skip=$2
  shift 2
  export D4_OUT="$T/d4-$name.json"
  export D4_SKIP="$skip"
  local status=0
  echo "::group::probe $name"
  "$@" "$APP" || status=$?
  echo "::endgroup::"
  echo "probe $name exit: $status"
  if [ -f "$D4_OUT" ]; then
    {
      echo "### $MATRIX_OS $name (exit $status)"
      echo '```json'
      cat "$D4_OUT"
      echo '```'
    } >> "$GITHUB_STEP_SUMMARY"
  fi
  return "$status"
}

if [ "$RUNNER_OS" = Linux ]; then
  export WEBKIT_DISABLE_DMABUF_RENDERER=1
  probe gdb "" xvfb-run -a gdb -q -batch -ex "handle SIGPIPE nostop noprint" -ex run \
    -ex "thread apply all bt 25" --args || true
  probe main "POST blob-1MiB,POST formdata-256KiB,PUT file-256KiB,POST readablestream" xvfb-run -a
else
  probe main ""
fi
