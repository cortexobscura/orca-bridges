#!/bin/sh
# starts a throwaway server, runs the probe or the bridge against it, and removes all of
# it. "lab/live.sh bridge" runs the bridge. other arguments go to the probe, such as:
# lab/live.sh -only tls. both can run at the same time, each in a network of its own.
# SERVER is the server with its version, and only the ones of this list can run.
set -eu
part=probe net=78
[ "${1:-}" != bridge ] || part=bridge net=79
case "${SERVER:=ejabberd-26.04}" in
ejabberd-26.04) digest=68482e33ff11934e73ef2881cf455ccefc1e03b31203f3ab651f4b2b1152b4a8 ;;
ejabberd-26.12) digest=b7186d22578f7fd0590995ffcf79a29cd543eb346c37d5fa6513c0d4edd3a170 ;;
# the names of these two are the ones of a stable branch, and the digest is one build of it.
prosody-13.0) digest=ee36b9fd055b55dda43d06b3c3775a36af6dd13b891ea1380601aa2534bd712d ;;
prosody-0.12) digest=01c1fb2dfeb129e8d20edcea5723f4133bee6e715e9c037f3e9ca2110096e4c9 ;;
*) echo "the lab has no $SERVER, only ejabberd-26.04, ejabberd-26.12, prosody-13.0 and prosody-0.12" >&2 && exit 1 ;;
esac
kind=${SERVER%-*}
case "$kind" in
ejabberd) image=ghcr.io/processone/ejabberd ;;
prosody) image=prosodyim/prosody net=$((net + 2)) ;;
esac
export IMAGE="$image:${SERVER#*-}@sha256:$digest" NET="172.31.$net"
cd "$(dirname "$0")"
LAB=$(mktemp -d "${TMPDIR:-/tmp}/xmpp-lab.XXXXXX")
export LAB
project="xmpp-lab-$kind-$part-$$"
compose() { docker compose --project-name "$project" --file compose.yaml --profile probe --profile "$kind" "$@"; }
end() {
	code=$?
	# the log has no password in it. it says why a server did not start.
	[ "$code" -eq 0 ] || compose logs --no-color --tail 40 "$kind" >&2 || true
	compose down --volumes --timeout 2 >/dev/null 2>&1 || echo "remove the containers of $project yourself" >&2
	rm -rf "$LAB"
}
trap end EXIT
trap 'exit 1' INT TERM

arch=$(docker version --format '{{.Server.Arch}}')
(
	cd ..
	export CGO_ENABLED=0 GOOS=linux GOARCH="$arch"
	if [ "$part" = bridge ]; then
		go build -trimpath -o "$LAB/" ./cmd/kali-xmpp
		go test -c -trimpath -o "$LAB/bridge.test" ./cmd/kali-xmpp
	else
		go build -trimpath -o "$LAB/" ./cmd/xmpp-probe
	fi
)
cp config.json "$LAB/"
# one certificate for all domains but other.test. the probe trusts it, and nothing else.
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 2 -subj /CN=xmpp-probe \
	-addext 'subjectAltName=DNS:chat.test,DNS:sql.test,DNS:bare.test,DNS:open.test,DNS:small.test' -keyout "$LAB/key.pem" -out "$LAB/cert.pem" 2>/dev/null
openssl rand -hex 16 >"$LAB/password"
# the server runs as another user. all of this ends with the script.
chmod 755 "$LAB"
chmod 644 "$LAB/key.pem" "$LAB/cert.pem" "$LAB/password" "$LAB/config.json"

compose up --detach --quiet-pull "$kind"
if [ "$part" = bridge ]; then
	compose run --rm --env KALI_XMPP_LIVE=/lab/config.json --env "KALI_XMPP_LIVE_KIND=$kind" probe /lab/bridge.test -test.v -test.run '^TestLive' -test.parallel 10 -test.timeout 3m
	exit 0
fi
compose run --rm probe /lab/xmpp-probe live -config /lab/config.json "$@"
