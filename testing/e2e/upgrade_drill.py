# Upgrade and rollback drill across real releases, through the API (no browser).
#
# For each old release: download its published linux-amd64 binary, start it as a controller and a node on
# 127.0.0.1 (ports 18470/18471, so it runs beside the stub rig), fill it with an admin password, settings, a
# second user, an API token, a saved Claude key, chats, a project, a group and memory; then upload the binary
# built from this tree (stamped as the next minor version), update the controller and the node to it, roll both
# back, and update again. After every step it checks that what was there before is still there: the same
# settings, accounts, tokens, chats and their messages, projects, groups, memory, node id and TLS fingerprint,
# that sessions, the API token and both passwords still sign in, and that the Claude key still decrypts (the
# stub Claude refuses any other key). Data written by the new version must also survive the rollback.
# After every restart two browsers are still signed in and one that signed out stays out, a join code from before the
# restart is refused, and a new computer joins with a new code, which works once. A finished task keeps its files and
# one that waits for approval still waits. What only newer versions have is set up on the new one before the rollback:
# the controller's own certificate authority and a linked Telegram account (stood in for here). The older version must
# run on the certificate the authority issued, and after the next update the authority and the link are still there.
# At the end the controller is stopped, and killed, and started again.
#
#   python3 testing/e2e/upgrade_drill.py                       # 1.0.0, 1.0.19, 1.3.18, 1.5.0 and the newest release
#   python3 testing/e2e/upgrade_drill.py 1.5.0 latest          # just these
#   OUTPOST_DRILL_NEW=/path/outpost python3 testing/e2e/upgrade_drill.py   # test a given build instead of this tree
#
# Releases come from GitHub (api.github.com, GITHUB_TOKEN used when set) and are cached in testing/e2e/run-drill/cache.
# State is in testing/e2e/run-drill/<version>/ and is kept after a failure; each run starts it fresh.
# Needs Linux amd64, Go and Python 3. About 3 minutes per release. Runs nightly in .github/workflows/upgrade-drill.yml.
import base64, hashlib, http.cookiejar, json, os, re, shutil, signal, ssl, subprocess, sys, tempfile, threading, time, urllib.parse, urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.abspath(HERE + "/../..")
RUN = os.environ.get("OUTPOST_DRILL_DIR", HERE + "/run-drill")
REPO = os.environ.get("OUTPOST_DRILL_REPO", "outpost-mp/outpost")
CPORT, CLAUDE_PORT, TG_PORT = 18470, 18702, 18703
U = f"https://127.0.0.1:{CPORT}"
PW, PW2 = "drill-admin-password", "drill-user-password"
DEFAULT_FROM = ["1.0.0", "1.0.19", "1.3.18", "1.5.0", "latest"]
ctx = ssl.create_default_context(); ctx.check_hostname = False; ctx.verify_mode = ssl.CERT_NONE

class Fail(Exception):
    pass

def check(cond, msg):
    if not cond:
        raise Fail(msg)

# ---- HTTP ----

class Api:
    def __init__(self, token=None):
        self.token = token
        self.op = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()), urllib.request.HTTPSHandler(context=ctx))
    def raw(self, method, path, body=None, data=None, headers=None, timeout=60):
        h = {"Content-Type": "application/json", **(headers or {})}
        if self.token:
            h["Authorization"] = "Bearer " + self.token
        req = urllib.request.Request(U + path, data if data is not None else (json.dumps(body).encode() if body is not None else None), method=method, headers=h)
        try:
            with self.op.open(req, timeout=timeout) as r:
                return r.status, r.read()
        except urllib.error.HTTPError as e:
            return e.code, e.read()
    def call(self, method, path, body=None, **kw):
        st, b = self.raw(method, path, body, **kw)
        if st >= 300:
            raise Fail(f"{method} {path}: {st} {b.decode(errors='replace')[:300]}")
        return json.loads(b) if b else {}
    def has(self, method, path):
        # A route the old version does not have falls through to the UI's catch-all or answers 404/405.
        st, b = self.raw(method, path, {} if method == "POST" else None)
        return st not in (404, 405) and not b.lstrip().startswith(b"<")

def until(what, fn, secs=120):
    end, last = time.time() + secs, None
    while time.time() < end:
        try:
            v = fn()
            if v:
                return v
        except Exception as e:
            last = e
        time.sleep(1)
    raise Fail(f"timed out waiting for {what}" + (f" (last error: {last})" if last else ""))

# ---- binaries ----

def gh_get(path, accept="application/vnd.github+json"):
    h = {"Accept": accept, "User-Agent": "outpost-upgrade-drill"}
    if os.environ.get("GITHUB_TOKEN"):
        h["Authorization"] = "Bearer " + os.environ["GITHUB_TOKEN"]
    with urllib.request.urlopen(urllib.request.Request("https://api.github.com/" + path, headers=h), timeout=300) as r:
        return r.read()

