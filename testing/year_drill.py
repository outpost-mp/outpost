# A year without a restart, in about three hours: one controller and three nodes from a build whose clock runs faster
# (year_build.py), used every day by stand-in people, to find what keeps growing or slows down over a long uptime.
#
#   python3 testing/year_drill.py                 # DAYS=365; ends with a table, exit code 1 when something kept growing
#   DAYS=40 python3 testing/year_drill.py         # enough to see a leak, about 20 minutes
#   TABS=1 NIGHT_SPEED=600 DAYS=30 ...            # with real browser tabs left open all the time
#
# Every simulated day has two parts:
#   the day     from 08:55, at DAY_SPEED (60) times: the people work (day() below): chats with follow-ups, Stop and
#               Regenerate, API requests, streams dropped half way, tasks, two scheduled tasks, projects, uploads, searches,
#               memories, sign-ins right and wrong, live pages opened and closed, commands, model loads, settings,
#               a model copied from node to node, and the first node's connection cut twice (a proxy between it and the controller does that);
#   the night   until the next morning at NIGHT_SPEED (5000): heartbeats, clean-ups, backups, checks and idle unload go by.
#               Ten seconds between heartbeats are 2 ms then, so nodes also drop out and return dozens of times a night.
# What people make is deleted again after KEEP_DAYS (7), so the amount of data stays level and whatever still grows is
# growing with uptime. On day 10 and then every CENSUS_DAYS (15) the processes report, after a garbage collection, their
# memory in use, goroutines, and the length of every map and list; open files, memory held, folder sizes and the time the
# pages take are read from outside.
#
# In browser tabs only what the controller sends goes faster: their own timers run at normal speed.
# The freeze watchdog is off: at 5000 times, a save that takes 0.1 s looks like a lock held for eight minutes.
# It cannot show: real models, real speed of anything while the clock is fast, kernel or driver leaks, or disk wear.
# linux/amd64, own ports 18491 to 18504 (YEAR_PORT), nothing outside its own temporary folder (YEAR_DIR to choose it, kept then).
import base64, collections, http.server, json, os, random, re, shutil, signal, socket, ssl, subprocess, sys, tarfile, tempfile, threading, time, urllib.error, urllib.request, hashlib

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import year_build

env = lambda k, d: type(d)(os.environ.get(k, d))
DAYS, DAY_SPEED, NIGHT_SPEED, KEEP_DAYS, CENSUS_DAYS = env("DAYS", 365), env("DAY_SPEED", 60), env("NIGHT_SPEED", 5000), env("KEEP_DAYS", 7), env("CENSUS_DAYS", 15)
PORT = env("YEAR_PORT", 18491); STUB, PROXY = PORT + 1, PORT + 3
URL, PW = f"https://127.0.0.1:{PORT}", "year-drill-password"
CTX = ssl._create_unverified_context()
DIR = os.environ.get("YEAR_DIR") or tempfile.mkdtemp(prefix="outpost-year-")
os.makedirs(DIR, exist_ok=True)
rnd = random.Random(env("SEED", 1))
done, errors = collections.Counter(), collections.Counter()
internet = threading.Event(); internet.set()


# ---------- the world around Outpost ----------

class Stub(http.server.BaseHTTPRequestHandler):
    """GitHub, an ntfy server, a webhook and a connector (MCP server) in one."""
    protocol_version = "HTTP/1.1"
    timeout = 30
    def log_message(self, *a): pass
    def answer(self, code, v, **h):
        b = json.dumps(v).encode()
        self.send_response(code); self.send_header("Content-Type", "application/json"); self.send_header("Content-Length", str(len(b)))
        for k, x in h.items(): self.send_header(k.replace("_", "-"), x)
        self.end_headers(); self.wfile.write(b)
    def do_GET(self):
        done["checks for updates and builds"] += 1
        if not internet.is_set(): return self.answer(503, {"message": "down"})
        if self.path.endswith("/releases/latest"): return self.answer(200, {"tag_name": "v0.9.0", "assets": [{"name": "SHA256SUMS", "size": 1, "browser_download_url": f"http://127.0.0.1:{STUB}/sums"}]})
        if self.path == "/sums": return self.answer(200, "")
        if "/releases?" in self.path: return self.answer(200, [])
        self.answer(404, {"message": "Not Found"})
    def do_POST(self):
        body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        if self.path != "/mcp":
            done["notifications"] += 1
            return self.answer(200 if internet.is_set() else 503, {})
        req = json.loads(body or b"{}")
        got = {"initialize": {"protocolVersion": "2025-06-18", "capabilities": {}},
               "tools/list": {"tools": [{"name": "get_temperature", "description": "Read a thermometer", "annotations": {"readOnlyHint": True}}]}}.get(req.get("method"))
        if got is None: return self.answer(202, {})
        self.answer(200, {"jsonrpc": "2.0", "id": req.get("id"), "result": got}, Mcp_Session_Id="s1")


