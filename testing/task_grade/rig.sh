#!/bin/sh
# A small real Outpost on this machine with a REAL model: controller and one node on 127.0.0.1, llama.cpp from its GitHub
# release, for trying grade_tasks.py (or any prompt change) without a cluster. The e2e rig's stand-in model cannot do the tasks.
#
#   sh testing/task_grade/rig.sh up MODEL.gguf LLAMA.tar.gz [CONTEXT]   LLAMA: llama-bNNNNN-bin-ubuntu-x64.tar.gz
#   sh testing/task_grade/rig.sh env      prints the OUTPOST_LAB_* lines for grade_tasks.py (use: eval "$(sh ... env)")
#   sh testing/task_grade/rig.sh down
#
# OUTPOST_GRADE_NAME names the model as in the Models page (default grade-model): Outpost treats a model of 3B or less by its
# name. OUTPOST_GRADE_EXTRA="NAME=FILE.gguf ..." adds helper models under their names there (search, reranker).
#
# State is in $OUTPOST_GRADE_RIG (default /tmp/outpost-grade-rig) and is deleted by the next "up". Linux x64 only.
set -e
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
RUN=${OUTPOST_GRADE_RIG:-/tmp/outpost-grade-rig}
U=https://127.0.0.1:18480
stop() {
  for f in node ctl; do
    if [ -s "$RUN/$f.pid" ]; then
      p=$(cat "$RUN/$f.pid")
      pkill -TERM -P "$p" 2>/dev/null || true # its model server: a node stopped by a signal leaves it running
      kill "$p" 2>/dev/null || true
      # two model servers at once do not fit in memory: wait for this one to be gone
      for _ in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do kill -0 "$p" 2>/dev/null || break; sleep 1; done
      rm -f "$RUN/$f.pid"
    fi
  done
}
case "${1:-}" in
down) stop; exit 0 ;;
env) cat "$RUN/env.sh"; exit 0 ;;
up) ;;
*) sed -n '2,10p' "$0" >&2; exit 2 ;;
esac
MODEL=$(readlink -f "$2"); LLAMA=$(readlink -f "$3"); CTX=${4:-16384}
NAME=${OUTPOST_GRADE_NAME:-grade-model}
stop; sleep 1; rm -rf "$RUN"
RT=$RUN/ctl/runtime/linux-x64-cpu
mkdir -p "$RT" "$RUN/node"
(cd "$ROOT" && CGO_ENABLED=0 go build -o "$RUN/outpost" ./cmd/outpost)
cp "$LLAMA" "$RT/"
python3 - "$RT" "$(basename "$LLAMA")" "$RUN/ctl/models" "$CTX" "$NAME=$MODEL" ${OUTPOST_GRADE_EXTRA:-} <<'PY'
import hashlib, json, os, re, shutil, sys
rt, arc, models, ctx, *files = sys.argv[1:]
def sha(p):
    with open(p, "rb") as f:
        return hashlib.file_digest(f, "sha256").hexdigest()
json.dump({"variant": "linux-x64-cpu", "build": re.search(r"b\d+", arc)[0], "archive": arc, "sha256": sha(f"{rt}/{arc}"), "bytes": os.path.getsize(f"{rt}/{arc}"),
           "downloaded": "2026-01-01T00:00:00Z"}, open(f"{rt}/runtime.json", "w"))
for i, f in enumerate(files):
    name, src = f.split("=", 1)
    md = f"{models}/{name}"
    os.makedirs(md)
    try:
        os.link(src, f"{md}/model.gguf")
    except OSError:
        shutil.copy(src, f"{md}/model.gguf")
    n = os.path.getsize(f"{md}/model.gguf")
    rec = {"name": name, "label": os.path.basename(src)[:-5], "repo": "local", "hf_files": ["model.gguf"], "files": [{"path": "model.gguf", "sha256": sha(f"{md}/model.gguf"), "bytes": n}],
           "ctx": int(ctx) if i == 0 else 2048, "status": "ready", "bytes_done": n, "bytes_total": n, "added": "2026-01-01T00:00:00Z"}
    if i > 0:
        rec["rerank" if "rerank" in name else "embedding"] = True
    json.dump(rec, open(f"{md}/model.json", "w"))
PY
cd "$RUN"
OUTPOST_GITHUB_API=http://127.0.0.1:1 ./outpost controller --listen 127.0.0.1:18480 --advertise "$U" --data "$RUN/ctl" >ctl.log 2>&1 &
echo $! >ctl.pid
for i in $(seq 1 60); do grep -q "no admin password yet" ctl.log && break; sleep 0.5; done
C="curl -sk -b $RUN/jar -c $RUN/jar -H content-type:application/json"
PW=$(python3 -c 'import secrets; print(secrets.token_urlsafe(12))')
$C -X POST $U/api/setup -d "{\"password\":\"$PW\"}" >/dev/null
$C -X POST $U/api/settings -d '{"setup_wizard_done":true,"default_planner":"auto"}' >/dev/null
TOK=$($C -X POST $U/api/tokens -d '{}' | python3 -c 'import json,sys;print(json.load(sys.stdin)["token"])')
API=$($C -X POST $U/api/apitokens -d '{"name":"grade"}' | python3 -c 'import json,sys;print(json.load(sys.stdin)["token"])')
./outpost node --join "$TOK" --data "$RUN/node" >node.log 2>&1 &
echo $! >node.pid
for i in $(seq 1 60); do $C $U/api/state | grep -q '"online":true' && break; sleep 1; done
ID=$($C $U/api/state | python3 -c 'import json,sys;print(json.load(sys.stdin)["nodes"][0]["id"])')
$C -X POST $U/api/nodes/$ID/settings -d '{"exec_enabled":true}' >/dev/null
$C -X POST $U/api/nodes/$ID/load -d "{\"name\":\"$NAME\",\"ctx\":$CTX}"; echo
umask 077
printf 'export OUTPOST_LAB_URL=%s OUTPOST_LAB_TOKEN=%s OUTPOST_LAB_INSECURE=1 OUTPOST_LAB_PASSWORD=%s\n' "$U" "$API" "$PW" >env.sh
echo "waiting for the model..."
for i in $(seq 1 300); do grep -q "model $NAME loaded\|load $NAME: llama-server stopped" node.log && break; sleep 1; done
grep -q "model $NAME loaded" node.log || { echo "the model did not load; see $RUN/node.log" >&2; stop; exit 1; }
echo "ready: $U   admin password: $PW"