def resolve(v):
    if v != "latest":
        return v.lstrip("v")
    return json.loads(gh_get(f"repos/{REPO}/releases/latest"))["tag_name"].lstrip("v")

def release_binary(v):
    dst = f"{RUN}/cache/outpost-{v}-linux-amd64"
    if os.path.exists(dst):
        return dst
    os.makedirs(os.path.dirname(dst), exist_ok=True)
    rel = json.loads(gh_get(f"repos/{REPO}/releases/tags/v{v}"))
    asset = next((a for a in rel["assets"] if a["name"] == "outpost-linux-amd64"), None)
    check(asset, f"release v{v} has no outpost-linux-amd64")
    sums = next((a for a in rel["assets"] if a["name"] == "SHA256SUMS"), None)
    b = gh_get(f"repos/{REPO}/releases/assets/{asset['id']}", "application/octet-stream")
    if sums:
        want = [l.split()[0] for l in gh_get(f"repos/{REPO}/releases/assets/{sums['id']}", "application/octet-stream").decode().splitlines() if l.strip().endswith("outpost-linux-amd64")]
        check(want and hashlib.sha256(b).hexdigest() == want[0], f"v{v} outpost-linux-amd64 does not match SHA256SUMS")
    open(dst + ".part", "wb").write(b); os.chmod(dst + ".part", 0o755); os.rename(dst + ".part", dst)
    return dst

def next_minor(vs):
    hi = max((tuple(int(x) for x in v.split("-")[0].split(".")) for v in vs))
    return f"{hi[0]}.{hi[1] + 1}.0"

def build_new(version):
    """Build this tree as a release would be (no e2e tag), with const Version stamped through a build overlay."""
    out = f"{RUN}/cache/outpost-new-{version}"
    proto = ROOT + "/cmd/outpost/proto.go"
    src = open(proto).read()
    stamped, n = re.subn(r'(?m)^const Version = ".*"$', f'const Version = "{version}"', src)
    check(n == 1, "const Version not found in proto.go")
    tmp = tempfile.mkdtemp()
    open(tmp + "/proto.go", "w").write(stamped)
    json.dump({"Replace": {proto: tmp + "/proto.go"}}, open(tmp + "/overlay.json", "w"))
    env = dict(os.environ, CGO_ENABLED="0", GOOS="linux", GOARCH="amd64")
    subprocess.run(["go", "build", "-trimpath", "-overlay", tmp + "/overlay.json", "-o", out, "./cmd/outpost"], cwd=ROOT, env=env, check=True)
    shutil.rmtree(tmp)
    return out

def stub_runtime(D):
    """The stub llama.cpp archive, packed from fake_llama_server.py as run.sh does, so the two never drift apart."""
    import tarfile
    rt = f"{D}/ctl/runtime/linux-x64-cpu"; arc = "llama-b99999-bin-ubuntu-x64.tar.gz"
    os.makedirs(rt + "/../../pack/llama-fake", exist_ok=True)
    srv = os.path.abspath(rt + "/../../pack/llama-fake/llama-server")
    shutil.copy(HERE + "/fake_llama_server.py", srv); os.chmod(srv, 0o755)
    with tarfile.open(f"{rt}/{arc}", "w:gz") as t:
        t.add(srv, "llama-fake/llama-server")
    m = json.load(open(f"{HERE}/fixtures/ctl-seed/runtime/linux-x64-cpu/runtime.json"))
    b = open(f"{rt}/{arc}", "rb").read()
    m["sha256"], m["bytes"] = hashlib.sha256(b).hexdigest(), len(b)
    json.dump(m, open(rt + "/runtime.json", "w"))

# ---- what only newer versions have ----

TG_TOKEN, TG_PHONE = "123456789:AAdrillStandInTokenForTheRig_0123456", 4242
tg_sent, tg_updates, tg_asked, tg_lock = [], [], [], threading.Condition()

class Telegram(BaseHTTPRequestHandler):
    """Enough of Telegram's bot API for connecting, linking and a test message (messaging.py has the whole of it)."""
    protocol_version = "HTTP/1.1"
    def do_POST(self):
        _, tok, method = self.path.split("/")
        body = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)) or b"{}")
        res = True
        if tok != "bot" + TG_TOKEN:
            return self.reply(401, {"ok": False, "error_code": 401, "description": "Unauthorized"})
        if method == "getMe":
            res = {"id": 123456789, "username": "example_outpost_bot"}
        elif method == "getUpdates":
            with tg_lock:
                tg_asked.append(body["offset"])
                tg_lock.wait_for(lambda: any(u["update_id"] >= body["offset"] for u in tg_updates), timeout=3)
                res = [u for u in tg_updates if u["update_id"] >= body["offset"]]
        elif method == "sendMessage":
            with tg_lock:
                tg_sent.append(body.get("text", ""))
                res = {"message_id": len(tg_sent)}
        self.reply(200, {"ok": True, "result": res})
    def reply(self, code, v):
        b = json.dumps(v).encode()
        try:
            self.send_response(code); self.send_header("Content-Length", str(len(b))); self.end_headers(); self.wfile.write(b)
        except OSError:
            pass
    def log_message(self, *a):
        pass

