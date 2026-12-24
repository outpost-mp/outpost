#!/bin/sh
# Signs the DRAFT release llama-compat-<tag> that .github/workflows/llama-compat.yml filled, then publishes it as a
# prerelease. It runs in the job `publish` (environment `release`), which checks out only the signing scripts.
# What is signed must be, byte for byte and file for file, what the job `upload` put into the draft: that job passes
# the checksums of its archives along as a job output, which no other run can change. A draft with a changed, added
# or missing archive is refused, so the release key never signs a file this run did not build. The draft is
# addressed by its release id, and every archive has the one name a build of this tag may have.
# Usage: sign-llama-compat.sh <llama.cpp tag> <release id> <base64 of the upload job's checksums>
# Needs GH_TOKEN, gh, GITHUB_REPOSITORY and OUTPOST_SIGNING_KEY.
set -eu
TAG=$1; ID=$2; EXPECT=$3
echo "$TAG" | grep -Eq '^[A-Za-z0-9][A-Za-z0-9._-]{0,40}$' || { echo "bad llama.cpp tag: $TAG" >&2; exit 1; }
echo "$ID" | grep -Eq '^[0-9]+$' || { echo "bad release id: $ID" >&2; exit 1; }
api="repos/$GITHUB_REPOSITORY/releases/$ID"
info=$(gh api "$api" --jq '[.draft, .tag_name] | @tsv')
[ "$info" = "$(printf 'true\tllama-compat-%s' "$TAG")" ] || { echo "release $ID is not the draft of llama-compat-$TAG ($info)" >&2; exit 1; }
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
want="$work/expected"
printf '%s' "$EXPECT" | base64 -d | LC_ALL=C sort > "$want"
[ -s "$want" ] || { echo "no expected checksums were passed along" >&2; exit 1; }
while read -r sum name rest; do
  echo "$sum" | grep -Eq '^[0-9a-f]{64}$' && [ -z "$rest" ] || { echo "odd line in the expected checksums" >&2; exit 1; }
  case $name in */*) echo "odd archive name $name" >&2; exit 1;; "llama-$TAG-bin-"*.tar.gz) ;; *) echo "$name is not an archive of llama.cpp $TAG" >&2; exit 1;; esac
done < "$want"

# fetch <dir>: download every file of the release except the checksums and their signature, by asset id.
fetch() {
  mkdir -p "$1"
  gh api --paginate "$api/assets" --jq '.[] | select(.name!="SHA256SUMS" and .name!="SHA256SUMS.sig") | "\(.id)\t\(.name)"' |
  while IFS="$(printf '\t')" read -r aid name; do
    case $name in */*|.*) echo "odd asset name $name" >&2; exit 1;; esac
    gh api -H 'Accept: application/octet-stream' "repos/$GITHUB_REPOSITORY/releases/assets/$aid" > "$1/$name" || { echo "could not download $name" >&2; exit 1; }
  done
}
# check <dir>: its files must be exactly the expected list.
# On a mismatch the two lists are printed: a forced rebuild of an older release stops here until a file this
# workflow no longer builds is deleted from the draft by hand.
check() {
  (cd "$1" && LC_ALL=C sha256sum -- * | LC_ALL=C sort) > "$work/found"
  cmp -s "$work/found" "$want" && return 0
  echo "the draft's files are not the archives this run built" >&2
  echo "built by this run:" >&2; cat "$want" >&2
  echo "in the release:" >&2; cat "$work/found" >&2
  return 1
}

fetch "$work/files"
check "$work/files" || exit 1
(cd "$work/files" && sha256sum -- * > "$work/SHA256SUMS")
cat "$work/SHA256SUMS"
sh "$(dirname "$0")/sign-sums.sh" "$work"
[ -s "$work/SHA256SUMS.sig" ] || { echo "no signature was made (the signing key is not configured)" >&2; exit 1; }
# A forced rebuild, or a re-run after a failed upload: remove the earlier checksums and signature first.
gh api --paginate "$api/assets" --jq '.[]|select(.name=="SHA256SUMS" or .name=="SHA256SUMS.sig")|.id' | while read -r old; do
  gh api --method DELETE "repos/$GITHUB_REPOSITORY/releases/assets/$old"
done
for f in SHA256SUMS SHA256SUMS.sig; do
  gh api --method POST -H 'Content-Type: application/octet-stream' "https://uploads.github.com/repos/$GITHUB_REPOSITORY/releases/$ID/assets?name=$f" --input "$work/$f" >/dev/null
done
# tag_name is sent again: without it GitHub can publish a draft under a tag of its own making.
gh api --method PATCH "$api" -F draft=false -F prerelease=true -f make_latest=false -f tag_name="llama-compat-$TAG" >/dev/null
# A change after the check above is caught here, loudly, and the release goes back to a draft (controllers refuse
# such a build anyway).
unpublish() { gh api --method PATCH "$api" -F draft=true -f tag_name="llama-compat-$TAG" >/dev/null || true; echo "$1; the release was made a draft again" >&2; exit 1; }
info=$(gh api "$api" --jq '[.draft, .tag_name] | @tsv')
[ "$info" = "$(printf 'false\tllama-compat-%s' "$TAG")" ] || unpublish "after publishing, release $ID is not llama-compat-$TAG ($info)"
fetch "$work/after"
check "$work/after" || unpublish "the release changed while it was published"
echo "Published llama-compat-$TAG"