class Proxy:
    """Stands between a node and the controller, so the node's connection can be cut while both keep running."""
    def __init__(self, port):
        self.port, self.open, self.conns = port, True, set()
        self.s = socket.create_server(("127.0.0.1", port), backlog=64)
        threading.Thread(target=self.serve, daemon=True).start()
    def serve(self):
        while True:
            a, _ = self.s.accept()
            if not self.open: a.close(); continue
            try: b = socket.create_connection(("127.0.0.1", PORT))
            except OSError: a.close(); continue
            self.conns |= {a, b}
            for x, y in ((a, b), (b, a)): threading.Thread(target=self.pump, args=(x, y), daemon=True).start()
    def pump(self, x, y):
        try:
            while d := x.recv(65536): y.sendall(d)
        except OSError: pass
        for s in (x, y):
            try: s.shutdown(socket.SHUT_RDWR)
            except OSError: pass
            self.conns.discard(s); s.close()
    def cut(self):
        self.open = False
        for s in list(self.conns):
            try: s.shutdown(socket.SHUT_RDWR)
            except OSError: pass


class Person:
    def __init__(self, name=None, password=PW, token=""):
        self.name, self.password, self.token, self.cookie = name, password, token, ""
    def raw(self, method, path, body=None, timeout=120, ctype="application/json"):
        data = body if isinstance(body, (bytes, type(None))) else json.dumps(body).encode()
        h = {"Content-Type": ctype}
        if self.token: h["Authorization"] = "Bearer " + self.token
        elif self.cookie: h["Cookie"] = self.cookie
        return urllib.request.urlopen(urllib.request.Request(URL + path, data, h, method=method), timeout=timeout, context=CTX)
    def call(self, method, path, body=None, quiet=(), **kw):
        try:
            with self.raw(method, path, body, **kw) as r:
                for v in r.headers.get_all("Set-Cookie") or []: self.cookie = v.split(";")[0]
                b = r.read()
                return json.loads(b) if b[:1] in b"{[" and b else {"text": b.decode("utf-8", "replace")}
        except urllib.error.HTTPError as e:
            text = e.read().decode("utf-8", "replace")[:140]
            if e.code not in quiet: errors[f"{method} {re.sub(r'[a-z]+_[0-9a-f]{6,}|[0-9a-f]{12,}', '*', path)}: {e.code} {text}"] += 1
        except (OSError, ValueError) as e:
            errors[f"{method} {path.split('?')[0]}: {type(e).__name__} {str(e)[:80]}"] += 1
        return {}
    def login(self):
        self.cookie = ""
        self.call("POST", "/api/login", {"password": self.password, **({"name": self.name} if self.name else {})})
        done["sign-ins"] += 1


def until(what, fn, secs=60):
    end = time.monotonic() + secs
    while time.monotonic() < end:
        try:
            if v := fn(): return v
        except (OSError, KeyError, TypeError): pass
        time.sleep(0.1)
    errors["timed out: " + what] += 1


# ---------- a day ----------

