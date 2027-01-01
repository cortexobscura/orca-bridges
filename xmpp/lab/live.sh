#!/bin/sh
# starts a throwaway ejabberd, runs the probe or the bridge against it, and removes all of
# it. "lab/live.sh bridge" runs the bridge. other arguments go to the probe, such as:
# lab/live.sh -only tls. both can run at the same time, each in a network of its own.
# EJABBERD is the version of the server, and only the ones of this list can run.
set -eu
part=probe NET=172.31.78
[ "${1:-}" != bridge ] || part=bridge NET=172.31.79
export NET
case "${EJABBERD:=26.04}" in
26.04) digest=sha256:68482e33ff11934e73ef2881cf455ccefc1e03b31203f3ab651f4b2b1152b4a8 ;;
26.12) digest=sha256:b7186d22578f7fd0590995ffcf79a29cd543eb346c37d5fa6513c0d4edd3a170 ;;
*) echo "the lab has no ejabberd $EJABBERD, only 26.04 and 26.12" >&2 && exit 1 ;;
esac
export IMAGE="ghcr.io/processone/ejabberd:$EJABBERD@$digest"
cd "$(dirname "$0")"
LAB=$(mktemp -d "${TMPDIR:-/tmp}/xmpp-lab.XXXXXX")
export LAB
project="xmpp-lab-$part-$$"
compose() { docker compose --project-name "$project" --file compose.yaml --profile probe "$@"; }
end() {
	code=$?
	# the log has no password in it. it says why a server did not start.
	[ "$code" -eq 0 ] || compose logs --no-color --tail 40 ejabberd >&2 || true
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
# one certificate for four of the five domains. the probe trusts it, and nothing else.
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 2 -subj /CN=xmpp-probe \
	-addext 'subjectAltName=DNS:chat.test,DNS:sql.test,DNS:bare.test,DNS:open.test' -keyout "$LAB/key.pem" -out "$LAB/cert.pem" 2>/dev/null
openssl rand -hex 16 >"$LAB/password"
# the server runs as another user. all of this ends with the script.
chmod 755 "$LAB"
chmod 644 "$LAB/key.pem" "$LAB/cert.pem" "$LAB/password" "$LAB/config.json"

compose up --detach --quiet-pull ejabberd
if [ "$part" = bridge ]; then
	compose run --rm --env KALI_XMPP_LIVE=/lab/config.json probe /lab/bridge.test -test.v -test.run '^TestLive' -test.parallel 10 -test.timeout 3m
	exit 0
fi
compose run --rm probe /lab/xmpp-probe live -config /lab/config.json "$@"
