#!/usr/bin/env bash
# runs the proofs against the newest image of tuwunel, and writes "image",
# "verdict" (green or red) and "report" to the folder $1. $2 is another tag than
# latest, for a run by hand.
#
# it ends with an error, and with no verdict, when the test itself could not
# run: no docker, no image, or proofs that fail with the pinned image too.
set -euo pipefail
cd "$(dirname "$0")/.."
umask 077
out=$1
name=ghcr.io/matrix-construct/tuwunel
tag=$name:${2:-latest}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# it makes a text of others safe to show. the watch of delta chat uses it too.
go build -o "$work/clean" ../deltachat/cmd/core-watch
CGO_ENABLED=0 go build -o "$work/probe" ./cmd/matrix-probe

# broken ends the script. the text of a log is cleaned before anyone sees it.
broken() {
  echo "$1. this says nothing about the newest image." >&2
  "$work/clean" clean < "$2" >&2
  exit 1
}

docker pull --quiet "$tag" > "$work/log" 2>&1 || broken 'the image did not come' "$work/log"
# from here on it is one fixed image, also when the tag moves.
docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$tag" > "$work/log" 2>&1 ||
  broken 'docker does not know the image' "$work/log"
image=$(grep -m 1 -E "^$name@sha256:[0-9a-f]{64}\$" "$work/log") || broken 'the image has no digest' "$work/log"

live() { timeout 400 "$work/probe" live "$@" > "$work/log" 2>&1; }

# failures prints what the log has without the proofs that passed. the failed
# proofs come first, because the text has a limit.
failures() {
  {
    grep -a '^FAIL ' "$1" || true
    grep -a -v -e '^ok ' -e '^FAIL ' "$1" || true
  } | "$work/clean" clean
}

verdict=green
if live -image "$image"; then
  failures "$work/log" > "$work/report"
elif cp "$work/log" "$work/first"; live -image "$image"; then
  echo '::warning::the proofs failed one time with the newest image, and passed after that. the report has the failure'
  {
    echo 'first time, failed:'
    failures "$work/first"
    echo 'second time, passed:'
    failures "$work/log"
  } > "$work/report"
else
  cp "$work/log" "$work/second"
  # two failures. the pinned image shows whether the test itself still works.
  live || broken 'the proofs fail with the pinned image too' "$work/log"
  verdict=red
  {
    echo 'first time:'
    failures "$work/first"
    echo 'second time:'
    failures "$work/second"
  } > "$work/report"
fi

mkdir -p "$out"
cp "$work/report" "$out/report"
echo "$image" > "$out/image"
echo "$verdict" > "$out/verdict"
