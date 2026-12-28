#!/usr/bin/env python3
# Damage drill: what happens when Outpost's own files are already bad when it reads them: a disk with bad blocks, a copy
# that was cut off, a file somebody deleted or whose permissions went wrong.
#
#   go build -tags e2e -o /tmp/outpost ./cmd/outpost
#   python3 testing/damage_drill.py /tmp/outpost                 every state file, every kind of damage (about 3 minutes)
#   python3 testing/damage_drill.py /tmp/outpost --quick         three kinds of damage (nightly: testing/e2e/damage.py)
#   python3 testing/damage_drill.py /tmp/outpost --flips 400     single flipped bits in random places
#   python3 testing/damage_drill.py /tmp/outpost --node          the files of a node instead of the controller's
#   python3 testing/damage_drill.py /tmp/outpost --backup        backups: whole, cut off, damaged, each restored onto a fresh folder
#   python3 testing/damage_drill.py /tmp/outpost --files chats   only paths that contain this
#
# It fills one data folder through the API (accounts, tokens, chats, projects, tasks, a node...), stops the controller and
# keeps the folder. Then, for every file and every kind of damage: a copy of the folder, one damaged file, a start, and
# everything read back and compared; then something of every kind is added, so that every file is written again, and
# the controller is stopped. A trial fails when
#   - the controller does not start (allowed when both copies of a file in MAY_REFUSE are bad, which hold who may
#     sign in and what the nodes trust: there the log must name the file);
#   - anything is missing that the damaged file did not hold;
#   - something is missing and the notice at the top of the web UI does not say so;
#   - something is missing and the damaged file itself is gone after the next saves.
# "+bak" after a kind damages the second copy (.bak) in the same way.
# With both copies gone ("missing+bak") nothing is left that could be missed, so only the harm to other things counts.
# A flipped bit can leave a file that reads well and says something else; no check can see that without checksums, so
# --flips only looks for crashes, refused starts and losses beyond the file itself, and counts the rest.
#
# Linux. "unreadable" needs root and setpriv (the controller then runs without the right to ignore permissions).
import argparse, collections, concurrent.futures, hashlib, http.client, json, os, random, re, shutil, signal, ssl, subprocess, sys, tarfile, tempfile, threading, time

HERE = os.path.dirname(os.path.abspath(__file__))
E2E = HERE + "/e2e"
PW = "damage-drill-password"
CTX = ssl.create_default_context(); CTX.check_hostname = False; CTX.verify_mode = ssl.CERT_NONE

ap = argparse.ArgumentParser()
ap.add_argument("binary"); ap.add_argument("--port", type=int, default=19100); ap.add_argument("--jobs", type=int, default=min(4, os.cpu_count() or 1))
ap.add_argument("--files", default="", help="only files whose path contains this"); ap.add_argument("--kinds", default="", help="comma separated")
ap.add_argument("--quick", action="store_true"); ap.add_argument("--flips", type=int, default=0); ap.add_argument("--seed", type=int, default=int(time.time()))
ap.add_argument("--backup", action="store_true", help="restore good and damaged backups onto a fresh folder instead")
ap.add_argument("--node", action="store_true", help="damage the files of a node instead")
ap.add_argument("--folder", help="keep the filled folder here and use it again next time")
ap.add_argument("--keep", action="store_true"); ap.add_argument("--out", help="write every result as JSON here")
A = ap.parse_args()
A.binary = os.path.abspath(A.binary)
WORK = tempfile.mkdtemp(prefix="outpost-damage-")
STUB = A.port + 90

# Files that may stop the start, because going on without them would let the wrong person in or lock every node out.
MAY_REFUSE = {"users.json", "secret.key", "tls.crt", "tls.key"}
# Files whose loss needs no notice: what is fetched or measured again, and a person's own files in a project (it lists what is in the folder).
CACHES = re.compile(r"^(starts|clock|state-schema|model_use|node_events|health|nodehist|energy|scorecard|local-usage|catalog_shapes|llama_settled|placement_log|verify|kvkeys|where)\b"
                    r"|^runtime/|^releases/|\.vec$|^audit\.log|^projects/[^/]+/artifacts/|/result\.zip$|\.outpost-|^sessions\.json$|^admin\.json$")


def sha(b):
    return hashlib.sha256(b).hexdigest()


def end_servers(folder):
    """Ends the model servers a node in this folder started: without a service manager they outlive it."""
    for pid in filter(str.isdigit, os.listdir("/proc")):
        try:
            if any(a.startswith(os.fsencode(folder) + b"/llama/") for a in open(f"/proc/{pid}/cmdline", "rb").read().split(b"\0")): os.kill(int(pid), signal.SIGKILL)
        except OSError: pass


