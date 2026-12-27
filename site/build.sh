#!/bin/sh
# copies the public files of the page to dist/site. nothing is compiled.
set -eu
cd "$(dirname "$0")/.."
out=dist/site
rm -rf "$out"
mkdir -p "$out"
for file in index.html style.css demo.js icon.svg; do
	cp "site/$file" "$out/"
done