class Household:
    def __init__(self, admin, ada, api, nodes, proxy):
        self.admin, self.ada, self.api, self.nodes, self.proxy = admin, ada, api, nodes, proxy
        self.seen, self.old = set(), collections.deque()  # (day, person, path to delete)

    def ask(self, who, text, chat=None, **kw):
        if chat: who.call("POST", f"/api/chats/{chat}/messages", {"text": text})
        else:
            chat = who.call("POST", "/api/chats", {"text": text, **kw}).get("id")
            if not chat: return None
            self.old.append((self.today, who, f"/api/chats/{chat}"))
        d = until("a chat's answer", lambda: (lambda d: d if not d.get("busy") and (d.get("messages") or [{}])[-1].get("role") == "assistant" else None)(who.call("GET", f"/api/chats/{chat}")))
        done["chat answers"] += 1
        last = (d or {"messages": [{}]})["messages"][-1]
        if last.get("error"): errors["a chat failed: " + last["error"][:140]] += 1
        return chat

    def chats(self, who, n):
        for i in range(n):
            c = self.ask(who, f"What is a hash map? Day {self.today}, question {i}")
            if not c: continue
            self.ask(who, "Say that in other words.", c)
            if i == 0:
                last = who.call("GET", f"/api/chats/{c}")["messages"][-1]
                who.call("POST", f"/api/chats/{c}/regenerate", {"msg_id": last["id"]})
                until("a second answer", lambda: not who.call("GET", f"/api/chats/{c}").get("busy"))
                who.call("GET", "/api/search?q=hash")
            if i == 1:  # stopped, then deleted while it answers
                x = who.call("POST", "/api/chats", {"text": "slow write test: what is a hash map?"}).get("id")
                time.sleep(0.15); who.call("POST", f"/api/chats/{x}/stop", {}); done["answers stopped"] += 1
                x2 = who.call("POST", "/api/chats", {"text": "slow write test: once more"}).get("id")
                time.sleep(0.1); who.call("DELETE", f"/api/chats/{x2}"); who.call("DELETE", f"/api/chats/{x}")
            if i == 2:
                b = who.call("POST", f"/api/chats/{c}/branch", {"msg_id": who.call("GET", f"/api/chats/{c}")["messages"][-1]["id"]}).get("id")
                if b: self.old.append((self.today, who, f"/api/chats/{b}"))

    def programs(self):
        q = {"model": "auto", "messages": [{"role": "user", "content": f"Name a colour. {self.today}"}]}
        for _ in range(6): self.api.call("POST", "/v1/chat/completions", q); done["API requests"] += 1
        self.api.call("POST", "/v1/responses", {"model": "auto", "input": "Name a colour."}); self.api.call("POST", "/v1/messages", {**q, "max_tokens": 50}); done["API requests"] += 2
        for _ in range(3):
            try:
                with self.api.raw("POST", "/v1/chat/completions", {**q, "stream": True}) as r: r.read(300)
                done["streams dropped half way"] += 1
            except OSError as e: errors[f"API stream: {str(e)[:80]}"] += 1
        self.api.call("GET", "/v1/models"); self.api.call("GET", "/metrics")

    def pages(self, who):
        for i in range(4):
            stop = threading.Event()
            def live(path):
                try:
                    with who.raw("GET", path, timeout=5) as r:
                        while not stop.is_set() and r.readline(): pass
                except (OSError, ValueError): pass
            chats = [c["id"] for c in who.call("GET", "/api/chats") or [] if isinstance(c, dict)]
            ts = [threading.Thread(target=live, args=(p,), daemon=True) for p in ["/api/state/events"] + [f"/api/chats/{c}/events" for c in chats[:1]]]
            for t in ts: t.start()
            for p in ("/api/state", "/api/tasks", "/api/projects", "/api/models", "/api/storage", "/api/node-history", "/api/spending", "/api/notifications", "/api/audit", "/"):
                who.call("GET", p, quiet=(403,))
            time.sleep(1); stop.set()
            for t in ts: t.join(6)
            done["pages opened and closed"] += 1

    def tasks(self):
        for who in (self.admin, self.ada):
            t = until("a task to start", lambda: who.call("POST", "/api/tasks", {"prompt": f"Build a small word counter CLI, day {self.today}.", "planner": "auto"}, quiet=(409,)).get("id"), 20)  # refused while the nodes measure their models
            if not t: continue
            self.old.append((self.today, who, f"/api/tasks/{t}"))
            if until("a plan", lambda: who.call("GET", f"/api/tasks/{t}").get("status") in ("awaiting_approval", "failed", "awaiting_answers")):
                who.call("POST", f"/api/tasks/{t}/approve", {})
            self.finish(who, t)

    def finish(self, who, t):
        got = until("a task's end", lambda: (lambda s: s if s in ("done", "failed", "cancelled") else None)(who.call("GET", f"/api/tasks/{t}").get("status")), 120)
        if not got: who.call("POST", f"/api/tasks/{t}/cancel", {}, quiet=(409,))
        done[f"tasks {got or 'stuck'}"] += 1

    def scheduled(self):
        """The two saved tasks due at 08:57 and 08:58."""
        until("the scheduled tasks", lambda: warp.time() % 86400 > 9 * 3600 - 30, 30)
        for tpl in self.admin.call("GET", "/api/templates") or []:
            t = tpl.get("last_task")
            if t and t not in self.seen:
                self.seen.add(t); self.old.append((self.today, self.admin, f"/api/tasks/{t}")); done["scheduled tasks started"] += 1
                self.finish(self.admin, t)

    def files(self):
        s = self.ada.call("POST", "/api/stash", {"name": f"Notes {self.today}"}).get("id")
        if s:
            self.old.append((self.today, self.ada, f"/api/stash/{s}"))
            self.ada.call("POST", f"/api/stash/{s}/resources?name=n{self.today}.md", (f"# Notes {self.today}\n\n" + "The pump warranty lasts twelve months. " * 200).encode(), ctype="text/markdown")
            self.ada.call("POST", f"/api/stash/{s}/search", {"q": "pump warranty", "k": 5}); self.ask(self.ada, "How long is the pump warranty?", stashes=[s])
        p = self.admin.call("POST", "/api/projects", {"name": f"Project {self.today}"}).get("id")
        if p:
            self.old.append((self.today, self.admin, f"/api/projects/{p}"))
            self.admin.call("POST", f"/api/projects/{p}/file", {"path": "notes/a.txt", "content": "hello\n" * 500})
            self.admin.call("POST", f"/api/projects/{p}/chat", {"text": "What is in this project?"})
            until("the project chat", lambda: not (self.admin.call("GET", f"/api/projects/{p}/overview").get("chat") or {}).get("busy"))
            self.admin.call("GET", f"/api/projects/{p}/overview"); done["projects"] += 1
        m = self.ada.call("POST", "/api/memory", {"text": f"Likes tea number {self.today}"}).get("id")
        if m: self.old.append((self.today, self.ada, f"/api/memory/{m}"))

    def people(self):
        for who in (self.admin, self.ada, self.admin, self.ada): who.login()
        Person().call("POST", "/api/login", {"password": "wrong"}, quiet=(401, 403, 429)); done["wrong passwords"] += 1
        Person().call("POST", "/api/login", {"name": f"guess{self.today}", "password": "wrong"}, quiet=(401, 403, 429)); done["wrong passwords"] += 1
        k = self.admin.call("POST", "/api/apitokens", {"name": f"script {self.today}", "scope": "chat"})
        if k.get("token"):
            Person(token=k["token"]).call("GET", "/v1/models")
            for t in self.admin.call("GET", "/api/apitokens") or []:
                if t.get("name", "").startswith("script "): self.admin.call("DELETE", f"/api/apitokens/{t['id']}")
        self.admin.call("POST", "/api/tokens", {}); self.admin.call("POST", "/api/me/prefs", {"chat_instructions": f"Be brief {self.today}"}); self.admin.call("POST", "/api/settings", {"instructions": f"Rule {self.today}"})
        cs = self.admin.call("GET", "/api/connectors")
        for c in cs if isinstance(cs, list) else []: self.admin.call("DELETE", f"/api/connectors/{c['id']}")
        self.admin.call("POST", "/api/connectors", {"name": "Home hub", "url": f"http://127.0.0.1:{STUB}/mcp"})

    def machines(self):
        """Commands, a model unloaded and loaded, and connections cut: one for a moment, one for six minutes."""
        for i, n in enumerate(self.nodes * 3):
            j = self.admin.call("POST", f"/api/nodes/{n}/jobs", {"command": "seq 1 2000" if i % 3 else "exit 3"}, quiet=(409,)).get("job_id")
            if j: until("a command", lambda: self.admin.call("GET", f"/api/jobs/{j}").get("status") not in ("dispatched", "running")); done["commands"] += 1
        n = self.nodes[self.today % 3]
        self.admin.call("POST", f"/api/nodes/{n}/unload", {}, quiet=(409,)); time.sleep(0.3)
        self.admin.call("DELETE", f"/api/nodes/{n}/models/tiny-test"); time.sleep(0.3)  # it is copied from another node again
        self.admin.call("POST", f"/api/nodes/{n}/load", {"name": "tiny-test", "ctx": 4096}, quiet=(409,)); time.sleep(0.5)
        self.ready(); done["model loads"] += 1
        self.admin.call("GET", f"/api/nodes/{n}/logs?source=node&lines=200"); self.admin.call("GET", f"/api/nodes/{n}/events")
        for mins in (0, 6):
            x, t0 = self.proxy, warp.time()
            x.cut(); warp.speed(DAY_SPEED * (4 if mins else 1)); until("a cut connection", lambda: warp.time() - t0 > mins * 60 + 5); x.open = True; warp.speed(DAY_SPEED)
        self.ready()

    def ready(self):
        until("the nodes and their models", lambda: sum(bool(n["online"] and (n.get("heartbeat") or {}).get("inference_ready")) for n in self.admin.call("GET", "/api/state")["nodes"]) == 3)

    def day(self, today):
        self.today = today
        self.people()
        for n in self.nodes: self.admin.call("POST", f"/api/nodes/{n}/load", {"name": "tiny-test", "ctx": 4096}, quiet=(409,))  # unloaded over night
        time.sleep(0.5)  # half a minute: until then the nodes still report the state before the load
        self.ready()
        jobs = [lambda: self.chats(self.admin, 4), lambda: self.chats(self.ada, 4), self.programs, lambda: self.pages(self.admin), lambda: self.pages(self.ada), self.tasks, self.scheduled, self.files]
        def safe(f):
            try: f()
            except Exception as e: errors[f"{type(e).__name__} in the drill: {e} (line {e.__traceback__.tb_next.tb_lineno if e.__traceback__.tb_next else 0})"] += 1
        ts = [threading.Thread(target=safe, args=(f,), daemon=True) for f in jobs]
        for t in ts: t.start()
        for t in ts: t.join()
        safe(self.machines)
        while self.old and self.old[0][0] <= today - KEEP_DAYS:
            _, who, path = self.old.popleft(); who.call("DELETE", path, quiet=(404,))
        if today % 7 == 0:
            with_ = self.admin.raw("POST", "/api/diagnostics", {}); with_.read(); with_.close()


