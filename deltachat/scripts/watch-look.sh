#!/usr/bin/env bash
# prints the version of core that core-watch must test, or nothing. $1 names a
# version for a run by hand. without it, it is the latest release, when that is
# newer than the pin. a version that has an issue already is not tested again.
set -euo pipefail
cd "$(dirname "$0")/.."
version=${1:-}
if [[ -z $version ]]; then
  version=$(gh api repos/chatmail/core/releases/latest --jq .tag_name)
  pin=$(jq -r .version internal/deltachat/pin.json)
  newest=$(printf '%s\n%s\n' "$pin" "$version" | sort -V | tail -n 1)
  if [[ $newest == "$pin" ]]; then
    echo "the pin $pin is the latest release" >&2
    exit 0
  fi
fi
if [[ ! $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo 'the name of the release is not a version' >&2
  exit 1
fi
issues=$(gh api --paginate "repos/$GITHUB_REPOSITORY/issues?state=all&creator=github-actions%5Bbot%5D&per_page=100" --jq '.[].title')
if grep -qF "core $version: " <<< "$issues"; then
  echo "there is an issue for $version already" >&2
  exit 0
fi
echo "$version"
