# How many nodes one memory pool can hold: many real node processes on this machine, a real llama.cpp and a small real
# model spread over all of them. Not part of the nightly set, because it needs llama.cpp programs built with -DGGML_RPC=ON:
#   OUTPOST_E2E_LLAMA=<build>/bin OUTPOST_E2E_MODEL=<small.gguf> sh testing/e2e/run.sh up
#   HELPERS=1,4,8,15,16 POOL_CTX=8192 OUTPOST_E2E_DIR=$PWD/testing/e2e/run python3 testing/e2e/bigpool.py
# Every helper past MAX_HELPERS must be refused with a reason, before anything is loaded. No browser.
import http.cookiejar, json, os, signal, ssl, subprocess, time, urllib.error, urllib.request
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
MAX_HELPERS = 15  # llama.cpp takes 16 devices, and the main node's own processor is one (cmd/outpost/pool_size.go)
SIZES = [int(x) for x in os.environ.get("HELPERS", "1,4,8,15,16").split(",")]
CTX = ssl._create_unverified_context()
WEB = urllib.request.build_opener(urllib.request.HTTPSHandler(context=CTX), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

def call(path, body=None):
    req = urllib.request.Request(U + path, json.dumps(body).encode() if body is not None else None, {"Content-Type": "application/json"})
    try:
        return json.load(WEB.open(req, timeout=60))
    except urllib.error.HTTPError as e:
        return {"refused": json.load(e)["error"]}

def nodes(): return {n["id"]: n for n in call("/api/state")["nodes"] if n["online"]}
def ready(n): return bool((n.get("heartbeat") or {}).get("inference_ready"))
def lending(n): return bool((n.get("heartbeat") or {}).get("rpc_endpoint"))

def until(what, ok, secs=60):
    t = time.time()
    while time.time() - t < secs:
        got = ok()
        if got: return got
        time.sleep(0.25)
    raise SystemExit("timed out: " + what)

def main():
    call("/api/login", {"password": open(E + "pw.txt").read().strip()})
    first = next(iter(nodes()))
    call("/api/settings", {"pooling_enabled": True})
    procs, token = [], call("/api/apitokens", {"name": "bigpool", "scope": "chat"})["token"]
    try:
        for i in range(max(SIZES)):
            os.makedirs(E + f"pool{i}", exist_ok=True)
            procs.append(subprocess.Popen([E + "outpost", "node", "--data", E + f"pool{i}", "--join", call("/api/tokens", {})["token"]], stdout=open(E + f"pool{i}.log", "w"),
                                          stderr=subprocess.STDOUT, cwd=E, start_new_session=True, env=dict(os.environ, OUTPOST_PEER_PORT=str(18500 + i))))
        until("all nodes to join", lambda: len(nodes()) == 1 + max(SIZES))
        helpers = [i for i in nodes() if i != first]
        for k in SIZES:
            call(f"/api/nodes/{first}/unload", {})
            until("the pool before to end", lambda: not any(lending(n) for n in nodes().values()) and not ready(nodes()[first]))
            t = time.time()
            r = call(f"/api/nodes/{first}/load", {"name": "tiny-test", "ctx": int(os.environ.get("POOL_CTX", "512")), "gpu_layers": "all", "pool": helpers[:k]})
            if r.get("refused"):
                print(f"{k:2d} helpers: refused: {r['refused']}", flush=True)
                assert k > MAX_HELPERS, "refused too early"
                continue
            def done():
                op = call("/api/state")["ops"].get(first) or {}
                if op.get("op") == "model.load" and op.get("state") == "failed": return op["error"]
                return ready(nodes()[first]) and "up"
            got = until(f"a pool of {k}", done, 150)
            took = time.time() - t
            if got != "up":
                print(f"{k:2d} helpers: failed after {took:.1f} s: {got[:400]}", flush=True)
                assert k > MAX_HELPERS, "this many helpers must work"
                continue
            assert k <= MAX_HELPERS, "a pool llama.cpp cannot run was started"
            t = time.time()
            req = urllib.request.Request(U + "/v1/chat/completions", json.dumps({"model": "tiny-test", "max_tokens": 48, "messages": [{"role": "user", "content": "Tell me a story."}]}).encode(),
                                         {"Content-Type": "application/json", "Authorization": "Bearer " + token})
            a = json.load(urllib.request.urlopen(req, context=CTX, timeout=120))
            s, n = time.time() - t, a["usage"]["completion_tokens"]
            print(f"{k:2d} helpers: ready after {took:.1f} s, {n} tokens in {s:.1f} s ({n / s:.1f} tok/s), {sum(lending(x) for x in nodes().values())} lending: {a['choices'][0]['message']['content'][:40]!r}", flush=True)
        print("bigpool: ok")
    finally:
        for p in procs: os.killpg(p.pid, signal.SIGTERM)

main()