class Tabs:
    """TABS=1: real browser tabs, opened on the first day and never closed or reloaded. Use a slower night with it (NIGHT_SPEED=600)."""
    pages = {"chats": "/", "nodes": "/#/nodes", "scheduled": "/#/scheduled"}
    def __init__(self):
        sys.path.insert(0, HERE + "/e2e")
        from playwright.sync_api import sync_playwright
        self.p = sync_playwright().start(); self.b = self.p.chromium.launch(args=["--js-flags=--expose-gc"])
        cx = self.b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900})
        self.open, self.bad = {}, []
        for name, at in self.pages.items():
            pg = cx.new_page(); pg.on("pageerror", lambda e, n=name: errors.update([f"tab {n}: {str(e)[:140]}"])); pg.goto(URL + at)
            if not self.open: pg.fill("#pw", PW); pg.click("button[type=submit]")
            pg.wait_for_selector("#side-tasks"); self.open[name] = (pg, cx.new_cdp_session(pg))
        self.open["chats"][0].reload()
    def sign_in(self):
        """A sign-in lasts seven days; then every tab must show the sign-in page, and go on from there."""
        for name, (pg, _) in self.open.items():
            if not pg.is_visible("#pw"): continue
            pg.fill("#pw", PW); pg.click("button[type=submit]"); done[f"tab {name} signed in again"] += 1
            try: pg.wait_for_selector("#pw", state="hidden", timeout=20000)
            except Exception: errors[f"tab {name} could not sign in again"] += 1
    def measure(self, newest):
        """newest is the title of a chat made today: a tab that no longer follows the controller does not show it."""
        out = {}
        self.sign_in()  # the seven days may have ended during the day
        time.sleep(1)
        for name, (pg, cdp) in self.open.items():
            if newest not in pg.inner_text("#side-tasks"): errors[f"tab {name} is out of date"] += 1
            cdp.send("HeapProfiler.collectGarbage"); cdp.send("HeapProfiler.collectGarbage"); cdp.send("Performance.enable")
            m = {x["name"]: x["value"] for x in cdp.send("Performance.getMetrics")["metrics"]}
            t = time.perf_counter(); pg.evaluate("location.hash"); ms = (time.perf_counter() - t) * 1000
            out[name] = {"memory": int(m["JSHeapUsedSize"]), "page elements": int(m["Nodes"]), "listeners": int(m["JSEventListeners"]), "answers in ms": round(ms, 1)}
        return out


