#!/bin/sh
# Signs the DRAFT release v<version> that the build job of .github/workflows/build.yml made, then publishes it.
# This runs in its own job (`sign`, environment `release`) which checks out only the signing scripts and runs no
# Go, no build.sh and no tests, so nothing built from the commit's code ever runs next to the signing key.
# SHA256SUMS is made here, over exactly the binaries and catalog.json this job downloaded, never taken from the
# build job. Usage: sign-outpost-release.sh <version>      needs GH_TOKEN, gh and OUTPOST_SIGNING_KEY
set -eu
V=$1
echo "$V" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$' || { echo "bad version: $V" >&2; exit 1; }
tag="v$V"
[ "$(gh release view "$tag" --repo "$GITHUB_REPOSITORY" --json isDraft -q .isDraft)" = true ] || { echo "$tag is not a draft; refusing to sign it" >&2; exit 1; }
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
gh release download "$tag" --repo "$GITHUB_REPOSITORY" --pattern 'outpost-*' --pattern catalog.json --dir "$work"
rm -f "$work"/*.zip "$work"/SHA256SUMS "$work"/SHA256SUMS.sig
n=$(ls "$work" | grep -c '^outpost-')
[ "$n" -ge 5 ] && [ -s "$work/catalog.json" ] || { echo "draft $tag is missing files ($n binaries)" >&2; exit 1; }
(cd "$work" && sha256sum -- * > SHA256SUMS)
cat "$work/SHA256SUMS"
sh "$(dirname "$0")/sign-sums.sh" "$work"
[ -s "$work/SHA256SUMS.sig" ] || { echo "no signature was made (the signing key is not configured)" >&2; exit 1; }
gh release upload "$tag" --repo "$GITHUB_REPOSITORY" --clobber "$work/SHA256SUMS" "$work/SHA256SUMS.sig"
gh release edit "$tag" --repo "$GITHUB_REPOSITORY" --draft=false --latest