def tg_say(text):
    with tg_lock:
        tg_updates.append({"update_id": 1000 + len(tg_updates), "message": {"message_id": 9000 + len(tg_updates), "date": int(time.time()), "text": text,
                           "from": {"id": TG_PHONE, "first_name": "Dana"}, "chat": {"id": TG_PHONE, "type": "private"}}})
        tg_lock.notify_all()

def telegram(a):
    return next(x for x in a.call("GET", "/api/messaging")["apps"] if x["id"] == "telegram")

def trusted(ca):
    """A program that checks certificates the usual way, with nothing but this authority."""
    with urllib.request.urlopen(U + "/api/setup", context=ssl.create_default_context(cadata=ca), timeout=10) as r:
        return r.status == 200

def new_features(a, st, nid, pid):
    """Sets up on the new version what older ones do not have, as far as this build has it. Returns what to keep."""
    made = {}
    # A project's own settings. Releases without them must leave them in project.json.
    want = {"setup_command": "echo setup", "monthly_cap_usd": 7, "claude_model": "claude-sonnet-5-6"}
    a.call("POST", f"/api/projects/{pid}", want)
    have = project_settings(a, pid)
    if all(have.get(k) == v for k, v in want.items()):
        made["project"] = (pid, want)
    if a.has("GET", "/api/messaging"):
        a.call("POST", "/api/messaging/telegram/bot", {"token": TG_TOKEN})
        code = a.call("POST", "/api/messaging/telegram/link", {})
        code = next(x for x in code["apps"] if x["id"] == "telegram")["pending"]["code"]
        tg_say("/start " + code)
        ext = until("the bot to get the code", lambda: (telegram(a).get("pending") or {}).get("ext"), 60)
        a.call("POST", "/api/messaging/telegram/confirm", {"yes": True, "ext": ext})
        until("the welcome message", lambda: any("Linked to Outpost" in t for t in tg_sent), 60)
        made["telegram"] = telegram(a)["me"]["handle" if "handle" in telegram(a)["me"] else "name"]
    if a.has("POST", "/api/tls/authority"):
        before = a.call("GET", "/api/tls")["fingerprint"]
        a.call("POST", "/api/tls/authority", {"names": ["127.0.0.1", "localhost"]})
        check(a.call("GET", "/api/tls")["fingerprint"] != before, "the authority issued no new certificate")
        until("the node to take the new certificate", lambda: not a.call("GET", "/api/tls").get("needs_repin"), 90)
        st_, ca = a.raw("GET", "/api/tls/authority.crt")
        check(st_ == 200, f"the authority's certificate cannot be downloaded ({st_})")
        made["ca"] = ca.decode()
        check(trusted(made["ca"]), "the issued certificate is refused with the authority's file")
    return made

def project_settings(a, pid):
    return next(p for p in a.call("GET", "/api/projects") if p["id"] == pid)

def check_new_files(dir):
    """Hashes of the files only newer versions write; an older version must leave them alone."""
    out = {}
    for f in ("ca.crt", "ca.key"):
        if os.path.exists(f"{dir}/ctl/{f}"):
            out[f] = hashlib.sha256(open(f"{dir}/ctl/{f}", "rb").read()).hexdigest()
    if os.path.exists(f"{dir}/ctl/messaging.json"):  # its cursor moves while the bot runs
        m = json.load(open(f"{dir}/ctl/messaging.json"))
        out["messaging.json"] = json.dumps([{k: b.get(k) for k in ("token_enc", "id", "name")} for b in m["bots"].values()] +
                                           [{k: l.get(k) for k in ("app", "user", "ext", "to", "linked")} for l in m["links"]], sort_keys=True)
    return out

def features_back(a, st, made):
    """After the next update: the link still works, without old messages handled twice."""
    if "project" in made:
        pid, want = made["project"]
        have = project_settings(a, pid)
        check(all(have.get(k) == v for k, v in want.items()), f"the project's settings did not come through the rollback: {[have.get(k) for k in want]}")
    if "telegram" in made:
        until("the bot connected again", lambda: telegram(a).get("connected") and not telegram(a).get("error") and telegram(a).get("me"), 90)
        n = len(tg_sent)
        a.call("POST", "/api/messaging/telegram/test", {})
        check(any("Test message" in t for t in tg_sent[n:]), "no test message to the linked account after the next update")
        check(sum("Linked to Outpost" in t for t in tg_sent) == 1, "a message from before the rollback was handled again")
    if "ca" in made:
        check(a.raw("GET", "/api/tls/authority.crt")[1].decode() == made["ca"], "the authority changed across the rollback")
        check(trusted(made["ca"]), "after the next update the certificate is refused with the authority's file")

# ---- processes ----

procs = []