# ---------- measuring ----------

def size(path):
    out = {}
    for d, dirs, files in os.walk(path):
        for f in files:
            p = os.path.join(d, f)
            try: n = os.lstat(p).st_size
            except OSError: continue
            top = os.path.relpath(p, path).split("/")[0]
            out[top] = out.get(top, 0) + n; out["files"] = out.get("files", 0) + 1
    return out


def census(procs, today, admin, tabs=None):
    out = {"day": today, "done": dict(done), "tabs": tabs.measure(admin.call("GET", "/api/chats")[0]["title"]) if tabs else {}}
    for who, p in procs.items():
        n = len([f for f in os.listdir(DIR) if f.startswith(f"{p.pid}-") and f.endswith(".json")])
        p.send_signal(signal.SIGUSR2)
        f = f"{DIR}/{p.pid}-{n:04d}.json"
        if not until("the report of " + who, lambda: os.path.exists(f), 30): continue
        v = json.load(open(f))
        st = open(f"/proc/{p.pid}/status").read()
        kids = subprocess.run(["ps", "-o", "pid=", "--ppid", str(p.pid)], capture_output=True, text=True).stdout.split()
        out[who] = {"heap": v.pop("~heap"), "goroutines": v.pop("~goroutines"), "objects": v.pop("~objects"), "held": int(re.search(r"VmRSS:\s+(\d+)", st)[1]) * 1024,
                    "threads": int(re.search(r"Threads:\s+(\d+)", st)[1]), "open files": len(os.listdir(f"/proc/{p.pid}/fd")), "programs": len(kids),
                    "log": os.path.getsize(f"{DIR}/{who}.log"), "disk": size(f"{DIR}/{who}"), "lens": v}
    out["tmp"] = len(os.listdir(DIR + "/tmp"))
    out["ms"] = {}
    for path in ("/api/state", "/api/chats", "/api/tasks", "/api/node-history", "/api/spending", "/api/audit", "/api/storage"):
        ts = []
        for _ in range(15):
            t = time.perf_counter(); admin.call("GET", path); ts.append((time.perf_counter() - t) * 1000)
        out["ms"][path] = sorted(ts)[7]
    open(DIR + "/census.jsonl", "a").write(json.dumps(out) + "\n")
    return out


