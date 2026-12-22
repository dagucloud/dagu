t(){ n=$1; shift; echo "$n => $(timeout 8 "$@" 2>&1 | tail -1)"; }
t "node fetch, listed" node -e 'fetch("https://registry.npmjs.org/left-pad").then(r=>console.log(r.status)).catch(e=>console.log(e.cause?.code||e))' &
t "node fetch, unlisted" node -e 'fetch("https://example.com").then(r=>console.log(r.status)).catch(e=>console.log(e.cause?.code||e))' &
t "plain http, listed :80" curl -sS -o /dev/null -w "%{http_code}\n" http://deb.debian.org/debian/ &
t "same host :443" curl -sS -m 5 -o /dev/null -w "%{http_code}\n" https://deb.debian.org/debian/ &
t "metadata IP" curl -sS -m 5 http://169.254.169.254/ &
t "raw IP" curl -sS -m 5 https://1.1.1.1/ &
t "listed name -> loopback" curl -sS -m 5 http://localtest.me:8080/ &
t "ping" ping -c1 -W2 1.1.1.1 &
wait; command -v mkfs.ext4