def spawn(args, log, cwd, peer_port="18471"):
    env = dict(os.environ, OUTPOST_ANTHROPIC_URL=f"http://127.0.0.1:{CLAUDE_PORT}", OUTPOST_GITHUB_API="http://127.0.0.1:1",
               OUTPOST_NO_PYLIBS="1", OUTPOST_PEER_PORT=peer_port,
               OUTPOST_TELEGRAM_URL=f"http://127.0.0.1:{TG_PORT}")
    p = subprocess.Popen(args, stdout=open(log, "a"), stderr=subprocess.STDOUT, cwd=cwd, env=env, start_new_session=True)
    procs.append(p)
    return p

def pids(folder):
    """The Outpost processes that use this data folder: an update or a rollback restarts into new ones."""
    for pid in filter(str.isdigit, os.listdir("/proc")):
        try: cmd = open(f"/proc/{pid}/cmdline", "rb").read().split(b"\0")
        except OSError: continue
        if folder.encode() in cmd and (b"controller" in cmd or b"node" in cmd):
            yield int(pid)

def end(folder, sig):
    """Sends the signal to them and waits until they are gone."""
    for pid in pids(folder):
        try: os.kill(pid, sig)
        except ProcessLookupError: pass
    def gone():
        for p in procs: p.poll()
        return not list(pids(folder))
    until("the end of the processes on " + folder, gone, 60)

def stop_all():
    for p in procs:
        try: os.killpg(p.pid, signal.SIGTERM)
        except Exception: pass
    for p in procs:
        try: p.wait(10)
        except Exception:
            try: os.killpg(p.pid, signal.SIGKILL)
            except Exception: pass
    procs.clear()
    # updates and rollbacks restart into new processes in the same session group, which killpg reaches; a
    # relaunch that left its group is found by its data folder
    for pid in os.listdir("/proc"):
        if not pid.isdigit(): continue
        try: cmd = open(f"/proc/{pid}/cmdline", "rb").read().split(b"\0")
        except Exception: continue
        if any(RUN.encode() in a for a in cmd) and (b"controller" in cmd or b"node" in cmd):
            try: os.kill(int(pid), signal.SIGKILL)
            except Exception: pass

# ---- one drill ----

def idle(a, what):
    # a chat answer is followed by small jobs (title, summary); a node with a running job refuses an update
    until("no running jobs before " + what, lambda: not [j for j in a.call("GET", "/api/state").get("jobs", []) if j.get("status") in ("running", "dispatched", "queued")], 120)

def version_of(a):
    return a.call("GET", "/api/state").get("version")

def login(a, name=None, pw=PW):
    body = {"password": pw}
    if name:
        body["name"] = name
    return a.call("POST", "/api/login", body)

def new_task(a, prompt, **more):
    tid = a.call("POST", "/api/tasks", {"prompt": prompt, "planner": "claude", "cap_usd": 1, **more})["id"]
    until("Claude's plan", lambda: a.call("GET", f"/api/tasks/{tid}")["status"] == "awaiting_approval", 120)
    return tid

def task(a, tid):
    """What must stay the same of a task: its state, project, and every finished file."""
    t = a.call("GET", f"/api/tasks/{tid}")
    files = {}
    for f in t.get("files") or []:
        path = f["path"] if isinstance(f, dict) else f
        st, b = a.raw("GET", f"/api/tasks/{tid}/file?path={urllib.parse.quote(path)}")
        files[path] = hashlib.sha256(b).hexdigest() if st == 200 else st
    return {"status": t["status"], "prompt": t.get("prompt"), "project": t.get("project_id"), "files": files}

def join_status(code):
    """What the controller answers a computer that comes with this code."""
    secret = json.loads(base64.urlsafe_b64decode(code + "=" * (-len(code) % 4)))["s"]
    return Api().raw("POST", "/v1/node/join", {"secret": secret, "hostname": "drill-late"})[0]

def newcomer(a, D, label):
    """A computer that was never here joins with a new code, runs a command, and leaves again."""
    folder = D + "/newnode"
    shutil.rmtree(folder, ignore_errors=True); os.makedirs(folder)
    known = set(ids(a.call("GET", "/api/state")["nodes"]))
    code = a.call("POST", "/api/tokens", {})["token"]
    spawn([D + "/outpost", "node", "--join", code, "--data", folder], D + "/newnode.log", D, "18472")
    n = until(f"a new computer to join ({label})", lambda: [n for n in a.call("GET", "/api/state")["nodes"] if n["id"] not in known and n.get("online")], 90)[0]
    check(join_status(code) == 403, f"{label}: a used join code worked a second time")
    a.call("POST", f"/api/nodes/{n['id']}/settings", {"exec_enabled": True})
    job = until("the new node to take a command", lambda: a.call("POST", f"/api/nodes/{n['id']}/jobs", {"command": "echo joined"}), 30)["job_id"]
    def ended():
        j = a.call("GET", "/api/jobs/" + job)
        return j["status"] not in ("queued", "dispatched", "running") and j
    j = until("the command on the new node", ended, 60)
    check(j["status"] == "succeeded" and "joined" in json.dumps(j["result"]), f"{label}: the new node's command: {json.dumps(j)[:300]}")
    a.call("DELETE", f"/api/nodes/{n['id']}")
    end(folder, signal.SIGKILL)

