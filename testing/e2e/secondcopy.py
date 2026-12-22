# A second copy of a busy model (cmd/outpost/api_copies.go), with two real nodes: one answers a long request, an API
# request for the same model waits, and the empty second node gets a copy that answers it before the first is done.
# No browser. Joins a second node and removes it again. About a minute.
import http.cookiejar, json, os, shutil, signal, ssl, subprocess, threading, time, urllib.request
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
CTX = ssl._create_unverified_context()
WEB = urllib.request.build_opener(urllib.request.HTTPSHandler(context=CTX), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

def call(path, body=None, method=None):
    req = urllib.request.Request(U + path, json.dumps(body).encode() if body is not None else None, {"Content-Type": "application/json"}, method=method)
    return json.load(WEB.open(req, timeout=60))

def ask(token, text, model="tiny-test"):
    """One request on the OpenAI API: (answer, seconds)."""
    t = time.time()
    req = urllib.request.Request(U + "/v1/chat/completions", json.dumps({"model": model, "messages": [{"role": "user", "content": text}]}).encode(),
                                 {"Content-Type": "application/json", "Authorization": "Bearer " + token})
    out = json.load(urllib.request.urlopen(req, context=CTX, timeout=300))
    return out["choices"][0]["message"]["content"], time.time() - t

def nodes(): return {n["id"]: n for n in call("/api/state")["nodes"] if n["online"]}
def model_of(n): return (n.get("heartbeat") or {}).get("loaded_model") or ""

def until(what, ok, secs=60):
    for _ in range(secs * 2):
        if ok(): return
        time.sleep(0.5)
    raise SystemExit("timed out: " + what)

def main():
    call("/api/login", {"password": open(E + "pw.txt").read().strip()})
    first = next(iter(nodes()))
    os.makedirs(E + "node2", exist_ok=True)
    proc = subprocess.Popen([E + "outpost", "node", "--data", E + "node2", "--join", call("/api/tokens", {})["token"]],
                            stdout=open(E + "node2.log", "w"), stderr=subprocess.STDOUT, cwd=E, start_new_session=True)
    second, tok = None, call("/api/apitokens", {"name": "secondcopy", "scope": "chat"})
    try:
        until("the second node to join", lambda: len(nodes()) == 2)
        second = next(i for i in nodes() if i != first)
        # The stub's tiny model says nothing about real speeds: any speed will do here.
        call(f"/api/nodes/{second}/settings", {"target_tps": 1})
        # A copy goes at once only to a node that has the file, so load it there and take it out of memory again.
        call(f"/api/nodes/{second}/load", {"name": "tiny-test", "ctx": 2048})
        until("the model on the second node", lambda: (nodes()[second].get("heartbeat") or {}).get("inference_ready"))
        call(f"/api/nodes/{second}/unload", {})
        until("the second node to be empty", lambda: model_of(nodes()[second]) == "")
        until("the first node to be free", lambda: not nodes()[first].get("benching"))
        assert model_of(nodes()[first]) == "tiny-test" and model_of(nodes()[second]) == "", "the second node must start empty"
        long = {}
        th = threading.Thread(target=lambda: long.update(r=ask(tok["token"], "a very slow answer please")))
        th.start(); time.sleep(2)
        text, secs = ask(tok["token"], "say hello")
        assert th.is_alive(), "the long answer ended first, so this run shows nothing"
        assert model_of(nodes()[second]) == "tiny-test", "no copy on the second node"
        assert secs >= 15, f"a copy after only {secs:.0f} s"
        print(f"the waiting request was answered by the copy after {secs:.0f} s: {text[:40]!r}")
        ev = [e for e in call("/api/placement")["events"] if e["node"] == second]
        assert len(ev) == 1 and "second copy" in ev[0]["why"], ev
        th.join()
        assert "hash map" in long["r"][0], "the long answer was disturbed"
        print(f"the long answer finished untouched after {long['r'][1]:.0f} s")
    finally:
        call("/api/apitokens/" + tok["id"], method="DELETE")
        # Later scripts expect the rig's one node, so this one goes completely: process, entry and data folder.
        os.killpg(proc.pid, signal.SIGTERM)
        try: proc.wait(20)
        except subprocess.TimeoutExpired: os.killpg(proc.pid, signal.SIGKILL); proc.wait()
        if second: call(f"/api/nodes/{second}", method="DELETE")
        shutil.rmtree(E + "node2", ignore_errors=True)
    print("PASS")

if __name__ == "__main__": main()