class Client:
    def __init__(self, port, cookie="", token=""):
        self.port, self.cookie, self.token = port, cookie, token

    def raw(self, method, path, body=None, headers=None):
        data = json.dumps(body).encode() if isinstance(body, (dict, list)) else body
        h = {"Content-Type": "application/json", **(headers or {})}
        if self.cookie: h["Cookie"] = self.cookie
        if self.token: h["Authorization"] = "Bearer " + self.token
        c = http.client.HTTPSConnection("127.0.0.1", self.port, context=CTX, timeout=30)
        try:
            c.request(method, path, data, h)
            r = c.getresponse(); b = r.read()
            for v in r.headers.get_all("Set-Cookie") or []:
                self.cookie = v.split(";")[0]
            return r.status, b
        finally:
            c.close()

    def ok(self, method, path, body=None, headers=None):
        code, b = self.raw(method, path, body, headers)
        if code not in (200, 201, 202):
            raise AssertionError(f"{method} {path}: {code} {b[:200]!r}")
        try:
            return json.loads(b or b"{}")
        except ValueError:
            return b

    def get(self, path):
        return self.ok("GET", path)


def until(what, fn, secs=60):
    end, last = time.time() + secs, None
    while time.time() < end:
        try:
            v = fn()
            if v: return v
        except (OSError, http.client.HTTPException, AssertionError, KeyError, IndexError, ValueError) as e:
            last = e
        time.sleep(0.05)
    raise AssertionError(f"timed out waiting for {what} (last: {last})")


RUNNING = []


class Controller:
    def __init__(self, data, port, weak=False):
        self.data, self.port, self.logpath = data, port, data + ".log"
        try: os.remove(data + "/starts.json")  # a third start within five minutes is safe mode
        except FileNotFoundError: pass
        env = {**os.environ, "OUTPOST_ANTHROPIC_URL": f"http://127.0.0.1:{STUB}", "OUTPOST_GITHUB_API": "http://127.0.0.1:1", "OUTPOST_NO_PYLIBS": "1", "OUTPOST_TEST_HF": "http://127.0.0.1:1"}
        cmd = [A.binary, "controller", "--listen", f"127.0.0.1:{port}", "--advertise", f"https://127.0.0.1:{port}", "--data", data]
        if weak:
            cmd = ["setpriv", "--bounding-set", "-dac_override,-dac_read_search"] + cmd
        self.log = open(self.logpath, "ab")
        self.p = subprocess.Popen(cmd, stdout=self.log, stderr=self.log, env=env, cwd=WORK, start_new_session=True)
        RUNNING.append(self.p)

    def up(self, secs=30):
        """True once it answers, False when it ended instead."""
        end = time.time() + secs
        while time.time() < end:
            if self.p.poll() is not None: return False
            try:
                if Client(self.port).raw("GET", "/healthz")[0] == 200: return True
            except (OSError, http.client.HTTPException): pass
            time.sleep(0.03)
        return False

    def stop(self, sig=signal.SIGTERM):
        if self.p.poll() is None:
            self.p.send_signal(sig)
            try: self.p.wait(20)
            except subprocess.TimeoutExpired: self.p.kill(); self.p.wait()
        self.log.close()

    def text(self):
        return open(self.logpath, errors="replace").read()