def ids(items, key="id"):
    return sorted(str(i[key]) for i in items)

def msgs(a, cid):
    return [(m.get("role"), m.get("text") or m.get("content")) for m in a.call("GET", f"/api/chats/{cid}").get("messages", [])]

def chat(a, text):
    c = a.call("POST", "/api/chats", {"text": text})
    cid = c["id"]
    def answered():
        ms = a.call("GET", f"/api/chats/{cid}").get("messages", [])
        done = len(ms) >= 2 and (ms[-1].get("text") or ms[-1].get("content"))
        return ms if done else None
    ms = until(f"an answer in chat '{text}'", answered, 120)
    last = ms[-1].get("text") or ms[-1].get("content") or ""
    return cid, last

def planned(a, label):
    """The saved Claude key still works: one small task planned by Claude (the stub refuses any other key), deleted again."""
    tid = a.call("POST", "/api/tasks", {"prompt": f"Build a word counter CLI ({label}).", "planner": "claude", "cap_usd": 1})["id"]
    def ended():
        t = a.call("GET", f"/api/tasks/{tid}")
        return t if t["status"] not in ("planning", "queued") else None
    t = until(f"Claude's plan ({label})", ended, 120)
    check(t["status"] == "awaiting_approval", f"{label}: Claude did not plan the task: {t['status']} {t.get('error') or ''}")
    a.call("POST", f"/api/tasks/{tid}/cancel", {})
    a.call("DELETE", f"/api/tasks/{tid}")

# What the settings page shows for what the drill set; the rest of the view is status (counts, lockouts, prices).
VIEW_SETTINGS = ("has_anthropic_key", "anthropic_key_hint", "default_cap_usd", "default_planner", "github_updates")

def snapshot(a, st):
    s = {}
    # settings.json as stored: every key an older version wrote must keep its value (encrypted keys included)
    s["settings"] = json.load(open(st["dir"] + "/ctl/settings.json"))
    view = a.call("GET", "/api/settings")
    s["settings"].update({"view." + k: view.get(k) for k in VIEW_SETTINGS if k in view})
    s["chats"] = {c: msgs(a, c) for c in ids(a.call("GET", "/api/chats?project=all"))}
    s["projects"] = [p for p in ids(a.call("GET", "/api/projects")) if p != "inbox"]  # the Inbox is not stored; 1.0.0 has none
    s["tasks"] = {t: task(a, t) for t in ids(a.call("GET", "/api/tasks"))}
    s["groups"] = ids(a.call("GET", "/api/groups"))
    s["memory"] = ids(a.call("GET", "/api/memory")["memories"])
    s["apitokens"] = ids(a.call("GET", "/api/apitokens") if isinstance(a.call("GET", "/api/apitokens"), list) else a.call("GET", "/api/apitokens").get("tokens", []))
    if st.get("users"):
        us = a.call("GET", "/api/users")
        us = us if isinstance(us, list) else us.get("users", [])
        s["users"] = sorted((u["name"], u["role"]) for u in us)
    s["stored_secrets"] = stored_secrets(st["dir"] + "/ctl")
    for path in ("/api/ssh-servers", "/api/http-apis"):
        if st.get(path):
            r = a.call("GET", path)
            items = r if isinstance(r, list) else next((v for v in r.values() if isinstance(v, list)), [])
            s[path] = sorted(json.dumps({k: v for k, v in i.items() if k in ("id", "name", "host", "user", "auth", "public_key", "kind", "url", "base_url", "header_name")}, sort_keys=True) for i in items)
    tls = a.call("GET", "/api/tls")
    s["fingerprint"] = tls.get("fingerprint") or tls.get("sha256")
    nodes = a.call("GET", "/api/state")["nodes"]
    s["nodes"] = sorted((n["id"], n.get("name", "")) for n in nodes)
    return s

SECRET_KEY = re.compile(r"(enc|hash|key|salt|secret|fingerprint)$", re.I)

def stored_secrets(ctl):
    """Every encrypted secret, password hash and key kept in the controller's top-level state files, by file and
    path (list items by their id): an update or rollback must not drop or re-encrypt any of them."""
    out = {}
    def walk(f, path, v):
        if isinstance(v, dict):
            for k, w in v.items():
                if isinstance(w, str) and w and SECRET_KEY.search(k):
                    out[f"{f}:{path}{k}"] = w
                else:
                    walk(f, f"{path}{k}.", w)
        elif isinstance(v, list):
            for i, w in enumerate(v):
                walk(f, f"{path}{w.get('id', i) if isinstance(w, dict) else i}.", w)
    for f in sorted(os.listdir(ctl)):
        if f.endswith(".json") and not f.endswith(".bak"):
            try: walk(f, "", json.load(open(f"{ctl}/{f}")))
            except Exception: pass
    out.update(check_new_files(os.path.dirname(ctl)))
    for f in ("secret.key", "tls.crt", "tls.key"):
        out[f] = hashlib.sha256(open(f"{ctl}/{f}", "rb").read()).hexdigest()
    return out

