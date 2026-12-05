#!/bin/sh
# Signs the files of a published or draft GitHub release: downloads its assets matching a pattern, writes
# SHA256SUMS over them, signs that with .github/sign-sums.sh (key from $OUTPOST_SIGNING_KEY) and uploads
# SHA256SUMS and SHA256SUMS.sig back. Used by .github/workflows/llama-compat.yml for the llama.cpp compatible
# builds, which controllers check against the same public key as the Outpost releases (release_sign.go).
# Usage: sign-release-assets.sh <release tag> <asset glob>      needs GH_TOKEN and gh
set -eu
tag=$1
pattern=$2
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
gh release download "$tag" --repo "$GITHUB_REPOSITORY" --pattern "$pattern" --dir "$work"
if [ -z "$(ls -A "$work")" ]; then echo "release $tag has no files matching $pattern" >&2; exit 1; fi
(cd "$work" && sha256sum -- * > SHA256SUMS)
cat "$work/SHA256SUMS"
sh "$(dirname "$0")/sign-sums.sh" "$work"
[ -s "$work/SHA256SUMS.sig" ] || { echo "no signature was made (the signing key is not configured)" >&2; exit 1; }
gh release upload "$tag" --repo "$GITHUB_REPOSITORY" --clobber "$work/SHA256SUMS" "$work/SHA256SUMS.sig"