# ---- the folder ----
def build(data):
    shutil.copytree(E2E + "/fixtures/ctl-seed", data)
    rt, arc = data + "/runtime/linux-x64-cpu", "llama-b99999-bin-ubuntu-x64.tar.gz"
    with tarfile.open(f"{rt}/{arc}", "w:gz") as t:
        t.add(E2E + "/fake_llama_server.py", "llama-fake/llama-server", filter=lambda i: (setattr(i, "mode", 0o755), i)[1])
    m = json.load(open(rt + "/runtime.json")); b = open(f"{rt}/{arc}", "rb").read()
    m["sha256"], m["bytes"] = sha(b), len(b); json.dump(m, open(rt + "/runtime.json", "w"))
    ctl = Controller(data, A.port)
    node = None
    try:
        assert ctl.up(), "the controller did not start: " + ctl.text()[-2000:]
        c = Client(A.port)
        c.ok("POST", "/api/setup", {"password": PW})
        c.ok("POST", "/api/settings", {"anthropic_key": "sk-test-key", "default_planner": "claude", "default_cap_usd": 7, "setup_wizard_done": True})
        tok = c.ok("POST", "/api/tokens", {})["token"]
        nlog = open(WORK + "/node.log", "ab")
        node = subprocess.Popen([A.binary, "node", "--join", tok, "--data", WORK + "/node"], stdout=nlog, stderr=nlog, cwd=WORK, start_new_session=True,
                                env={**os.environ, "OUTPOST_NO_PYLIBS": "1"})
        nid = until("the node", lambda: [n["id"] for n in c.get("/api/state")["nodes"] if n.get("online")])[0]
        c.ok("POST", f"/api/nodes/{nid}/settings", {"exec_enabled": True})
        c.ok("POST", f"/api/nodes/{nid}/load", {"name": "tiny-test", "ctx": 4096})
        until("the model", lambda: [n for n in c.get("/api/state")["nodes"] if (n.get("heartbeat") or {}).get("inference_ready")])
        inv = c.ok("POST", "/api/users", {"name": "eve"})["invite"].split("/")[-1]
        Client(A.port).ok("POST", "/api/invite/" + inv, {"password": "pw of eve 1"})
        c.ok("POST", "/api/users", {"name": "sam"})
        tokens = [c.ok("POST", "/api/apitokens", {"name": n})["token"] for n in ("one", "two")]
        add_some(c, "a")
        pid = add_some(c, "b")
        t = c.ok("POST", "/api/tasks", multipart({"payload": json.dumps({"prompt": "Build a word counter", "planner": "claude", "project_id": pid})}), MP)["id"]
        t2 = c.ok("POST", "/api/tasks", multipart({"payload": json.dumps({"prompt": "Build a word counter alone", "planner": "claude"})}), MP)["id"]
        for i in (t, t2):
            until("the plan", lambda: c.get(f"/api/tasks/{i}")["status"] == "awaiting_approval")
            c.ok("POST", f"/api/tasks/{i}/approve", {})
        for i in (t, t2):
            until("the task", lambda: c.get(f"/api/tasks/{i}")["status"] == "done", 90)
        c.ok("POST", f"/api/tasks/{t2}/shares", {})
        until("chats at rest", lambda: all(not c.get("/api/chats/" + x["id"]).get("busy") for x in c.get("/api/chats?project=all")))
        for kind, meta in (("cad", {"id": "cadtest1", "title": "A box", "status": "done"}), ("generations", {"id": "imgtest1", "kind": "image", "prompt": "a hill", "items": []})):
            os.makedirs(f"{data}/{kind}/{meta['id']}", exist_ok=True)
            for f in ("meta.json", "meta.json.bak"): json.dump(meta, open(f"{data}/{kind}/{meta['id']}/{f}", "w"))
        time.sleep(2.5)  # saves that wait a moment
        node.send_signal(signal.SIGTERM); node.wait(20)
        ctl.stop()
        os.remove(ctl.logpath)
        return {"cookie": c.cookie, "tokens": tokens, "shared": t2, "gguf": sha(open(data + "/models/tiny-test/tiny.gguf", "rb").read())}
    finally:
        if node and node.poll() is None: node.kill()
        end_servers(WORK + "/node")
        if ctl.p.poll() is None: ctl.p.kill()


MP = {"Content-Type": "multipart/form-data; boundary=XX"}


def multipart(fields, files=()):
    out = b""
    for k, v in fields.items():
        out += f'--XX\r\nContent-Disposition: form-data; name="{k}"\r\n\r\n{v}\r\n'.encode()
    for n, b in files:
        out += f'--XX\r\nContent-Disposition: form-data; name="files"; filename="{n}"\r\n\r\n'.encode() + b + b"\r\n"
    return out + b"--XX--\r\n"


