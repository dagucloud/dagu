#!/bin/bash
# Checks named sandboxes on gVisor with a shared folder.
# Needs BUILD (box, init), GVISOR (runsc), and ROOTFS (an unpacked image that
# this user owns).
T=$(mktemp -d /tmp/gvt.XXXXXX); bad=0; export BOX_HOME=$T/boxes GVISOR_FLAGS="--overlay2=none" SHARE="$T/w $T/v"
mkdir -p "$BOX_HOME" "$T/w" "$T/v"; echo host > "$T/w/a"
b() { timeout 100 "$BUILD/box" run -shared -name dev -image "$ROOTFS" -dir "$T/w" -env PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin -env HOME=/root "$@" 2>>"$T/err"; }
is() { if [ "$2" = "$3" ]; then echo "ok    $1"; else echo "WRONG $1: got '$2', want '$3'"; bad=1; fi; }
start=$(date +%s%N); is "kernel" "$(b -- sh -c 'uname -r')" 4.19.0-gvisor
if [ $bad = 1 ]; then cat "$BOX_HOME/dev/log"; exit 1; fi
echo "      first start $(( ($(date +%s%N)-start)/1000000 )) ms"
is "shared folder" "$(b -- sh -c 'cat a; echo vm > b') $(cat "$T/w/b") $(stat -c %u "$T/w/b")" "host vm $(id -u)"
echo hidden > "$T/secret"
is "a host file" "$(b -- sh -c "cat $T/secret /proc/1/root$T/secret; ls /.dagu" 2>&1 | grep -cE '^hidden|state')" 0
code() { b -- curl -s -m 8 -o /dev/null -w '%{http_code}' "$1"; }
is "network" "$(code https://registry.npmjs.org/) $(code http://169.254.169.254/) $(code http://10.0.0.1/) $(code http://localtest.me:8080/)" "200 000 000 000"
b -- sh -c 'touch /run-a; sleep 2; ls /run-b' > "$T/1" & sleep 1; b -- sh -c 'touch /run-b; ls /run-a' > "$T/2"; wait
is "two steps at once" "$(cat "$T/1" "$T/2" | tr '\n' ' ')" "/run-b /run-a "
b -- sleep 55 & sleep 1; pkill -9 -f 'box run .* sleep 55'; sleep 1; wait 2>/dev/null
is "a step whose owner died" "$(b -- sh -c 'cat /proc/[0-9]*/comm | grep -c "^sleep"')" 0
b -- sh -c '(apt-get update -qq && apt-get install -y -qq cowsay) >/dev/null 2>&1'
for _ in $(seq 60); do pgrep -f "box serve -dir $BOX_HOME" >/dev/null || break; sleep .25; done
is "a package after a stop" "$(b -- ls /usr/games/cowsay)" /usr/games/cowsay
pkill -9 -f "box serve -dir $BOX_HOME"; sleep 1.5
is "processes after a kill" "$(pgrep -f "$BOX_HOME/dev/bundle" | wc -l)" 0
is "a package after a kill" "$(b -- ls /usr/games/cowsay)" /usr/games/cowsay
is "agents" "$(b -- sh -c 'npm i -g --silent --no-fund --no-audit @openai/codex@0.179.0 @anthropic-ai/claude-code@2.1.355 >/dev/null 2>&1; codex --version; claude --version' | tr '\n' ' ')" "codex-cli 0.179.0 2.1.355 (Claude Code) "
exit $bad
