#!/bin/sh
# gosec findings that HEAD has and an older commit does not. Usage: gosec-new.sh [BASE]; without a usable BASE (empty,
# all zeros, unknown) the first parent of HEAD is used. Exit status 1 when there are new findings.
# A finding is matched by rule, file and the flagged line's text, so a line that only moved is not new.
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
GOBIN="$TMP/bin" go install "github.com/securego/gosec/v2/cmd/gosec@$VERSION"
for side in head base; do
  dir=$ROOT
  [ "$side" = head ] || dir=$TMP/base
  # gosec exits 1 when it finds anything; a report that is missing or unreadable is what fails the script below.
  (cd "$dir" && "$TMP/bin/gosec" -quiet -exclude="$EXCLUDE" -fmt=json -out="$TMP/$side.json" ./... >"$TMP/$side.log" 2>&1) || true
  [ -s "$TMP/$side.json" ] || { echo "::error::gosec wrote no report for the $side tree"; cat "$TMP/$side.log"; exit 2; }
done
python3 -I - "$TMP/head.json" "$ROOT" "$TMP/base.json" "$TMP/base" <<'PY'
import collections, json, os, sys

def read(report, root):
    data = json.load(open(report))
    if data.get("Golang errors"):
        print("::error::gosec could not type-check the code: %s" % list(data["Golang errors"])[:3])
        sys.exit(2)
    found = collections.defaultdict(list)
    for i in data["Issues"]:
        name = os.path.relpath(i["file"], os.path.realpath(root))
        line = str(i["line"]).split("-")[0]
        text = ""
        for row in i["code"].splitlines():
            number, _, rest = row.partition(": ")
            if number == line:
                text = rest.strip()
        found[(i["rule_id"], name, text)].append((i["line"], i["details"]))
    return found

head, base = read(sys.argv[1], sys.argv[2]), read(sys.argv[3], sys.argv[4])
new = []
for key, places in head.items():
    extra = len(places) - len(base.get(key, []))
    if extra > 0:
        rule, name, _ = key
        new += [(name, line, rule, details) for line, details in places[-extra:]]
print("%d findings in all, %d new" % (sum(map(len, head.values())), len(new)))
for name, line, rule, details in sorted(new):
    print("::warning file=%s,line=%s::%s %s" % (name, str(line).split("-")[0], rule, details))
    print("%s:%s: %s %s" % (name, line, rule, details))
sys.exit(1 if new else 0)
PY
