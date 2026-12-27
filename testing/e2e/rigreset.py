"""Puts the rig's settings back after each script (run_all.sh calls this), so the scripts after it are not judged on what
it left: commands off on the only node, another product name, a mirror for model downloads, model copies freed.

    python3 testing/e2e/rigreset.py save      right after the rig is up
    python3 testing/e2e/rigreset.py restore   after each script

Settings that scripts change and that others depend on, and what a script added and others would trip over: saved servers
and APIs (each adds tools to every chat, and the test model reads little), connectors, models, model folders and memories.
Chats, tasks and users a script made stay."""
import http.cookiejar, json, os, ssl, sys, urllib.parse, urllib.request

E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
FILE = E + "settings-at-start.json"
SETTINGS = ["instance_name", "instance_accent", "keep_calls", "model_source", "own_net", "auto_order", "agent_mode", "auto_free",
            "chat_web_search", "connector_oauth", "connector_programs", "local_only", "pooling_enabled", "kv_cache", "keep_model_copies", "idle_unload", "wake_for_work", "github_auto_install"]
NODE = {"exec_enabled": False, "open_exec": False, "idle_unload": ""}
# list address -> where the items are in the answer, their id, and the address that deletes one
ADDED = {"/api/ssh-servers": ("", "id", "/api/ssh-servers/"), "/api/http-apis": ("", "id", "/api/http-apis/"),
         "/api/connectors": ("", "id", "/api/connectors/"), "/api/memory": ("memories", "id", "/api/memory/"),
         "/api/model-shares": ("shares", "id", "/api/model-shares?id="), "/api/models": ("models", "name", "/api/models/")}
op = urllib.request.build_opener(urllib.request.HTTPSHandler(context=ssl._create_unverified_context()), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))


def call(path, body=None, method=None):
    r = urllib.request.Request(U + path, json.dumps(body).encode() if body is not None else None, {"Content-Type": "application/json"}, method=method)
    with op.open(r, timeout=30) as f:
        return json.loads(f.read() or b"null")


def items():
    out = {}
    for path, (key, ident, _) in ADDED.items():
        got = call(path)
        out[path] = [x[ident] for x in (got.get(key) if isinstance(got, dict) else got) or []]
    return out


def now():
    s = call("/api/settings")
    with open(E + "node/node.json") as f:
        nid = json.load(f)["node_id"]
    n = next(n for n in call("/api/state")["nodes"] if n["id"] == nid)
    return {"items": items(), "settings": {k: s[k] for k in SETTINGS if k in s}, "placement": call("/api/placement")["mode"], "node_id": nid,
            "node": {**{k: n.get(k) or v for k, v in NODE.items()},
                     "model_control": "manual" if n.get("chat_switch") is False and n.get("task_models") is False else "auto"}}


call("/api/login", {"password": open(E + "pw.txt").read().strip()})
if sys.argv[1] == "save":
    with open(FILE, "w") as f:
        json.dump(now(), f)
else:
    with open(FILE) as f:
        want = json.load(f)
    # a node a script made fail is marked shaky or unreliable for a week: later scripts would see its line and its place change
    for n in call("/api/state")["nodes"]:
        if n.get("health"):
            print(f"rigreset: health of {n['id']} reset (was {n['health']})")
            try:
                call(f"/api/nodes/{n['id']}/health/reset", {})
            except urllib.error.HTTPError as e:
                print(f"rigreset: health not reset: {e.code} {e.read().decode()[:200]}")
    have = now()
    for path, a, b in (("/api/settings", want["settings"], have["settings"]), ("/api/placement", {"mode": want["placement"]}, {"mode": have["placement"]}),
                       (f"/api/nodes/{want['node_id']}/settings", want["node"], have["node"])):
        for k in a:  # one at a time: a value that is refused must not keep the others
            if a[k] != b.get(k):
                print(f"rigreset: {k} back to {a[k]!r} (was {b.get(k)!r})")
                try:
                    call(path, {k: a[k]})
                except urllib.error.HTTPError as e:
                    print(f"rigreset: {k} refused: {e.code} {e.read().decode()[:200]}")
    for path, ids in have["items"].items():
        for i in ids:
            if i not in want["items"][path]:
                print(f"rigreset: removed {ADDED[path][2]}{i}")
                try:
                    call(ADDED[path][2] + urllib.parse.quote(i), method="DELETE")
                except urllib.error.HTTPError as e:
                    print(f"rigreset: {i} not removed: {e.code} {e.read().decode()[:200]}")
