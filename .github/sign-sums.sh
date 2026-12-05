#!/bin/sh
# Signs <dir>/SHA256SUMS with the Ed25519 key in $OUTPOST_SIGNING_KEY (PEM, a
# repository secret) and writes <dir>/SHA256SUMS.sig (base64). Called by
# .github/workflows/build.yml; the controller checks the signature with the
# public key in cmd/outpost/release_sign.go.
#
# One-time setup, on any machine with OpenSSL 3:
#   openssl genpkey -algorithm ed25519 -out outpost-signing.pem
#   sh .github/sign-sums.sh --public outpost-signing.pem     # prints the public key
# Save the file's contents as the repository secret OUTPOST_SIGNING_KEY, put
# the printed public key into releaseSigningKey, and keep the file somewhere
# safe and offline.
set -eu

pubkey() { openssl pkey -in "$1" -pubout -outform DER | tail -c 32 | base64 -w0; }

if [ "${1:-}" = "--public" ]; then
  pubkey "$2"; echo
  exit 0
fi

dir=$1
built_in=$(sed -n 's/^var releaseSigningKey = "\(.*\)"$/\1/p' cmd/outpost/release_sign.go)

if [ -z "${OUTPOST_SIGNING_KEY:-}" ]; then
  if [ -n "$built_in" ]; then
    echo "This version expects signed releases, but the OUTPOST_SIGNING_KEY secret is not set." >&2
    exit 1
  fi
  echo "No signing key configured; this release is not signed."
  exit 0
fi

umask 077
key=$(mktemp)
trap 'rm -f "$key" "$key.pub" "$key.sig"' EXIT
printf '%s\n' "$OUTPOST_SIGNING_KEY" > "$key"

pub=$(pubkey "$key")
if [ -z "$built_in" ]; then
  echo "Signing, but controllers do not check yet. To turn the check on, set"
  echo "  var releaseSigningKey = \"$pub\""
  echo "in cmd/outpost/release_sign.go."
elif [ "$pub" != "$built_in" ]; then
  echo "The OUTPOST_SIGNING_KEY secret does not belong to the public key built into this version." >&2
  exit 1
fi

openssl pkeyutl -sign -inkey "$key" -rawin -in "$dir/SHA256SUMS" -out "$key.sig"
openssl pkey -in "$key" -pubout -out "$key.pub"
openssl pkeyutl -verify -pubin -inkey "$key.pub" -rawin -in "$dir/SHA256SUMS" -sigfile "$key.sig" >/dev/null
base64 -w0 "$key.sig" > "$dir/SHA256SUMS.sig"
echo "Signed $dir/SHA256SUMS"
