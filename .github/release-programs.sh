#!/bin/sh
# Downloads the Linux programs of one stable release into <dir> and checks them: SHA256SUMS against its signature with
# the public key in cmd/outpost/release_sign.go, then the programs against SHA256SUMS.
#   sh .github/release-programs.sh <version> <dir>       (needs gh and OpenSSL 3; called by container.yml)
set -eu
v=$1 dir=$2
mkdir -p "$dir"
for f in outpost-linux-amd64 outpost-linux-arm64 SHA256SUMS SHA256SUMS.sig; do
  id=$(gh api "repos/${GITHUB_REPOSITORY:?}/releases/tags/v$v" --jq ".assets[] | select(.name==\"$f\") | .id")
  [ -n "$id" ] || { echo "release v$v has no $f" >&2; exit 1; }
  gh api -H 'Accept: application/octet-stream' "repos/$GITHUB_REPOSITORY/releases/assets/$id" > "$dir/$f"
done
key=$(sed -n 's/^var releaseSigningKey = "\(.*\)"$/\1/p' cmd/outpost/release_sign.go)
[ -n "$key" ] || { echo "no releaseSigningKey in cmd/outpost/release_sign.go" >&2; exit 1; }
pub=$(mktemp) pem=$(mktemp) sig=$(mktemp)
trap 'rm -f "$pub" "$pem" "$sig"' EXIT
{ printf '\060\052\060\005\006\003\053\145\160\003\041\000'; echo "$key" | base64 -d; } > "$pub"
openssl pkey -pubin -inform DER -in "$pub" -out "$pem"
base64 -d "$dir/SHA256SUMS.sig" > "$sig"
openssl pkeyutl -verify -pubin -inkey "$pem" -rawin -in "$dir/SHA256SUMS" -sigfile "$sig"
cd "$dir"
grep -E ' outpost-linux-(amd64|arm64)$' SHA256SUMS > sums
[ "$(wc -l < sums)" = 2 ] || { echo "SHA256SUMS does not name both Linux programs" >&2; exit 1; }
sha256sum -c sums
