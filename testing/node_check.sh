#!/bin/sh
# The checks an Outpost task can run on a Linux node: CI's "fast" job, less what a node's sandbox cannot run.
# Not covered, CI on GitHub runs them: race tests, the Windows tests, the browser tests and the tests skipped below.
set -eu
cd "$(dirname "$0")/.."

# A node's Go can be older than go.mod asks for. The toolchain Go then downloads sits in the module cache, where the
# tests' overlay is refused, so it is copied out first.
root=$(go env GOROOT)
case "$root" in
"$(go env GOMODCACHE)"/*)
	copy="${TMPDIR:-/tmp}/go"
	[ -d "$copy" ] || { cp -r "$root" "$copy" && chmod -R u+w "$copy"; }
	export GOROOT="$copy" PATH="$copy/bin:$PATH" GOTOOLCHAIN=local ;;
esac

# Skipped in a node's sandbox: the job folder's path is too long for a Unix socket, the sandbox refuses a chmod or a
# look at another process, or the test depends on the machine (its GPUs, its distribution's packages).
skip='TestSealed.*|TestOpenclawIsToldWhoItIs|TestScriptsStayExecutableOnTheNode|TestGPUReadingsFollowOnlySentHellos|TestLoadProgressCountsWork'
skip="$skip|TestParseMissingLibsReportsAllAtOnce|TestScreenshotsUseAShortTempFolder|TestStandInKeepsTheRollback|TestModelServerOutOfMemory"
# The vLLM tests need 20 GB free.
skip="$skip|.*VLLM.*|TestRandomRequestsForTheCard|TestOtherServersThatDieSilently|TestTakeGPULeavesAnAnswerAlone"
echo "tests of cmd/outpost skipped on a node: $(printf %s "$skip" | tr '|' ' ')"
# Four at a time: with eight, timing tests fail on a busy node, and every core draws power.
export SPLIT_JOBS="${SPLIT_JOBS:-4}" SPLIT_SKIP="$skip" SKIP_JS=1 GOFLAGS="${GOFLAGS:-} -skip=^TestSandboxExtraSocket\$"
sh testing/run_all.sh fast
