#!/bin/sh
# runs in the container of gotosocial: makes the accounts, then starts the server.
# an account can be made only after the server ran one time, and with no server running.
set -eu
cd /gotosocial
GTS_PORT=8081 GTS_TLS_CERTIFICATE_CHAIN= GTS_TLS_CERTIFICATE_KEY= ./gotosocial server start >/tmp/first.log 2>&1 &
first=$!
until wget -q -O /dev/null http://127.0.0.1:8081/readyz; do
	kill -0 "$first" || { cat /tmp/first.log; exit 1; }
	sleep 0.3
done 2>/dev/null
kill "$first"
wait "$first" || true
for name in $ACCOUNTS; do
	./gotosocial admin account create --username "$name" --email "$name@example.org" --password "$(cat /lab/password)"
done
exec ./gotosocial server start
