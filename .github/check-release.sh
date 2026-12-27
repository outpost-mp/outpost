#!/bin/sh
# Checks one published stable release as someone who downloads it would, and lists what is only on dev:
#   1. SHA256SUMS is signed with the key built into Outpost (release-programs.sh), and the five programs and catalog.json
#      are what it says
#   2. each of the five programs names this version, and the Linux one says so when it is run
#   3. the commits on dev that this release does not have, those that speak of security first. This never fails the
#      check: between two nightly promotions something always waits. It is there to be read
#   sh .github/check-release.sh <version> <empty dir>     (needs gh, OpenSSL 3 and a full clone with tags and origin/dev)
set -eu
v=$1 dir=$2
programs="outpost-linux-amd64 outpost-linux-arm64 outpost-darwin-amd64 outpost-darwin-arm64 outpost-windows-amd64.exe"
sh "$(dirname "$0")/release-programs.sh" "$v" "$dir"
for f in outpost-darwin-amd64 outpost-darwin-arm64 outpost-windows-amd64.exe catalog.json; do
  id=$(gh api "repos/$GITHUB_REPOSITORY/releases/tags/v$v" --jq ".assets[] | select(.name==\"$f\") | .id")
  [ -n "$id" ] || { echo "release v$v has no $f" >&2; exit 1; }
  gh api -H 'Accept: application/octet-stream' "repos/$GITHUB_REPOSITORY/releases/assets/$id" > "$dir/$f"
done
for f in $programs catalog.json; do
  grep -Eq "^[0-9a-f]{64} [ *]$f\$" "$dir/SHA256SUMS" || { echo "SHA256SUMS does not name $f" >&2; exit 1; }
done
(cd "$dir" && sha256sum -c --strict SHA256SUMS)
for f in $programs; do
  got=$(grep -aoE -m1 'OUTPOST_BUILD_INFO\|[^|]{1,40}\|' "$dir/$f" | head -n1 | cut -d'|' -f2)
  [ "$got" = "$v" ] || { echo "$f says it is version '$got', not $v" >&2; exit 1; }
  echo "$f: version $got"
done
chmod +x "$dir/outpost-linux-amd64"
[ "$("$dir/outpost-linux-amd64" version | cut -d' ' -f2)" = "$v" ] || { echo "outpost-linux-amd64 version does not say $v" >&2; exit 1; }

# What the release does not have. Changes to documentation, tests and workflows alone are only counted.
range="v$v..origin/dev"
product="cmd internal transfer web vendor bundled winres container go.mod go.sum *.go build.sh :(exclude)*_test.go"
all=$(git rev-list --count "$range")
set -f
sec=$(git log --format='- %h %s' -i -E --grep='security|vulnerab|harden|CVE-|attack|sandbox' "$range" -- $product)
rest=$(git log --format='- %h %s' "$range" -- $product | { [ -n "$sec" ] && grep -vxF -e "$sec" || cat; } || true)
held=$(git log --reverse --format='%h %s' "$range" -- .github | head -n1)
set +f
{
  echo "## Release v$v"
  echo "Signature, checksums and the version in all five programs are right."
  echo
  echo "### Only on dev: $all commit(s)"
  if [ -n "$sec" ]; then echo; echo "**These speak of security. If one is urgent, run Promote by hand:**"; echo "$sec"; fi
  if [ -n "$rest" ]; then echo; echo "Other product changes:"; echo "$rest"; fi
  if [ -n "$held" ]; then echo; echo "A change under .github/ waits ($held). The nightly promotion stops before it until Promote is run by hand."; fi
} > "$dir/report.md"
cat "$dir/report.md"
[ -z "${GITHUB_STEP_SUMMARY:-}" ] || cat "$dir/report.md" >> "$GITHUB_STEP_SUMMARY"
