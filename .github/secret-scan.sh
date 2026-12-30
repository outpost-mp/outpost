#!/bin/sh
# gitleaks over every commit reachable here. Values are redacted and not printed; only the rule, file, line and commit
# are. Made-up values that the tests need are listed in .gitleaks.toml. Exit status 1 when something is found.
set -eu
VERSION=v8.30.1
ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
GOBIN="$TMP/bin" go install "github.com/zricethezav/gitleaks/v8@$VERSION" || { echo "::error::gitleaks did not run: it could not be installed"; exit 2; }
rc=0
"$TMP/bin/gitleaks" git --redact --no-banner --exit-code 3 -f json -r "$TMP/report.json" . || rc=$?
[ "$rc" = 0 ] || [ "$rc" = 3 ] || { echo "::error::gitleaks did not run to the end (exit $rc)"; exit 2; }
python3 -I - "$TMP/report.json" <<'PY'
import json, sys

found = json.load(open(sys.argv[1]))
for f in found:
    print("%s:%s: %s (commit %s)" % (f["File"], f["StartLine"], f["RuleID"], f["Commit"][:10]))
print("%d possible secrets" % len(found))
if found:
    print("A real one: revoke it first, and do not copy it into a pull request, an issue or a log.")
    print("A made-up test value: add it to .gitleaks.toml.")
sys.exit(1 if found else 0)
PY
