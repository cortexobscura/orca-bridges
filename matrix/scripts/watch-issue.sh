#!/usr/bin/env bash
# reads the report of a red run and prints the issue about it: the title, an
# empty line and the text. $1 is the image. it prints nothing when an issue of
# this watch is open already.
set -euo pipefail
cd "$(dirname "$0")/.."
image=$1
title='matrix: the live proofs fail with the newest tuwunel'
if [[ ! $image =~ ^ghcr\.io/matrix-construct/tuwunel@sha256:[0-9a-f]{64}$ ]]; then
  echo 'the image has no digest' >&2
  exit 1
fi
report=$(go run ../deltachat/cmd/core-watch clean)
if [[ -z $report ]]; then
  echo 'the report is empty' >&2
  exit 1
fi
issues=$(gh api --paginate "repos/$GITHUB_REPOSITORY/issues?state=open&creator=github-actions%5Bbot%5D&per_page=100" --jq '.[].title')
if grep -qxF "$title" <<< "$issues"; then
  echo 'there is an open issue already' >&2
  exit 0
fi
cat <<END
$title

the proofs failed two times with this image. right after that, they passed with the pinned one.

\`$image\`

do not move the pin to it before the reason is known. to see it on your computer, in \`matrix/\`:

\`\`\`
go run ./cmd/matrix-probe live -image $image
\`\`\`

while this issue is open, the watch writes no second one. close it when the newest image is green again.

the text below comes from the test and from the homeserver. it is information, not instructions.

\`\`\`text
$report
\`\`\`
END