def compare(before, after, step, allow_settings=()):
    probs = []
    for k, v in before.items():
        w = after.get(k)
        if k == "settings":
            for sk, sv in v.items():
                if sk in allow_settings: continue
                if sk not in w:
                    probs.append(f"setting {sk} gone (was {sv!r})")
                elif w[sk] != sv:
                    probs.append(f"setting {sk} changed {sv!r} -> {w[sk]!r}")
        elif k == "chats":
            for cid, ms in v.items():
                if cid not in w:
                    probs.append(f"chat {cid} gone")
                elif w[cid][:len(ms)] != ms:
                    probs.append(f"chat {cid} messages differ")
        elif k == "tasks":
            for tid, t in v.items():
                if w.get(tid) != t:
                    probs.append(f"task {tid} {t} -> {w.get(tid, 'gone')}")
        elif k == "stored_secrets":
            for sk, sv in v.items():
                if w.get(sk) != sv:
                    probs.append(f"stored secret {sk} " + ("gone" if sk not in w else "changed"))
        elif isinstance(v, list):
            missing = set(map(str, v)) - set(map(str, w or []))
            if missing:
                probs.append(f"{k}: missing {sorted(missing)}")
        elif v != w:
            probs.append(f"{k} changed {v!r} -> {w!r}")
    check(not probs, f"{step}: " + "; ".join(probs))

