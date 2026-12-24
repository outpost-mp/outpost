#!/bin/sh
# Signs the DRAFT release v<version> that the build job of .github/workflows/build.yml made, then publishes it.
# This runs in its own job (`sign`, environment `release`) which checks out only the signing scripts and runs no
# Go, no build or tests, so nothing built from the commit's code ever runs next to the signing key.
# The draft is addressed by its release id, and what is signed must match, byte for byte, the checksums the build
# job passed along as a job output (no other run can change those), so a draft whose files were swapped after the
# build is refused. The zip is not in the signed SHA256SUMS (controllers never use it) but is compared the same way.
# Usage: sign-outpost-release.sh <version> <release id> <base64 of the build's SHA256SUMS> <SHA-256 of the zip>
# Needs GH_TOKEN, gh, GITHUB_REPOSITORY, GITHUB_SHA and OUTPOST_SIGNING_KEY.
set -eu
V=$1; ID=$2; EXPECT=$3; ZIPSUM=$4
echo "$V" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$' || { echo "bad version: $V" >&2; exit 1; }
echo "$ID" | grep -Eq '^[0-9]+$' || { echo "bad release id: $ID" >&2; exit 1; }
echo "$ZIPSUM" | grep -Eq '^[0-9a-f]{64}$' || { echo "bad zip checksum: $ZIPSUM" >&2; exit 1; }
api="repos/$GITHUB_REPOSITORY/releases/$ID"
info=$(gh api "$api" --jq '[.draft, .tag_name, .target_commitish] | @tsv')
[ "$info" = "$(printf 'true\tv%s\t%s' "$V" "$GITHUB_SHA")" ] || { echo "release $ID is not the draft of v$V for $GITHUB_SHA ($info)" >&2; exit 1; }
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
want="$work/expected"
printf '%s' "$EXPECT" | base64 -d | LC_ALL=C sort > "$want"
[ -s "$want" ] || { echo "no expected checksums were passed along" >&2; exit 1; }

# fetch <dir>: download the release's binaries and catalog.json (not the zip, not any SUMS file) by asset id.
fetch() {
  mkdir -p "$1"
  gh api --paginate "$api/assets" --jq '.[] | select((.name|startswith("outpost-") and (endswith(".zip")|not)) or .name=="catalog.json") | "\(.id)\t\(.name)"' |
  while IFS="$(printf '\t')" read -r aid name; do
    case $name in */*|.*) echo "odd asset name $name" >&2; exit 1;; esac
    gh api -H 'Accept: application/octet-stream' "repos/$GITHUB_REPOSITORY/releases/assets/$aid" > "$1/$name"
  done
}
# check <dir>: its files must be exactly the expected list.
check() { (cd "$1" && LC_ALL=C sha256sum -- * | LC_ALL=C sort) | cmp -s - "$want" || { echo "the draft's files do not match the checksums of the build job" >&2; exit 1; }; }

# checkzip: the release holds one zip, the one the build job made.
checkzip() {
  zid=$(gh api --paginate "$api/assets" --jq '.[] | select(.name|endswith(".zip")) | "\(.id) \(.name)"')
  case $zid in *" outpost-$V.zip") ;; *) echo "expected only outpost-$V.zip, found: $zid" >&2; exit 1;; esac
  [ "$(echo "$zid" | wc -l)" = 1 ] || { echo "more than one zip in the release" >&2; exit 1; }
  gh api -H 'Accept: application/octet-stream' "repos/$GITHUB_REPOSITORY/releases/assets/${zid%% *}" > "$work/zip"
  [ "$(sha256sum < "$work/zip" | cut -c1-64)" = "$ZIPSUM" ] || { echo "the release's zip does not match the build job's" >&2; exit 1; }
}

fetch "$work/files"
check "$work/files"
checkzip
(cd "$work/files" && sha256sum -- * > "$work/SHA256SUMS")
cat "$work/SHA256SUMS"
sh "$(dirname "$0")/sign-sums.sh" "$work"
[ -s "$work/SHA256SUMS.sig" ] || { echo "no signature was made (the signing key is not configured)" >&2; exit 1; }
# A re-run after a failed upload: remove the copies the earlier try left, or the upload is refused as a duplicate.
gh api --paginate "$api/assets" --jq '.[]|select(.name=="SHA256SUMS" or .name=="SHA256SUMS.sig")|.id' | while read -r old; do
  gh api --method DELETE "repos/$GITHUB_REPOSITORY/releases/assets/$old"
done
for f in SHA256SUMS SHA256SUMS.sig; do
  gh api --method POST -H 'Content-Type: application/octet-stream' "https://uploads.github.com/repos/$GITHUB_REPOSITORY/releases/$ID/assets?name=$f" --input "$work/$f" >/dev/null
done
gh api --method PATCH "$api" -F draft=false -f make_latest=true >/dev/null
# A swap after the check above would be caught here, loudly (controllers refuse such a release anyway).
fetch "$work/after"
check "$work/after"
checkzip
echo "Published v$V"
