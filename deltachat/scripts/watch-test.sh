#!/usr/bin/env bash
# tests a release of core that is not the pin, and writes "verdict" (green or
# red) and "report" to the folder $2. it changes pin.json, so use a copy of the
# repo that nobody commits from.
#
# it ends with an error, and with no verdict, when the test itself could not
# run: no network, no digest, or a relay that does not work.
set -euo pipefail
cd "$(dirname "$0")/.."
umask 077
version=$1
out=$2
work=$(mktemp -d)
# the accounts, the logs and the binaries go away in any case.
trap 'rm -rf "$work"' EXIT

go build -o "$work/clean" ./cmd/core-watch

# broken ends the script. the text of a log is cleaned before anyone sees it.
broken() {
  echo "$1. this says nothing about the release." >&2
  "$work/clean" clean < "$2" >&2
  exit 1
}

# the pinned core shows that the relay works. it makes two of the three test
# accounts. a copy of them is for a second look, because the new core changes
# the database and the pinned one could not read it after that.
go build -o "$work/pinned" ./cmd/delta-probe
timeout 300 "$work/pinned" control -dir "$work/accounts" > "$work/log" 2>&1 ||
  broken 'the relay does not work with the pinned core' "$work/log"
cp -R "$work/accounts" "$work/again"

# from here on, pin.json in this copy names the new release, so the same digest
# check covers it.
./scripts/pin.sh "$version"
go build -o "$work/new" ./cmd/delta-probe
go test -c -tags core -o "$work/core.test" ./internal/deltachat
core=$("$work/new" fetch -dir "$work")

verdict=green
if CORE=$core timeout 120 "$work/core.test" -test.run '^TestCore' -test.v > "$work/log" 2>&1; then
  echo 'contract and tests without network: ok' > "$work/report"
else
  verdict=red
  { echo 'contract and tests without network: FAILED'; "$work/clean" clean < "$work/log"; } > "$work/report"
fi

live() { timeout 400 "$work/new" live -core "$core" -dir "$work/accounts" > "$work/log" 2>&1; }
if live || { cp "$work/log" "$work/first"; live; }; then
  { echo 'live test: ok'; "$work/clean" clean < "$work/log"; } >> "$work/report"
else
  # two failures. the relay can have gone away since the first look.
  timeout 300 "$work/pinned" control -dir "$work/again" > "$work/control" 2>&1 ||
    broken 'the relay stopped to work' "$work/control"
  verdict=red
  {
    echo 'live test: FAILED two times'
    "$work/clean" clean < "$work/first"
    echo 'second time:'
    "$work/clean" clean < "$work/log"
  } >> "$work/report"
fi

mkdir -p "$out"
cp "$work/report" "$out/report"
echo "$verdict" > "$out/verdict"
