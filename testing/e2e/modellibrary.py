# testing/model_library.py against the rig: models of five kinds go into a network folder (a temp folder), are checked on
# the node and leave it again; the node gets its own model back; one that cannot work is recorded; a second run does nothing.
import http.cookiejar, json, os, shutil, ssl, subprocess, sys, tempfile, time, urllib.error, urllib.request
E = os.path.abspath(os.environ.get("OUTPOST_E2E_DIR", ".")) + "/"
U = "https://127.0.0.1:18460"
HERE = os.path.dirname(os.path.abspath(__file__))
op = urllib.request.build_opener(urllib.request.HTTPSHandler(context=ssl._create_unverified_context()), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

def call(path, body=None, method=None):
    r = urllib.request.Request(U + path, json.dumps(body).encode() if body is not None else None, {"Content-Type": "application/json"}, method=method)
    with op.open(r, timeout=60) as a:
        return json.load(a)

def node():
    return next(n for n in call("/api/state")["nodes"] if n.get("online"))

def wait(what, test, s=90):
    end = time.time() + s
    while time.time() < end:
        if test():
            return
        time.sleep(0.5)
    raise AssertionError("not seen: " + what)

LIST = [{"name": "qwen2.5-coder-7b-q4km", "type": "Code"}, {"name": "gemma-4-e2b-q4km", "type": "Vision"}, {"name": "qwen3-embedding-0.6b-q8", "type": "Embedding"},
        {"name": "qwen3-asr-0.6b-q8", "type": "Speech to text"}, {"name": "nemotron-3.5-decision-8b-q4", "type": "Decision"},
        {"name": "qwen3-reranker-0.6b-q8", "type": "Reranker"}, {"name": "qwen3.5-2b-q4km", "type": "Chat", "check": False}]
call("/api/login", {"password": open(E + "pw.txt").read().strip()})
have = {m["name"] for m in call("/api/models")["models"]}
listed = {m["id"] for m in call("/api/models")["catalog"]}
todo = [dict(m, catalog_id=m["name"], gb=0.001) for m in LIST if m["name"] not in have]  # what the rig already has stays as it is
assert len(todo) >= 5, f"the rig already has most of these models: {have}"
assert not [m["name"] for m in todo if m["name"] not in listed], f"not in the catalog: {[m['name'] for m in todo if m['name'] not in listed]}"
work, share, tok, proj = tempfile.mkdtemp(prefix="modellib-"), None, None, None
before = [s["id"] for s in call("/api/model-shares")["shares"] if s.get("downloads")]
try:
    os.makedirs(work + "/nas"); os.makedirs(work + "/bin")
    # A stand-in voice program: one second of quiet, as the stand-in speech model says the same words whatever it hears.
    with open(work + "/bin/say", "w") as f:
        f.write(f"#!{sys.executable}\nimport sys, wave\nw = wave.open(sys.argv[2], 'wb'); w.setnchannels(1); w.setsampwidth(2); w.setframerate(16000)\nw.writeframes(bytes(32000)); w.close()\n")
    os.chmod(work + "/bin/say", 0o755)
    json.dump(todo, open(work + "/list.json", "w"))
    call("/api/model-shares", {"path": work + "/nas", "name": "library-nas"})
    def reachable():
        global share
        share = next((s for s in call("/api/model-shares")["shares"] if s["name"] == "library-nas"), None)
        return share and share["state"] == "ok"
    wait("the network folder", reachable)
    call(f"/api/model-shares/{share['id']}", {"downloads": True})
    own = "tiny-test"
    if node()["heartbeat"].get("loaded_model") != own or not node().get("load_prefs"):
        call(f"/api/nodes/{node()['id']}/load", {"name": own})
    wait("the node's own model", lambda: node()["heartbeat"].get("loaded_model") == own and node()["heartbeat"].get("inference_ready"))
    disk = {m["name"] for m in node()["hello"]["models"]}
    made = call("/api/apitokens", {"name": "model library e2e", "scope": ""}); tok = made["id"]
    proj = call("/api/projects", {"name": "Model library e2e"})["id"]
    env = dict(os.environ, OUTPOST_LIBRARY_PROJECT=proj, OUTPOST_LAB_URL=U, OUTPOST_LAB_TOKEN=made["token"], OUTPOST_LAB_INSECURE="1", OUTPOST_LAB_FAKE_MODEL="1", OUTPOST_LAB_POLL="1",
               OUTPOST_LIBRARY_KEEP_FREE="0", OUTPOST_LIBRARY_LOAD_TIMEOUT="120", PATH=work + "/bin:" + os.environ["PATH"])
    cmd = [sys.executable, os.path.join(HERE, "..", "model_library.py"), work + "/list.json"]
    # A helper model's server holds its file for 5 minutes, so only the full run waits to see those copies go.
    full = os.environ.get("E2E_FULL") == "1"
    t0 = time.time()
    subprocess.run(cmd, env=dict(env, OUTPOST_LIBRARY_TIDY="1" if full else "0"), timeout=1200)
    print(f"the script took {time.time() - t0:.0f} s")
    got = json.load(open(work + "/model-library-results.json"))
    print(open(work + "/model-library-results.md").read())
    # The rig's stand-in server has no /v1/rerank, so the reranker is the model that does not work.
    want = {m["name"]: "stored" if m.get("check") is False else "fails" if m["type"] == "Reranker" else "works" for m in todo}
    assert {k: v["result"] for k, v in got.items()} == want, got
    left = {k.split("/", 1)[1] for k in json.load(open(work + "/model-library-results.json.left"))}
    assert left == (set() if full else {m["name"] for m in todo if m["type"] in ("Embedding", "Speech to text", "Decision", "Reranker")} - disk), left
    wait("the node as it was", lambda: node()["heartbeat"].get("loaded_model") == own and {m["name"] for m in node()["hello"]["models"]} - left == disk)
    assert all(os.path.isdir(f"{work}/nas/{m['name']}") for m in todo), os.listdir(work + "/nas")
    page = op.open(U + f"/api/projects/{proj}/artifacts/file?path=model-library.md").read().decode()
    assert f"{len(todo)} of {len(todo)} downloaded" in page and "0 waiting" in page, page
    again = subprocess.run(cmd, env=dict(env, OUTPOST_LIBRARY_TIDY="0"), timeout=60, capture_output=True, text=True)
    assert f"0 of {len(todo)} models to do" in again.stdout and "checking on" not in again.stdout, again.stdout + again.stderr
finally:
    for m in todo:
        try:
            call(f"/api/models/{m['name']}", method="DELETE")
        except urllib.error.HTTPError:
            pass  # never added
    if proj:
        call("/api/projects/" + proj, method="DELETE")
    if tok:
        call("/api/apitokens/" + tok, method="DELETE")
    if share:
        call("/api/model-shares?id=" + share["id"], method="DELETE")
    for i in before:
        call(f"/api/model-shares/{i}", {"downloads": True})
    shutil.rmtree(work, ignore_errors=True)
print("modellibrary ok")
