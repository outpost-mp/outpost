#!/bin/sh
# gosec findings that a change adds. Usage: gosec-new.sh [BASE]; without a usable BASE (empty, all zeros, unknown) the
# first parent of HEAD is used. A finding counts when BASE does not have it (matched by rule, file and the flagged
# line's text) AND its line is one the change added or edited: gosec's taint rules (G70x) look at the whole program, so
# new code elsewhere can make them report old lines. That leaves out a new path into an unchanged line.
# Findings are warnings and do not fail the script; it exits 2 only when gosec did not run.
# The code is checked as built for Linux, Windows and macOS, so that the files of each are read.
set -eu
VERSION=v2.31.0
# Left out as noise in this code: unchecked errors (G104), integer conversions (G115), and the file permission and
# file-path-from-a-variable rules (G301, G302, G304, G306).
EXCLUDE=G104,G115,G301,G302,G304,G306
ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"
BASE=${1:-}
git cat-file -e "$BASE^{commit}" 2>/dev/null && git merge-base --is-ancestor "$BASE" HEAD 2>/dev/null || BASE=HEAD^1
TMP=$(mktemp -d)
trap 'cd "$ROOT"; git worktree remove --force "$TMP/base" 2>/dev/null || true; rm -rf "$TMP"' EXIT
git worktree add -q --detach "$TMP/base" "$BASE"
echo "comparing with $(git log -1 --format='%h %s' "$BASE")"
GOBIN="$TMP/bin" go install "github.com/securego/gosec/v2/cmd/gosec@$VERSION" || { echo "::error::gosec did not run: it could not be installed"; exit 2; }
for os in linux windows darwin; do
  for side in head base; do
    dir=$ROOT
    [ "$side" = head ] || dir=$TMP/base
    # gosec exits 1 when it finds anything; a report that is missing or unreadable is what fails the script below.
    (cd "$dir" && GOOS=$os CGO_ENABLED=0 "$TMP/bin/gosec" -quiet -exclude="$EXCLUDE" -fmt=json -out="$TMP/$side-$os.json" ./... >"$TMP/$side.log" 2>&1) || true
    [ -s "$TMP/$side-$os.json" ] || { echo "::error::gosec did not run: no report for the $side tree ($os)"; cat "$TMP/$side.log"; exit 2; }
  done
done
git -c core.quotePath=false diff --no-renames --no-ext-diff -U0 "$BASE" HEAD -- '*.go' >"$TMP/diff"
python3 -I - "$TMP" "$ROOT" <<'PY'
import collections, json, os, re, sys

tmp, root = sys.argv[1], sys.argv[2]

def read(side, tree):
    # A file that several systems build is reported once by each run, so a place counts once.
    places = {}
    for system in ("linux", "windows", "darwin"):
        data = json.load(open("%s/%s-%s.json" % (tmp, side, system)))
        if data.get("Golang errors"):
            print("::error::gosec did not run: it could not type-check the %s code: %s" % (system, list(data["Golang errors"])[:3]))
            sys.exit(2)
        for i in data["Issues"]:
            name = os.path.relpath(i["file"], os.path.realpath(tree))
            line = str(i["line"]).split("-")[0]
            text = ""
            for row in i["code"].splitlines():
                number, _, rest = row.partition(": ")
                if number == line:
                    text = rest.strip()
            places[(name, int(line), str(i["column"]), i["rule_id"], i["details"])] = text
    found = collections.defaultdict(list)
    for (name, line, _, rule, details), text in sorted(places.items()):
        found[(rule, name, text)].append((line, details))
    return found

def added_lines(diff):
    lines, name = collections.defaultdict(set), None
    for row in open(diff, encoding="utf-8", errors="replace"):
        if row.startswith("+++ "):
            name = row[6:].rstrip("\n\t") if row.startswith("+++ b/") else None
        elif name and row.startswith("@@"):
            m = re.match(r"@@ \S+ \+(\d+)(?:,(\d+))? @@", row)
            start, count = int(m.group(1)), int(m.group(2) or 1)
            lines[name].update(range(start, start + count))
    return lines

head, base, added = read("head", root), read("base", tmp + "/base"), added_lines(tmp + "/diff")
new = []
for key, at in head.items():
    extra = len(at) - len(base.get(key, []))
    if extra > 0:
        rule, name, _ = key
        # Of several alike in one file, the ones on added lines are the new ones.
        here = [(name, line, rule, details) for line, details in at if line in added.get(name, ())]
        new += here[-extra:]
summary = "gosec: %d findings in all, %d new in this change (informational)" % (sum(map(len, head.values())), len(new))
print(summary)
for name, line, rule, details in sorted(new):
    print("::warning file=%s,line=%d::gosec %s %s" % (name, line, rule, details))
    print("%s:%d: %s %s" % (name, line, rule, details))
if os.environ.get("GITHUB_STEP_SUMMARY"):
    with open(os.environ["GITHUB_STEP_SUMMARY"], "a") as out:
        out.write(summary + "\n\n" + "".join("- `%s:%d` %s %s\n" % n for n in sorted(new)))
PY
