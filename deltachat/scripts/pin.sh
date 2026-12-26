#!/usr/bin/env bash
# writes a version of core and the digests of its release files, as github gives
# them, to pin.json. review the change as any other one.
set -euo pipefail
cd "$(dirname "$0")/.."
version=${1:-}
if [[ ! $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo 'use: make pin VERSION=v2.x.y' >&2
  exit 1
fi
new=$(mktemp)
trap 'rm -f "$new"' EXIT
gh api "repos/chatmail/core/releases/tags/$version" | jq --arg version "$version" '
  (.assets | map({(.name): .digest}) | add) as $digests
  | {version: $version, sha256: (
      ["aarch64-linux", "aarch64-macos", "x86_64-linux", "x86_64-macos"]
      | map({(.): ($digests["deltachat-rpc-server-" + .] // ""
          | if test("^sha256:[0-9a-f]{64}$") then ltrimstr("sha256:")
            else error("the release has no digest for a platform") end)})
      | add)}' > "$new"
cat "$new" > internal/deltachat/pin.json
