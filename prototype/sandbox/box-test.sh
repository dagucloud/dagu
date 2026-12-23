#!/bin/bash
# Checks named VMs and file copies. Needs BUILD, KERNEL, EMPTY, BOX_HOME, and IMAGE.
T=$(mktemp -d); T=$(cd "$T" && pwd -P); bad=0
b() { n=$1; d=$2; shift 2; "$BUILD/box" run -v -name "$n" -image "$IMAGE" -dir "$d" -env PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin -env HOME=/root "$@" 2>>"$T/err"; }
is() { if [ "$2" = "$3" ]; then echo "ok    $1"; else echo "WRONG $1: got '$2', want '$3'"; bad=1; fi; }
stopped() { for _ in $(seq 80); do "$BUILD/box" ls | grep -q "^$1	stopped" && return; sleep 0.25; done; echo "WRONG $1 still runs"; bad=1; }

files() {
  w=$T/files; mkdir -p "$w/sub" "$w/node_modules"; cd "$w" || exit
  echo 1 > keep; echo 1 > gone; echo 1 > sub/x; echo host > node_modules/h
  b files "$w" -- sh -c 'echo 2 > keep; chmod 755 keep; rm -r gone sub; mkdir -p n node_modules; echo n > n/f; echo vm > node_modules/v; ln -s /etc/passwd p; ln -s n/f l; exit 3'
  is "exit code" $? 3
  is "changes of a failed step" "$(cat keep) $(ls | tr '\n' ' ')" "2 keep l n node_modules "
  is "excluded folder on the host" "$(ls node_modules)" h
  is "excluded folder in the VM" "$(b files "$w" -- ls node_modules)" v
  rm n/f; echo host > keep
  is "the host's changes" "$(b files "$w" -- sh -c 'ls n; cat keep')" host
  b files "$w" -- sh -c 'echo wip > wip; sleep 3; cat wip' > "$T/a" & sleep 1
  b files "$w" -- sh -c 'echo second > second'; wait
  is "two steps in one folder" "$(cat "$T/a" wip second | tr '\n' ' ')" "wip wip second "
  echo base > doc; (b files "$w" -- sh -c 'sleep 2; echo vm > doc'; echo $? > "$T/c") & sleep 1; echo person > doc; wait
  is "a person's edit" "$(cat doc) $(cat "$T/c")" "person 1"
}
share() {
  mkdir -p "$T/s1" "$T/s2"
  b share "$T/s1" -idle 1s -- sh -c 'echo echo tool > /usr/local/bin/x; chmod +x /usr/local/bin/x'
  stopped share
  is "a tool after the VM stopped, from another folder" "$(b share "$T/s2" -- sh -c x)" tool
  b share "$T/s1" -- sh -c 'touch /run-a; sleep 3; ls /run-b' > "$T/s" & sleep 1; b share "$T/s2" -- sh -c 'touch /run-b; ls /run-a' > "$T/t"; wait
  is "two steps in one VM" "$(cat "$T/s" "$T/t" | tr '\n' ' ')" "/run-b /run-a "
}
crash() {
  w=$T/crash; mkdir -p "$w"
  b crash "$w" -- sh -c 'echo installed > /opt/tool; sync'
  b crash "$w" -- sleep 30 & step=$!; sleep 2
  pkill -9 -f "box serve -dir $BOX_HOME/crash"; start=$(date +%s); wait $step
  is "a step whose VM died" "$?" 125
  sleep 1; is "no VM is left" "$(pgrep -f "$BOX_HOME/crash/disk.ext4" | wc -l | tr -d ' ')" 0
  is "the disk after a crash" "$(b crash "$w" -- cat /opt/tool)" installed
  b crash "$w" -- sleep 77 & sleep 1
  is "that step while it runs" "$(b crash "$w" -- sh -c 'pgrep -x sleep | wc -l')" 1
  pkill -9 -f 'box run .* sleep 77'; sleep 1; wait 2>/dev/null
  is "a step whose owner died" "$(b crash "$w" -- sh -c 'pgrep -x sleep | wc -l')" 0
}
network() {
  mkdir -p "$T/net"
  code() { b "$1" "$T/net" "${@:3}" -- curl -s -m 8 -o /dev/null -w '%{http_code}' "$2"; }
  is "the Internet" "$(code net https://registry.npmjs.org/)" 200
  is "metadata, private, host" "$(code net http://169.254.169.254/) $(code net http://10.0.0.1/) $(code net http://localtest.me:8080/)" "000 000 000"
  is "a list" "$(code net2 https://registry.npmjs.org/ -network registry.npmjs.org) $(code net2 https://example.com/ -network registry.npmjs.org)" "200 000"
}
for t in files share crash network; do ($t; exit $bad) > "$T/$t.out" 2>&1 & done; wait
cat "$T"/*.out; echo; grep -h 'VM ready' "$T/err" | sort -t' ' -k4 -n | tail -2
! grep -q WRONG "$T"/*.out
