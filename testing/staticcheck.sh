#!/bin/sh
# staticcheck over the Go code, as CI runs it (job spec J-8). Run it from anywhere; it needs network access the first
# time, to fetch the pinned tool.
#
# Checks: SA (bugs; SA1019, deprecation notices, left out), S (simplifications) and U1000 (unused code). Unused code
# depends on the platform and build tags, so the code is checked for Linux (with tests), Windows and macOS (without
# tests: some tests use Unix-only calls) and with the e2e and perf tags, and only what is unused in every one of
# them is reported (staticcheck -merge). A deliberate exception takes a `//lint:ignore <check> <reason>` comment.
# Exit status 1 when anything is reported.
set -eu
ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"
VERSION=v0.8.2 # staticcheck 2026.2.2
CHECKS="SA*,-SA1019,S*,U1000"
PKGS="./cmd/... ./internal/... ./transfer/..."
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
GOBIN="$TMP/bin" go install "honnef.co/go/tools/cmd/staticcheck@$VERSION"
SC="$TMP/bin/staticcheck"
# shellcheck disable=SC2086 # PKGS is a list
GOOS=linux "$SC" -checks "$CHECKS" -f binary $PKGS >"$TMP/linux.bin"
for os in windows darwin; do
	# shellcheck disable=SC2086
	GOOS=$os "$SC" -tests=false -checks "$CHECKS" -f binary $PKGS >"$TMP/$os.bin"
done
for tag in e2e perf; do
	"$SC" -tags "$tag" -checks "$CHECKS" -f binary ./cmd/... >"$TMP/$tag.bin"
done
"$SC" -merge "$TMP"/*.bin
