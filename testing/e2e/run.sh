#!/bin/sh
# End-to-end rig: real controller + real node on 127.0.0.1, with a stub Claude API
# and a fake llama-server, so tasks run without a model or an API key.
#
#   sh testing/e2e/run.sh up      build, seed, start everything, join one node, load the fake model
#   sh testing/e2e/run.sh down    stop it all
#   sh testing/e2e/run.sh pw      print the admin password
#
# OUTPOST_E2E_LLAMA=<folder with a real llama-server and ggml-rpc-server> and OUTPOST_E2E_MODEL=<file.gguf> put real
# llama.cpp programs and a real (small) model in place of the stand-ins, for bigpool.py.
#
# State lives in testing/e2e/run/ (git-ignored). UI: https://127.0.0.1:18460
set -e
HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$HERE/../.." && pwd)
RUN=$HERE/run
U=https://127.0.0.1:18460
export OUTPOST_E2E_DIR=$RUN
export OUTPOST_ANTHROPIC_URL=http://127.0.0.1:18700
export OUTPOST_TEST_DDG=http://127.0.0.1:18700/ddg
# a stand-in GitHub (mock_github.py) for repository projects: its REST API, and, through a git in front of the real one,
# whatever is cloned from https://github.com/
export OUTPOST_GITHUB_API=http://127.0.0.1:18710/gh
# the rig must not reach the real GitHub: on a runner with internet the controller would install the newest real llama.cpp and run it on the fake model file (chatpage.py then waited 60 s for an answer that never came); offline, as on the build box, it uses the stub archive
# nor Hugging Face: a picture makes the controller fetch a vision model, several GB for real (mock_hf.py stands in)
export OUTPOST_TEST_HF=http://127.0.0.1:18700/hf
export OUTPOST_TEST_LOCAL_GIT=1 # taskbranches.py uses a repository in a folder
export OUTPOST_TEST_API_SIGN=${OUTPOST_TEST_API_SIGN-3s} # signs of life on the outside APIs come this often, for clientlibs.py
export OUTPOST_TEST_AWAY=$RUN/away # written by catchup.py: how soon the owner counts as away
export OUTPOST_TEST_MCP=$RUN/mcp # stands in for npm and PyPI, filled by mcpprogram.py; the program still runs in a real sealed space
export OUTPOST_TEST_POWER=$RUN/power.json # stands in for a laptop's battery, written by laptop.py
export OUTPOST_DISCORD_URL=http://127.0.0.1:18703/api # the same for Discord; discord.py listens here
export OUTPOST_TELEGRAM_URL=http://127.0.0.1:18701 # the rig never reaches the real Telegram; messaging.py listens here
export OUTPOST_NO_PYLIBS=1   # the rig never fetches the Excel and Word packages from the Python package index

stop_claude() { # this rig's stub Claude and stub GitHub only
  for p in $(pgrep "^python"); do
    if tr '\0' ' ' < /proc/$p/cmdline 2>/dev/null | grep -qF -e "$HERE/mock_claude.py" -e "$HERE/mock_github.py"; then kill "$p"; fi
  done
}
fail() { echo "$1" >&2; exit 1; }

case "${1:-up}" in
down)
  sh "$HERE/stop_all.sh"
  stop_claude
  exit 0 ;;
pw) cat "$RUN/pw.txt"; exit 0 ;;
esac

sh "$HERE/stop_all.sh" 2>/dev/null || true
stop_claude # a second "up" would otherwise keep the old stub on the port
rm -rf "$RUN"; mkdir -p "$RUN/ctl" "$RUN/node"
if [ -n "$OUTPOST_E2E_RACE" ]; then # the race detector: reports go to ctl.log and node.log (manyusers.py looks for them)
  (cd "$ROOT" && CGO_ENABLED=1 go build -race -tags e2e -o "$RUN/outpost" ./cmd/outpost)
else
  (cd "$ROOT" && CGO_ENABLED=0 go build -tags e2e -o "$RUN/outpost" ./cmd/outpost)
