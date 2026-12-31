#!/bin/sh
# starts two throwaway gotosocial servers, runs the probe against them, and removes all of
# it. arguments go to the probe, such as: lab/live.sh -only names
set -eu
cd "$(dirname "$0")"
LAB=$(mktemp -d "${TMPDIR:-/tmp}/fedi-lab.XXXXXX")
export LAB
project="fedi-lab-$$"
compose() { docker compose --project-name "$project" --file compose.yaml --profile probe "$@"; }
end() {
	compose down --volumes --timeout 2 >/dev/null 2>&1 || echo "remove the containers of $project yourself" >&2
	rm -rf "$LAB"
}
trap end EXIT
trap 'exit 1' INT TERM

arch=$(docker version --format '{{.Server.Arch}}')
(cd .. && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -o "$LAB/fedi-probe" ./cmd/fedi-probe)
cp config.json "$LAB/"
# one certificate for both names. the servers and the probe trust it, and check it.
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 2 -subj /CN=fedi-probe \
	-addext 'subjectAltName=DNS:one.test,DNS:two.test' -keyout "$LAB/key.pem" -out "$LAB/cert.pem" 2>/dev/null
openssl rand -hex 16 >"$LAB/password"
# the servers run as another user. all of this ends with the script.
chmod 755 "$LAB" "$LAB/fedi-probe"
chmod 644 "$LAB/key.pem" "$LAB/cert.pem" "$LAB/password" "$LAB/config.json"

compose up --detach --quiet-pull one two
compose run --rm probe /lab/fedi-probe live -config /lab/config.json "$@"