def add_some(c, x):
    """One of everything a person keeps, so that every file is written. Returns the project's id."""
    g = c.ok("POST", "/api/groups", {"name": "group " + x})["id"]
    c.ok("POST", "/api/memory", {"text": "Likes the letter " + x})
    c.ok("POST", "/api/templates", {"name": "saved " + x, "request": {"prompt": "do " + x}})
    c.ok("POST", "/api/skills", {"files": {"SKILL.md": f"---\nname: skill-{x}\ndescription: Use when testing {x}.\n---\nSay {x}.\n"}})
    s = c.ok("POST", "/api/stash", {"name": "stash " + x})["id"]
    c.ok("POST", f"/api/stash/{s}/resources?name={x}.md", b"# Pump\n\nThe pump warranty lasts twelve months.\n" * 20, {"Content-Type": "text/markdown"})
    c.ok("POST", "/api/connectors", {"name": "conn-" + x, "url": "http://127.0.0.1:1/" + x})
    c.ok("POST", "/api/ssh-servers", {"name": "ssh-" + x, "host": "127.0.0.1", "port": 1, "user": "admin", "auth": "password", "password": "secret of " + x})
    c.ok("POST", "/api/http-apis", {"name": "api-" + x, "kind": "gitea", "url": "https://127.0.0.1:1", "token": "token of " + x})
    c.ok("POST", "/api/apitokens", {"name": "extra " + x})
    p = c.ok("POST", "/api/projects", {"name": "project " + x})["id"]
    c.ok("POST", f"/api/projects/{p}/artifacts", multipart({}, [(x + ".txt", b"artifact " + x.encode())]), MP)
    c.raw("POST", f"/api/projects/{p}/chat", {"text": "hello project " + x})
    i = c.ok("POST", "/api/chats", {"text": "hello " + x})["id"]
    c.ok("POST", f"/api/chats/{i}/meta", {"title": "chat " + x, "group_id": g})
    return p


def view(port, keep):
    """Everything a person would miss, as {kind: {identity: contents}}."""
    c = Client(port, keep["cookie"])
    out = {}
    out["session"] = {"cookie": c.raw("GET", "/api/me")[0] == 200}
    if not out["session"]["cookie"]:
        c.cookie = ""
        out["admin password"] = {"works": c.raw("POST", "/api/login", {"password": PW})[0] == 200}
        if not out["admin password"]["works"]:
            return out
    out["admin password"] = {"works": True}
    out["eve"] = {"signs in": Client(port).raw("POST", "/api/login", {"name": "eve", "password": "pw of eve 1"})[0] == 200}
    out["token"] = {str(i): Client(port, token=t).raw("GET", "/api/state")[0] == 200 for i, t in enumerate(keep["tokens"])}
    s = c.get("/api/settings")
    out["settings"] = {"cap": s["default_cap_usd"], "claude key": s["has_anthropic_key"]}
    st = c.get("/api/state")
    out["node"] = {n["id"]: [n.get("exec_enabled")] for n in st["nodes"]}
    out["user"] = {u["id"]: [u["name"], u["role"], u["disabled"]] for u in c.get("/api/users")}
    out["memory"] = {m["id"]: m["text"] for m in c.get("/api/memory")["memories"] or []}
    out["group"] = {g["id"]: g["name"] for g in c.get("/api/groups") or []}
    out["saved task"] = {g["id"]: g["name"] for g in c.get("/api/templates") or []}
    out["skill"] = {g["id"]: g["name"] for g in c.get("/api/skills")["skills"] if not g["id"].startswith("builtin")}
    out["stash"] = {g["id"]: [g["name"], [r["name"] for r in c.get("/api/stash/" + g["id"]).get("resources") or []]] for g in c.get("/api/stash")["stashes"] or []}
    for kind, path in (("connector", "/api/connectors"), ("ssh server", "/api/ssh-servers"), ("api", "/api/http-apis")):
        d = c.get(path)
        d = d if isinstance(d, list) else next((v for v in d.values() if isinstance(v, list)), [])
        out[kind] = {x["id"]: x["name"] for x in d}
    out["project"] = {p["id"]: [p["name"], c.raw("GET", f"/api/projects/{p['id']}/artifacts")[1].count(b".txt")] for p in c.get("/api/projects")}
    out["chat"] = {}
    for x in c.get("/api/chats?project=all"):
        d = c.get("/api/chats/" + x["id"])
        out["chat"][x["id"]] = [d["title"], d.get("project_id", ""), [m.get("text") for m in d["messages"]]]
    out["task"] = {}
    for t in c.get("/api/tasks"):
        d = c.get("/api/tasks/" + t["id"])
        out["task"][t["id"]] = [d["status"], d.get("project_id", ""), sorted(f["path"] if isinstance(f, dict) else f for f in d.get("files") or [])]
    out["share link"] = {"shares": len(listof(c.get(f"/api/tasks/{keep['shared']}/shares"))) if keep["shared"] in out["task"] else 0}
    out["model"] = {m["name"]: m["status"] for m in c.get("/api/models")["models"]}
    out["3d model"] = {x["id"]: x.get("title") for x in listof(c.get("/api/cad"))}
    out["picture"] = {x["id"]: x.get("prompt") for x in listof(c.get("/api/images"))}
    # a chat with only its second copy left is told as a list of its own, to be restored or deleted (lost_chats.go)
    out["notes"] = (st.get("recovered") or []) + [f"chat {x['id']} is missing" for x in st.get("lost_chats") or []]
    return out