fi
cp -r "$HERE/fixtures/ctl-seed/." "$RUN/ctl/"
# fake_llama_server.py is the source of the stub llama.cpp archive: repack it so the two never drift apart
RT=$RUN/ctl/runtime/linux-x64-cpu; ARC=llama-b99999-bin-ubuntu-x64.tar.gz
mkdir -p "$RUN/pack/llama-fake"; cp "$HERE/fake_llama_server.py" "$RUN/pack/llama-fake/llama-server"; chmod +x "$RUN/pack/llama-fake/llama-server"
if [ -n "$OUTPOST_E2E_LLAMA" ]; then cp -rL "$OUTPOST_E2E_LLAMA/." "$RUN/pack/llama-fake/"; fi
tar czf "$RT/$ARC" -C "$RUN/pack" llama-fake
python3 - "$RT" "$ARC" <<'PY'
import hashlib, json, sys
d, arc = sys.argv[1], sys.argv[2]
b = open(d + "/" + arc, "rb").read(); m = json.load(open(d + "/runtime.json"))
m["sha256"], m["bytes"] = hashlib.sha256(b).hexdigest(), len(b)
json.dump(m, open(d + "/runtime.json", "w"))
PY

if [ -n "$OUTPOST_E2E_MODEL" ]; then
  python3 - "$RUN/ctl/models/tiny-test" "$OUTPOST_E2E_MODEL" <<'PY'
import hashlib, json, shutil, sys
d, src = sys.argv[1], sys.argv[2]
shutil.copy(src, d + "/tiny.gguf")
b = open(src, "rb").read(); m = json.load(open(d + "/model.json"))
m["files"] = [{"path": "tiny.gguf", "sha256": hashlib.sha256(b).hexdigest(), "bytes": len(b)}]
m["bytes_done"] = m["bytes_total"] = len(b)
json.dump(m, open(d + "/model.json", "w"))
PY
fi

python3 "$HERE/mock_claude.py" 18700 >"$RUN/claude.log" 2>&1 &
mkdir -p "$RUN/github" "$RUN/bin"
python3 "$HERE/mock_github.py" "$RUN/github" 18710 >"$RUN/github.log" 2>&1 &
GIT=$(command -v git)
cat >"$RUN/bin/git" <<WRAP
#!/bin/sh
export GIT_ALLOW_PROTOCOL="\${GIT_ALLOW_PROTOCOL:+\$GIT_ALLOW_PROTOCOL:}http"
exec "$GIT" -c url.http://127.0.0.1:18710/.insteadOf=https://github.com/ "\$@"
WRAP
chmod +x "$RUN/bin/git"
cd "$RUN"
PATH="$RUN/bin:$PATH" ./outpost controller --listen 127.0.0.1:18460 --advertise "$U" --data "$RUN/ctl" >ctl.log 2>&1 &
for i in $(seq 1 30); do grep -q "no admin password yet" ctl.log 2>/dev/null && break; sleep 0.5; done
grep -q "no admin password yet" ctl.log || fail "the controller did not start; see $RUN/ctl.log"
# first-run setup: the controller starts without a password; choose one through the setup endpoint
PW=e2e-test-password
echo "$PW" > pw.txt

C="curl -sk -b $RUN/jar -c $RUN/jar -H content-type:application/json"
$C -X POST $U/api/setup -d "{\"password\":\"$PW\"}" >/dev/null
$C -X POST $U/api/settings -d '{"anthropic_key":"sk-test-key","default_planner":"claude","default_cap_usd":2,"setup_wizard_done":true}' >/dev/null
TOK=$($C -X POST $U/api/tokens -d '{}' | python3 -c 'import json,sys;print(json.load(sys.stdin)["token"])')

# the fake server rides inside the stub llama.cpp archive in fixtures/ctl-seed/runtime
./outpost node --join "$TOK" --data "$RUN/node" >node.log 2>&1 &
echo "waiting for the node to come online..."
for i in $(seq 1 60); do
  $C $U/api/state | grep -q '"online":true' && break; sleep 1
done
$C $U/api/state | grep -q '"online":true' || fail "the node did not come online; see $RUN/node.log"
ID=$($C $U/api/state | python3 -c 'import json,sys;print(json.load(sys.stdin)["nodes"][0]["id"])')
$C -X POST $U/api/nodes/$ID/settings -d '{"exec_enabled":true}' >/dev/null
$C -X POST $U/api/nodes/$ID/load -d '{"name":"tiny-test","ctx":4096}' >/dev/null   # also installs the stub runtime
grep -q "model tiny-test loaded" node.log 2>/dev/null || for i in $(seq 1 90); do grep -q "model tiny-test loaded" node.log && break; sleep 1; done
grep -q "model tiny-test loaded" node.log || fail "the fake model did not load; see $RUN/node.log"
echo "controller: $U   password: $PW   (pw.txt)"
echo "try: python3 testing/e2e/flow.py dark   (OUTPOST_E2E_DIR=$RUN)"