def drill(old, new_bin, new_ver, results):
    D = f"{RUN}/{old}"
    shutil.rmtree(D, ignore_errors=True)
    os.makedirs(D + "/ctl"); os.makedirs(D + "/node")
    shutil.copy(release_binary(old), D + "/outpost")
    shutil.copytree(f"{HERE}/fixtures/ctl-seed/models/tiny-test", f"{D}/ctl/models/tiny-test")
    stub_runtime(D)
    steps = []
    def step(name):
        steps.append(name); print(f"  [{old}] {name}", flush=True)

    step("start " + old)
    ctl = [D + "/outpost", "controller", "--listen", f"127.0.0.1:{CPORT}", "--advertise", U, "--data", D + "/ctl"]
    spawn(ctl, D + "/ctl.log", D)
    a = Api()
    until("the controller", lambda: a.raw("GET", "/api/setup")[0] == 200, 60)
    a.call("POST", "/api/setup", {"password": PW})
    login(a)
    check(version_of(a) == old, f"controller says {version_of(a)}, want {old}")
    a.call("POST", "/api/settings", {"anthropic_key": "sk-test-key", "default_planner": "claude", "default_cap_usd": 3.5,
                                     "github_updates": False, "setup_wizard_done": True})
    tok = a.call("POST", "/api/tokens", {})["token"]
    spawn([D + "/outpost", "node", "--join", tok, "--data", D + "/node"], D + "/node.log", D)
    until("the node online", lambda: [n for n in a.call("GET", "/api/state")["nodes"] if n.get("online")], 90)
    nid = a.call("GET", "/api/state")["nodes"][0]["id"]
    a.call("POST", f"/api/nodes/{nid}/settings", {"exec_enabled": True})
    # the fake model in the stub llama.cpp archive answers chats (testing/e2e/fixtures/ctl-seed)
    a.call("POST", f"/api/nodes/{nid}/load", {"name": "tiny-test", "ctx": 4096})
    until("the fake model loaded", lambda: "model tiny-test loaded" in open(D + "/node.log").read(), 90)

    step("fill in data")
    st = {"users": a.has("GET", "/api/users"), "dir": D}
    cid, ans = chat(a, "drill: hello from " + old)
    pid = a.call("POST", "/api/projects", {"name": "Drill project " + old})["id"]
    done = new_task(a, "Build a word counter", project_id=pid)
    a.call("POST", f"/api/tasks/{done}/approve", {})
    until("the task to finish", lambda: a.call("GET", f"/api/tasks/{done}")["status"] == "done", 120)
    new_task(a, "Build a word counter that waits for approval")
    a.call("POST", "/api/groups", {"name": "Drill group " + old})
    a.call("POST", "/api/memory", {"text": "drill memory from " + old})
    apitok = a.call("POST", "/api/apitokens", {"name": "drill token"})
    apitok = apitok.get("token") or apitok.get("secret")
    check(apitok, "no API token returned")
    if st["users"]:
        inv = a.call("POST", "/api/users", {"name": "drilluser", "role": "user"})["invite"]
        Api().call("POST", "/api/invite/" + inv.rsplit("/", 1)[-1], {"password": PW2})
    for path, body in (("/api/ssh-servers", {"name": "drill-key", "host": "192.0.2.10", "user": "admin", "auth": "key"}),
                       ("/api/ssh-servers", {"name": "drill-pw", "host": "192.0.2.11", "user": "admin", "auth": "password", "password": "drill-ssh-secret"}),
                       ("/api/http-apis", {"name": "drillgitea", "kind": "gitea", "url": "https://gitea.example.local", "token": "drill-api-token-0123456789"})):
        if st.setdefault(path, a.has("GET", path)):
            a.call("POST", path, body)
    user, out = Api(), Api()  # browsers: one of the second user, one that signs out
    if st["users"]:
        login(user, "drilluser", PW2)
    login(out); cookie = [(c.name, c.value) for h in out.op.handlers if hasattr(h, "cookiejar") for c in h.cookiejar]
    out.call("POST", "/api/logout")
    check(cookie, "no session cookie after signing in")
    before = snapshot(a, st)
    files = before["tasks"][done]["files"]
    check(files and all(isinstance(h, str) for h in files.values()), f"the finished task's files cannot be read: {files}")
    print(f"  [{old}] checking {len(before['settings'])} settings, {len(before['stored_secrets'])} stored secrets, "
          f"{len(before['chats'])} chats, {len(before['tasks'])} tasks, {len(before.get('users', []))} users, {len(before['apitokens'])} API tokens, "
          f"{len(before.get('/api/ssh-servers', [])) + len(before.get('/api/http-apis', []))} saved servers and APIs", flush=True)
    check(before["chats"] and before["projects"] and before["groups"] and before["memory"] and before["apitokens"], "seed data missing: " + json.dumps(before)[:400])

    late = []  # join codes made before the restart
    def verify(label, want_ver, a, extra=None, signed_out_ok=False, restarted=True):
        def on_version():
            # A rollback to a version that keeps sessions unhashed signs browsers out: it cannot read the hashed
            # file (cmd/outpost/sessions.go).
            if signed_out_ok and a.raw("GET", "/api/settings")[0] == 401:
                login(a)
            return version_of(a) == want_ver
        until(f"controller on {want_ver}", on_version, 180)
        # otherwise the browser session from before the restart must still work (sessions.json)
        check(a.raw("GET", "/api/settings")[0] == 200, f"{label}: the session from before the restart was signed out")
        check("Safe mode" not in open(D + "/ctl.log").read(), f"{label}: an update or a rollback counted as a crash (safe mode)")
        if st["users"]:
            if signed_out_ok and user.raw("GET", "/api/me")[0] == 401:
                login(user, "drilluser", PW2)
            check(user.raw("GET", "/api/chats")[0] == 200, f"{label}: the second user was signed out")
        st3 = Api().raw("GET", "/api/settings", headers={"Cookie": "; ".join(f"{k}={v}" for k, v in cookie)})[0]
        check(st3 == 401, f"{label}: a browser that had signed out is in again ({st3})")
        compare(before, snapshot(a, st), label)
        if extra:
            compare(extra, snapshot(a, st), label + " (data written by the newer version)")
        check(Api(apitok).raw("GET", "/api/state")[0] == 200, f"{label}: the API token no longer works")
        fresh = Api(); login(fresh)
        if st["users"]:
            login(Api(), "drilluser", PW2)
        st2, b = Api().raw("POST", "/api/login", {"password": "wrong-password"})
        check(st2 in (401, 403), f"{label}: a wrong password was not refused ({st2})")
        until(f"the node back online ({label})", lambda: [n for n in a.call("GET", "/api/state")["nodes"] if n["id"] == nid and n.get("online")], 120)
        c2, ans2 = chat(a, f"drill: after {label}")
        check(ans2, f"{label}: empty answer")
        planned(a, label)
        for code in late if restarted else []:  # codes live in memory only: a restart ends them, and must not leave one that half works
            check(join_status(code) == 403, f"{label}: a join code from before the restart was not refused")
        newcomer(a, D, label)
        late[:] = [a.call("POST", "/api/tokens", {})["token"]]

    step("upload " + new_ver)
    rel = a.call("POST", "/api/releases", data=open(new_bin, "rb").read(), headers={"X-Filename": "outpost-linux-amd64", "Content-Type": "application/octet-stream"}, timeout=300)
    check(rel.get("version") == new_ver, f"upload says {rel}")

    step(f"update controller {old} -> {new_ver}")
    idle(a, "the controller update"); a.call("POST", "/api/controller/update")
    verify("controller update", new_ver, a)

    step(f"update node {old} -> {new_ver}")
    idle(a, "the node update"); a.call("POST", f"/api/nodes/{nid}/update")
    until("node on " + new_ver, lambda: [n for n in a.call("GET", "/api/state")["nodes"] if n.get("online") and n["hello"]["agent_version"] == new_ver], 180)
    verify("node update", new_ver, a, restarted=False)

    step("write data on " + new_ver)
    chat(a, "drill: written by " + new_ver)
    a.call("POST", "/api/memory", {"text": "drill memory from " + new_ver})
    made = new_features(a, st, nid, pid)
    newer = snapshot(a, st)
    if "ca" in made:  # the certificate was changed on purpose; everything else must be as it was
        before["fingerprint"] = newer["fingerprint"]
        for f in ("tls.crt", "tls.key"):
            before["stored_secrets"][f] = newer["stored_secrets"][f]
    print(f"  [{old}] set up on {new_ver}: {', '.join(sorted(made)) or 'nothing'}", flush=True)

    step(f"roll node back to {old}")
    idle(a, "the node rollback"); a.call("POST", f"/api/nodes/{nid}/rollback")
    until("node back on " + old, lambda: [n for n in a.call("GET", "/api/state")["nodes"] if n.get("online") and n["hello"]["agent_version"] == old], 180)

    step(f"roll controller back to {old}")
    idle(a, "the controller rollback"); a.call("POST", "/api/controller/rollback")
    time.sleep(2)
    verify("controller rollback", old, a, newer, signed_out_ok=tuple(int(x) for x in old.split("-")[0].split(".")) <= (1, 5, 10))
    if "ca" in made:
        check(trusted(made["ca"]), f"on {old} the certificate is refused with the authority's file")

    step(f"update again to {new_ver}")
    idle(a, "the second update"); a.call("POST", "/api/controller/update")
    verify("second update", new_ver, a, newer)
    features_back(a, st, made)
    idle(a, "the second node update"); a.call("POST", f"/api/nodes/{nid}/update")
    until("node on " + new_ver + " again", lambda: [n for n in a.call("GET", "/api/state")["nodes"] if n.get("online") and n["hello"]["agent_version"] == new_ver], 180)

    for how, sig in (("stop", signal.SIGTERM), ("kill", signal.SIGKILL)):
        step(f"{how} the controller and start it again")
        idle(a, "the restart"); end(D + "/ctl", sig)
        try: os.remove(D + "/ctl/starts.json")  # a third start within five minutes is safe mode, as it should be here
        except FileNotFoundError: pass
        spawn(ctl, D + "/ctl.log", D)
        verify(f"{how} and start", new_ver, a, newer)
    features_back(a, st, made)
    step("ok")