def rises(xs, least):
    """Steadily rising: the last third of the readings lies above the first third by least and by a fifth, and the middle between."""
    if len(xs) < 4: return False
    k = max(1, len(xs) // 3)
    a, b, c = (sorted(p)[len(p) // 2] for p in (xs[:k], xs[k:-k], xs[-k:]))
    return c - a > max(least, a * 0.2) and a < b < c and c - b > (c - a) / 5


# What may grow, and why that is all right.
FINE = {"log": "log on the screen; the system's journal or the service trims it", "disk audit.log": "starts a new file at its limit",
        "root.local.Days": "one line a day, kept on purpose", "disk local-usage.json": "one line a day, kept on purpose", "root.llama.cmd.Stdout.buf": "the end of the model server's output, new with each load",
        "root.kvGone": "a few bytes for each deleted chat, starts again at 50,000",
        "root.forgotten": "ids of deleted items, cleared at its limit (forget.go)", "var.repoCounts.m": "at most about 200 folders (repocount.go)"}


def judge(rows):
    """Prints the table; returns what kept growing."""
    grew, mb = [], lambda n: f"{n / 1048576:.1f} MB"
    rows = [r for r in rows if "ctl" in r]
    if len(rows) < 2: return ["too few readings"]
    print(f"\n| Process | Number | day {rows[0]['day']} | day {rows[len(rows) // 2]['day']} | day {rows[-1]['day']} | |\n|---|---|---|---|---|---|")
    def line(who, what, xs, least, show=str):
        up = rises(xs, least)
        if up and what not in FINE: grew.append(f"{who}: {what} {show(xs[0])} -> {show(xs[-1])}")
        print(f"| {who} | {what} | {show(xs[0])} | {show(xs[len(xs) // 2])} | {show(xs[-1])} | {'level' if not up else 'fine: ' + FINE[what] if what in FINE else 'GROWS'} |")
    for who in [k for k in rows[0] if isinstance(rows[0][k], dict) and "heap" in rows[0][k]]:
        for what, least, show in (("heap", 1 << 20, mb), ("held", 30 << 20, mb), ("goroutines", 10, str), ("open files", 8, str), ("programs", 1, str), ("log", 20 << 20, mb)):
            line(who, what, [r[who][what] for r in rows if who in r], least, show)
        for k in sorted({k for r in rows for k in r[who]["disk"]}):
            xs = [r[who]["disk"].get(k, 0) for r in rows]
            if max(xs) > 100000 or k == "files" or rises(xs, 5000): line(who, "disk " + k, xs, 5 if k == "files" else 20000, str if k == "files" else mb)
        for k in sorted({k for r in rows for k in r[who]["lens"]}):
            xs = [r[who]["lens"].get(k, 0) for r in rows]
            if rises(xs, 20): line(who, k, xs, 20)
    for t in rows[0].get("tabs", {}):
        for what, least, show in (("memory", 4 << 20, mb), ("page elements", 500, str), ("listeners", 100, str), ("answers in ms", 30, str)):
            line("tab " + t, what, [r["tabs"][t][what] for r in rows], least, show)
    for p in rows[0]["ms"]: line("pages", p, [round(r["ms"][p], 1) for r in rows], 5, lambda v: f"{v} ms")
    return grew


# ---------- the run ----------

def main():
    global warp
    if sys.argv[1:] == ["--report"]:
        sys.exit(bool(judge([json.loads(l) for l in open(DIR + "/census.jsonl")])))
    exe = os.environ.get("YEAR_BIN") or DIR + "/outpost"
    if not os.path.exists(exe): year_build.build(exe)
    stub = http.server.ThreadingHTTPServer(("127.0.0.1", STUB), Stub); stub.daemon_threads, stub.handle_error = True, lambda *a: None
    threading.Thread(target=stub.serve_forever, daemon=True).start()
    seed(DIR + "/ctl"); os.makedirs(DIR + "/tmp", exist_ok=True); os.makedirs(DIR + "/backups", exist_ok=True)
    warp = year_build.Warp(DIR + "/warp")
    procs, proxy = {}, Proxy(PROXY)
    e = {**os.environ, "OUTPOST_GITHUB_API": f"http://127.0.0.1:{STUB}", "OUTPOST_TEST_DDG": "http://127.0.0.1:1/", "OUTPOST_NO_PYLIBS": "1", "OUTPOST_NO_WATCHDOG": "1", "OUTPOST_WARP_FILE": DIR + "/warp",
         "OUTPOST_CENSUS_DIR": DIR, "TMPDIR": DIR + "/tmp", "OUTPOST_E2E_DIR": "/dev/null", "TZ": "UTC", "GOMEMLIMIT": "off"}
    def run(who, *args): procs[who] = subprocess.Popen([exe, *args, "--data", f"{DIR}/{who}"], stdout=open(f"{DIR}/{who}.log", "ab"), stderr=subprocess.STDOUT, env={**e, "OUTPOST_PEER_PORT": str(PORT + 10 + len(procs))}, start_new_session=True)
    signal.signal(signal.SIGTERM, lambda *a: sys.exit("stopped"))
    began = time.monotonic()
    try:
        run("ctl", "controller", "--listen", f"127.0.0.1:{PORT}", "--advertise", URL)
        until("the controller", lambda: Person().raw("GET", "/healthz"))
        admin = Person(); admin.call("POST", "/api/setup", {"password": PW}); admin.login()
        for i in range(3):
            t = admin.call("POST", "/api/tokens", {})["token"]
            j = json.loads(base64.urlsafe_b64decode(t + "=" * (-len(t) % 4))); j["u"] = f"https://127.0.0.1:{PROXY}" if i == 0 else j["u"]
            run(f"n{i + 1}", "node", "--name", f"n{i + 1}", "--join", base64.urlsafe_b64encode(json.dumps(j).encode()).decode().rstrip("="))
        until("the nodes", lambda: sum(n["online"] for n in admin.call("GET", "/api/state")["nodes"]) == 3)
        nodes = [n["id"] for n in sorted(admin.call("GET", "/api/state")["nodes"], key=lambda n: n["name"])]
        for n in nodes: admin.call("POST", f"/api/nodes/{n}/settings", {"exec_enabled": True})
        admin.call("POST", "/api/settings", {"setup_wizard_done": True, "notify": {"ntfy_url": f"http://127.0.0.1:{STUB}/topic", "webhook_url": f"http://127.0.0.1:{STUB}/hook", "heartbeat_url": f"http://127.0.0.1:{STUB}/beat", "browser": True, "events": {"digest": True, "weekly": True}}})
        admin.call("POST", "/api/backup/schedule", {"enabled": True, "dir": DIR + "/backups", "passphrase": "a long passphrase"})
        ada = Person("ada", "pw for ada")
        ada.call("POST", "/api/invite/" + admin.call("POST", "/api/users", {"name": "ada"})["invite"].split("/")[-1], {"password": ada.password})
        api = Person(token=admin.call("POST", "/api/apitokens", {"name": "programs", "scope": ""})["token"])
        for at in ("08:57", "08:58"): admin.call("POST", "/api/templates", {"name": "nightly " + at, "request": {"prompt": "nightly: build a small word counter CLI", "planner": "auto"}, "schedule": {"every": "daily", "at": at}})
        h, rows = Household(admin, ada, api, nodes, proxy), []
        tabs = Tabs() if env("TABS", 0) else None
        for today in range(1, DAYS + 1):
            t = warp.time(); morning = (int(t) // 86400 + 1) * 86400 + 8 * 3600 + 55 * 60
            if today % 10 == 0: internet.clear()  # a day without the internet
            else: internet.set()
            warp.speed(NIGHT_SPEED)
            while (left := morning - warp.time()) > 0: time.sleep(min(left / NIGHT_SPEED, 0.5))
            warp.speed(DAY_SPEED)
            t0 = time.monotonic()
            if tabs: tabs.sign_in()
            h.day(today)
            if env("SHOW_FDS", 0): print(today, collections.Counter(re.sub(r"\d+", "N", os.readlink(f"/proc/{procs['ctl'].pid}/fd/{f}")) if os.path.islink(f"/proc/{procs['ctl'].pid}/fd/{f}") else "gone" for f in os.listdir(f"/proc/{procs['ctl'].pid}/fd")).most_common(8), flush=True)
            if dead := [w for w, p in procs.items() if p.poll() is not None]: raise SystemExit(f"day {today}: {dead} ended by itself")
            if today == 3 or today >= 10 and (today - 10) % CENSUS_DAYS == 0 or today == DAYS:
                warp.speed(600); time.sleep(3); warp.speed(1)  # half an hour for things to settle
                c = census(procs, today, admin, tabs); rows += [c] if today >= 10 else []
                show = " ".join(f"{w} {c[w]['heap'] / 1048576:.1f}MB/{c[w]['goroutines']}g/{c[w]['open files']}f" for w in procs if w in c)
                print(f"day {today} ({(time.monotonic() - began) / 60:.0f} min, the last took {time.monotonic() - t0:.0f} s): {show}; errors {sum(errors.values())}", flush=True)
                for k, n in errors.most_common(5): print(f"   x{n} {k}", flush=True)
        warp.speed(1)
        grew = judge(rows)
        done["models copied from node to node"] = sum(open(f"{DIR}/{w}.log", errors="replace").read().count("model tiny-test stored") for w in procs if w != "ctl") - 3
        done["node drops and returns"] = open(DIR + "/ctl.log", errors="replace").read().count(") disconnected: ")
        print(f"\n{DAYS} days in {(time.monotonic() - began) / 60:.0f} minutes. Done: " + ", ".join(f"{n} {k}" for k, n in sorted(done.items())))
        for k, n in errors.most_common(25): print(f"  error x{n}: {k}")
        print("\nKept growing:\n  " + "\n  ".join(grew) if grew else "\nNothing kept growing.")
    finally:
        for p in procs.values(): p.send_signal(signal.SIGTERM)
        for p in procs.values():
            try: p.wait(20)
            except subprocess.TimeoutExpired: p.kill()
        subprocess.run(["pkill", "-f", f"^python3 {re.escape(DIR)}/n[0-9]/llama/"])  # a node that is stopped from outside leaves its model servers to systemd
        if not os.environ.get("YEAR_DIR"): shutil.rmtree(DIR, ignore_errors=True)
    sys.exit(bool(grew))


def seed(d):
    """The e2e rig's models and stand-in llama-server, answering faster than there: a year has some ten thousand answers."""
    shutil.copytree(HERE + "/e2e/fixtures/ctl-seed", d, dirs_exist_ok=True)
    rt = d + "/runtime/linux-x64-cpu"; meta = json.load(open(rt + "/runtime.json")); arc = next(f for f in os.listdir(rt) if f.endswith(".tar.gz"))
    os.makedirs(DIR + "/pack/llama-fake", exist_ok=True); exe = DIR + "/pack/llama-fake/llama-server"
    text = open(HERE + "/e2e/fake_llama_server.py").read()
    text = re.sub(r"time\.sleep\((.+?)\)(?=[;\n])", r"time.sleep(\1 * 0.01)", text).replace("STARTED < 1", "STARTED < 0.05")
    text = re.sub(r"with open\(os\.path\.join\(os\.environ\.get\(\"OUTPOST_E2E_DIR\", \"\.\"\), \"prompts\.log\".*\n.*\n", "pass\n", text)  # it would fill the disk
    compile(text, exe, "exec")  # a stand-in that does not start would make a year without a single answer
    open(exe, "w").write(text); os.chmod(exe, 0o755)
    with tarfile.open(f"{rt}/{arc}", "w:gz") as t: t.add(DIR + "/pack/llama-fake", "llama-fake")
    b = open(f"{rt}/{arc}", "rb").read(); meta["sha256"], meta["bytes"] = hashlib.sha256(b).hexdigest(), len(b)
    json.dump(meta, open(rt + "/runtime.json", "w"))


if __name__ == "__main__":
    main()