def listof(d):
    return d if isinstance(d, list) else next((v for v in d.values() if isinstance(v, list)), [])


# ---- the damage ----
def damage(path, kind, rnd):
    b = open(path, "rb").read(); mode = os.stat(path).st_mode
    if kind == "empty": new = b""
    elif kind == "half": new = b[:len(b) // 2]
    elif kind == "zeros": new = bytes(len(b))
    elif kind == "block":  # one bad 512-byte sector in the middle
        at = max(0, len(b) // 2 - 256); new = b[:at] + rnd.randbytes(min(512, len(b) - at)) + b[at + 512:]
    elif kind == "flip":
        x = bytearray(b); x[rnd.randrange(len(x))] ^= 1 << rnd.randrange(8); new = bytes(x)
    elif kind == "missing": os.remove(path); return None
    elif kind == "unreadable": os.chmod(path, 0); return b
    else: raise SystemExit("unknown kind " + kind)
    os.remove(path)  # .bak can be a hard link to the same file, and a bad block hits one of them: here only the file itself
    with open(path, "wb") as f: f.write(new)
    os.chmod(path, mode)
    return new


def lost(before, now):
    out = []
    for kind, items in before.items():
        if kind == "notes": continue
        for k, v in items.items():
            got = now.get(kind, {}).get(k, "(gone)")
            if got != v: out.append((kind, k, f"{str(v)[:90]} -> {str(got)[:90]}"))
    return out


# What a file holds, so that what else is missing counts as harm to others.
def owns(rel):
    top = rel.split("/")
    m = {"settings.json": ["settings"], "nodes.json": ["node"], "users.json": ["user", "eve", "admin password", "session"], "admin.json": [], "sessions.json": ["session"], "api_tokens.json": ["token"],
         "secret.key": ["settings"], "groups.json": ["group"], "templates.json": ["saved task"], "memory.json": ["memory"], "connectors.json": ["connector"], "ssh_servers.json": ["ssh server"],
         "http_apis.json": ["api"], "task_shares.json": ["share link"], "skills": ["skill"]}
    if top[0] in m: return [(k, None) for k in m[top[0]]]
    if top[0] == "chats": return [("chat", top[1].split(".")[0])]
    if top[0] == "projects": return [("project", top[1])]
    if top[0] == "tasks": return [("task", top[1]), ("share link", None)]
    if top[0] == "stash": return [("stash", top[1])]
    if top[0] == "models": return [("model", top[1])]
    if top[0] == "cad": return [("3d model", top[1])]
    if top[0] == "generations": return [("picture", top[1])]
    return []


def trial(no, rel, kind, port, keep, before):
    rnd = random.Random(f"{A.seed}/{no}")
    data = f"{WORK}/t{no}"
    subprocess.run(["cp", "-a", WORK + "/good", data], check=True)
    kind1, both, _ = kind.partition("+bak")
    bad = damage(f"{data}/{rel}", kind1, rnd)
    if both: damage(f"{data}/{rel}.bak", kind1, rnd)
    r = {"file": rel, "kind": kind, "problems": [], "lost": [], "told": [], "seed": f"{A.seed}/{no}"}
    ctl = Controller(data, port, weak=kind1 == "unreadable")
    try:
        if not ctl.up():
            r["refused"] = ctl.text()[-600:]
            named = os.path.basename(rel) in r["refused"]
            r["panic"] = "panic:" in ctl.text() or "goroutine " in ctl.text()
            if rel not in MAY_REFUSE or not both or not named or r["panic"]:
                r["problems"].append("does not start" + (" (panic)" if r["panic"] else ""))
            return r
        now = view(port, keep)
        r["told"] = now.get("notes", [])
        r["lost"] = lost(before, now)
        mine = owns(rel)
        for k, i, what in r["lost"]:
            if (k, None) not in mine and (k, i) not in mine:
                r["problems"].append(f"takes down {k} {i}: {what}")
        c = Client(port, keep["cookie"])
        if c.raw("GET", "/api/me")[0] != 200:
            c.cookie = ""; c.raw("POST", "/api/login", {"password": PW})
        try: add_some(c, "z")
        except AssertionError as e: r["problems"].append("cannot add things: " + str(e)[:200])
        time.sleep(0.2)
        if "panic" in ctl.text(): r["problems"].append("panic while running")
        ctl.stop()
        said = r["told"] or any(k == "model" and "failed" in what for k, i, what in r["lost"])  # a model says itself that its files are gone
        if kind not in ("flip", "missing+bak") and not CACHES.search(rel):
            if r["lost"] and not said: r["problems"].append("says nothing")
            if r["lost"] and bad and kind1 != "zeros" and not anywhere(data, sha(bad)): r["problems"].append("the damaged file is gone after the next save")
        return r
    except Exception as e:  # noqa: a trial that cannot be judged is a failure
        r["problems"].append(f"{type(e).__name__}: {str(e)[:300]}")
        return r
    finally:
        ctl.stop(signal.SIGKILL)
        if A.keep and r["problems"]: r["folder"] = data
        else: shutil.rmtree(data, ignore_errors=True)
        r["log"] = [l for l in ctl.text().splitlines() if os.path.basename(rel) in l][:3]
        if not A.keep: os.remove(ctl.logpath)


# ---- a node's files ----
def node_trial(no, rel, kind, port, keep, before):
    """The node must come back online with its model loaded, from a file that is whole; one damaged file may cost a download."""
    rnd = random.Random(f"{A.seed}/{no}")
    data, nd = f"{WORK}/t{no}", f"{WORK}/n{no}"
    subprocess.run(["cp", "-a", WORK + "/good", data], check=True)
    subprocess.run(["cp", "-a", WORK + "/node", nd], check=True)
    for f in ("node.json", "node.json.bak"):
        if not os.path.exists(f"{nd}/{f}"): continue
        s = open(f"{nd}/{f}").read(); open(f"{nd}/{f}", "w").write(s.replace(f":{A.port}", f":{port}"))
    for f in ("current.json", "current.json.bak"):  # it names the program by its full path
        if not os.path.exists(f"{nd}/llama/{f}"): continue
        s = open(f"{nd}/llama/{f}").read(); open(f"{nd}/llama/{f}", "w").write(re.sub(r'"/[^"]*/node/llama/', f'"{nd}/llama/', s))
    r = {"file": rel, "kind": kind, "problems": [], "lost": [], "told": [], "seed": f"{A.seed}/{no}"}
    ctl = Controller(data, port); node = None
    kind1, both, _ = kind.partition("+bak")
    try:
        assert ctl.up(), "controller: " + ctl.text()[-500:]
        c = Client(port, keep["cookie"])
        damage(f"{nd}/{rel}", kind1, rnd)
        if both: damage(f"{nd}/{rel}.bak", kind1, rnd)
        log = open(nd + ".log", "ab"); t0 = time.time()
        cmd = [A.binary, "node", "--data", nd]
        if kind1 == "unreadable": cmd = ["setpriv", "--bounding-set", "-dac_override,-dac_read_search"] + cmd
        node = subprocess.Popen(cmd, stdout=log, stderr=log, cwd=WORK, start_new_session=True, env={**os.environ, "OUTPOST_NO_PYLIBS": "1"})
        RUNNING.append(node)
        me = lambda: c.get("/api/state")["nodes"][0]
        ready = lambda: (me().get("heartbeat") or {}).get("inference_ready")
        text = lambda: open(nd + ".log", errors="replace").read()

        def wait(fn, secs):
            try: return until("x", lambda: node.poll() is not None or fn(), secs) and node.poll() is None
            except AssertionError: return False
        if not wait(lambda: me().get("online"), 15):
            r["refused"] = text()[-500:]
            if rel != "node.json" or not both or "node.json" not in r["refused"]: r["problems"].append("does not come online: " + r["refused"][-250:])
            return r
        r["online"] = round(time.time() - t0, 1)
        if not wait(ready, 6):
            r["lost"].append(("node", "model", "not loaded again by itself"))
            for _ in range(2):  # the first may only find out that llama.cpp or the model is damaged
                code, b = c.raw("POST", f"/api/nodes/{me()['id']}/load", {"name": "tiny-test", "ctx": 4096})
                if wait(ready, 8): break
            else: r["problems"].append(f"the model does not load any more ({code}): " + text()[-400:])
        d = nd + "/models/tiny-test/"
        if not r["problems"]:
            if sha(open(d + "tiny.gguf", "rb").read()) != keep["gguf"]: r["problems"].append("serves a damaged model file")
        if "panic:" in text(): r["problems"].append("panic")
        return r
    except Exception as e:  # noqa: a trial that cannot be judged is a failure
        r["problems"].append(f"{type(e).__name__}: {str(e)[:300]}")
        return r
    finally:
        if node and node.poll() is None:
            node.terminate()
            try: node.wait(15)
            except subprocess.TimeoutExpired: node.kill(); node.wait()
        end_servers(nd)
        ctl.stop(signal.SIGKILL)
        r["log"] = [l for l in open(nd + ".log", errors="replace").read().splitlines() if "damaged" in l or os.path.basename(rel) in l][:4] if node else []
        if not (A.keep and r["problems"]):
            for d in (data, nd): shutil.rmtree(d, ignore_errors=True)


def anywhere(data, want):
    for root, dirs, files in os.walk(data):
        dirs[:] = [d for d in dirs if d not in ("agent", "runtime")]
        for f in files:
            p = os.path.join(root, f)
            try:
                if os.path.getsize(p) < 10 << 20 and sha(open(p, "rb").read()) == want: return True
            except OSError: pass
    return False


# ---- backups ----
def backups(keep, before):
    """Restores a backup of the folder, whole and damaged, onto fresh folders. Returns what went wrong."""
    bad, good = [], WORK + "/good"
    os.makedirs(good + "/pictures-filler")
    with open(good + "/pictures-filler/big.bin", "wb") as f: f.write(random.Random(1).randbytes(5 << 20))  # several chunks, so that there is a middle
    ctl = Controller(good, A.port); assert ctl.up(), ctl.text()
    c = Client(A.port, keep["cookie"])
    code, b = c.raw("POST", "/api/backup", {"passphrase": "correct horse"}); assert code == 200, b[:200]
    ctl.stop(signal.SIGKILL)
    files = {"whole": b, "cut to 60%": b[:len(b) * 6 // 10], "last byte missing": b[:-1], "one bit in the middle": b[:len(b) // 2] + bytes([b[len(b) // 2] ^ 1]) + b[len(b) // 2 + 1:], "one bit near the start": b[:300] + bytes([b[300] ^ 1]) + b[301:], "empty": b""}

    def restore(name, *more, pw="correct horse"):
        n = len(os.listdir(WORK)); f, d = f"{WORK}/b{n}.opb", f"{WORK}/r{n}"
        open(f, "wb").write(files[name])
        p = subprocess.run([A.binary, "install", "controller", "--no-service", "--data", d, "--restore", f, *more], capture_output=True, text=True, env={**os.environ, "OUTPOST_BACKUP_PASSPHRASE": pw})
        left = os.listdir(d) if os.path.isdir(d) else []
        print(f"  {name} {' '.join(more)}{'(wrong passphrase)' if pw != 'correct horse' else ''}: exit {p.returncode}: " + (p.stdout + p.stderr).strip().replace("\n", " ")[:420])
        return p.returncode, p.stdout + p.stderr, d, left

    def compare(d):
        ctl = Controller(d, A.port); assert ctl.up(), ctl.text()[-600:]
        try: return [x for x in lost(before, view(A.port, keep)) if x[0] != "model"]  # model files are not in a normal backup
        finally: ctl.stop()

    def check(ok, what):
        if not ok: bad.append(what); print("BAD ", what)
    code, out, d, _ = restore("whole")
    gone = compare(d)
    check(code == 0 and not gone, f"a whole backup does not bring everything back: {gone[:5]}")
    code, out, d, left = restore("whole", pw="wrong horse 1")
    check(code != 0 and "wrong passphrase" in out and not left, "a wrong passphrase")
    for name in ("cut to 60%", "one bit in the middle", "last byte missing"):
        code, out, d, left = restore(name)
        check(code != 0 and "passphrase is right" in out and not left, f"{name}: must be refused, with nothing left behind: {left}")
        code, out, d, left = restore(name, "--partial")
        check(code == 0 and "NOT everything" in out, f"{name}: --partial")
        gone = {x[0] for x in compare(d)}
        check(not gone & {"admin password", "eve", "token", "settings", "node", "user", "memory", "group", "chat"}, f"{name}: --partial lost {gone}")
    for name in ("one bit near the start", "empty"):
        code, out, d, left = restore(name, "--partial")
        check(code != 0 and not left, f"{name}: nothing can be restored, and nothing may be left: {left}")
    if os.geteuid() == 0 and shutil.which("setpriv"):  # one file that cannot be read must not cost the backup
        chat = sorted(os.listdir(good + "/chats"))[0]
        os.chmod(f"{good}/chats/{chat}", 0)
        ctl = Controller(good, A.port, weak=True); assert ctl.up(), ctl.text()
        os.chmod(f"{good}/chats/{chat}", 0)  # the start may have put it back from its second copy
        code, files["one unreadable file"] = c.raw("POST", "/api/backup", {"passphrase": "correct horse"})
        notes = " ".join(c.get("/api/state").get("recovered") or [])
        ctl.stop()
        check(code == 200 and chat in notes, f"an unreadable file: HTTP {code}, notices: {notes}")
        code, out, d, left = restore("one unreadable file")
        check(code == 0 and not [x for x in compare(d) if f"{x[1]}.json" != chat], f"the backup without it does not restore: {out[-200:]}{compare(d)}")
    return bad


def main():
    stub = subprocess.Popen([sys.executable, E2E + "/mock_claude.py", str(STUB)], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    failed = 1
    try:
        t0 = time.time()
        if A.folder and os.path.exists(A.folder + "/keep.json"):
            subprocess.run(["cp", "-a", A.folder + "/good", A.folder + "/node", WORK], check=True); keep = json.load(open(A.folder + "/keep.json"))
        else:
            keep = build(WORK + "/good")
            if A.folder:
                os.makedirs(A.folder); subprocess.run(["cp", "-a", WORK + "/good", WORK + "/node", A.folder], check=True); json.dump(keep, open(A.folder + "/keep.json", "w"))
        good = Controller(WORK + "/good", A.port)
        assert good.up(), good.text()[-2000:]
        before = view(A.port, keep)
        good.stop(); os.remove(good.logpath)
        for k, v in before.items():
            if k != "notes" and not v: print("note: nothing of kind", k, "in the folder")
        assert not before["notes"], before["notes"]
        if A.backup:
            bad = backups(keep, before)
            print("damage drill, backups: " + ("FAILED" if bad else "ok"))
            return 1 if bad else 0
        files = []
        base = WORK + ("/node" if A.node else "/good")
        for root, dirs, fs in os.walk(base):
            rel = os.path.relpath(root, base)
            dirs[:] = [d for d in dirs if d not in ("agent", "repo", "rounds", "work")]
            files += [os.path.normpath(os.path.join(rel, f)) for f in fs if not f.endswith((".bak", ".lock")) and os.path.getsize(os.path.join(root, f)) > 0]
        files = sorted(f for f in files if A.files in f)
        print(f"[{time.time() - t0:.0f}s] folder ready: {len(files)} files")
        kinds = ["empty", "half", "zeros", "block", "missing"]
        if os.geteuid() == 0 and shutil.which("setpriv"): kinds.append("unreadable")
        kinds += ["half+bak", "missing+bak"]
        if A.quick: kinds = ["zeros", "missing", "half+bak"]
        if A.kinds: kinds = A.kinds.split(",")
        work = [(f, k) for f in files for k in kinds if not k.endswith("+bak") or os.path.exists(f"{base}/{f}.bak")]
        if A.flips:
            rnd = random.Random(A.seed)
            small = [f for f in files if not f.startswith("runtime/") and not f.endswith((".gguf", ".log"))]
            work = [(rnd.choice(small), "flip") for _ in range(A.flips)]
        ports = [A.port + 1 + i for i in range(A.jobs)]
        lock, results = threading.Lock(), []

        def one(x):
            no, (rel, kind) = x
            with lock: port = ports.pop()
            try: return (node_trial if A.node else trial)(no, rel, kind, port, keep, before)
            finally:
                with lock: ports.append(port)
        with concurrent.futures.ThreadPoolExecutor(A.jobs) as ex:
            for r in ex.map(one, enumerate(work)):
                results.append(r)
                if r["problems"]: print(f"BAD  {r['file']} ({r['kind']}): " + "; ".join(r["problems"])[:600], flush=True)
        if A.out: json.dump(results, open(A.out, "w"), indent=1)
        n = collections.Counter()
        for r in results:
            n["refused" if "refused" in r else "lost something" if r["lost"] else "nothing lost"] += 1
        bad = [r for r in results if r["problems"]]
        print(f"[{time.time() - t0:.0f}s] {len(results)} trials, seed {A.seed}: " + ", ".join(f"{v} {k}" for k, v in n.items()) + f"; {len(bad)} with problems")
        print("damage drill: " + ("FAILED" if bad else "ok"))
        failed = 1 if bad else 0
    finally:
        stub.terminate()
        for p in RUNNING:
            if p.poll() is None: p.kill()
        if A.keep: print("kept: " + WORK)
        else: shutil.rmtree(WORK, ignore_errors=True)
    return failed


sys.exit(main())