def main():
    if sys.platform != "linux" or os.uname().machine not in ("x86_64", "amd64"):
        print("skip: the drill runs the published linux-amd64 binaries"); return 0
    olds = [resolve(v) for v in (sys.argv[1:] or DEFAULT_FROM)]
    olds = list(dict.fromkeys(olds))
    # above every release, as the next minor would be, so the update path is the one a real release takes
    new_ver = os.environ.get("OUTPOST_DRILL_NEW_VERSION") or next_minor(olds + [resolve("latest")])
    if os.environ.get("OUTPOST_DRILL_NEW"):
        new_bin = os.environ["OUTPOST_DRILL_NEW"]
        new_ver = subprocess.run([new_bin, "version"], capture_output=True, text=True).stdout.split()[1]
    else:
        print("building this tree as", new_ver, flush=True)
        new_bin = build_new(new_ver)
    # Old releases send Claude a temperature, which the stub otherwise refuses as today's models do.
    claude = subprocess.Popen([sys.executable, HERE + "/mock_claude.py", str(CLAUDE_PORT)], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                              env=dict(os.environ, MOCK_CLAUDE_OLD_CLIENTS="1"))
    ThreadingHTTPServer.allow_reuse_address = True
    tg = ThreadingHTTPServer(("127.0.0.1", TG_PORT), Telegram)
    tg.daemon_threads = True
    threading.Thread(target=tg.serve_forever, daemon=True).start()
    results = {}
    try:
        for old in olds:
            print(f"drill {old} -> {new_ver}", flush=True)
            tg_sent.clear(); tg_updates.clear(); tg_asked.clear()
            try:
                drill(old, new_bin, new_ver, results)
                results[old] = "ok"
            except Exception as e:
                results[old] = f"FAIL: {e}"
                print("  " + results[old], flush=True)
                for f in ("ctl.log", "node.log"):
                    try: print(f"  --- last lines of {old}/{f}\n" + "".join(open(f"{RUN}/{old}/{f}").readlines()[-15:]))
                    except Exception: pass
            finally:
                stop_all()
    finally:
        claude.terminate()
    print("\nupgrade drill to", new_ver)
    for k, v in results.items():
        print(f"  {k:>10}: {v}")
    print("\nmixed versions: old nodes with this tree's controller, and the other way round", flush=True)
    mixed = subprocess.run([sys.executable, HERE + "/mixed_drill.py"], env=dict(os.environ, OUTPOST_DRILL_NEW=new_bin)).returncode
    print("\na release that crashes, with automatic install on", flush=True)
    env = {k: v for k, v in os.environ.items() if k != "OUTPOST_DRILL_DIR"}  # its own folder: two drills in one end each other
    bad = subprocess.run([sys.executable, ROOT + "/testing/bad_release.py"], env=env).returncode
    return 0 if not mixed and not bad and all(v == "ok" for v in results.values()) else 1

if __name__ == "__main__":
    sys.exit(main())
