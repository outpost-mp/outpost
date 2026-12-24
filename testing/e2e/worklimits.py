# How much work Outpost can take (no browser; docs/roadmap/work-limits.md). Each part makes something much bigger than usual
# and checks that it still works and that light pages (the state, the chat list, own account) stay quick meanwhile:
#   files      a project with FILES (12000) files: a task on it is built and its tests run on the node, which once failed because
#              all the files went to the node in one message;
#   sheet      a spreadsheet of ROWS (500000) rows is read from its start, not as an empty file;
#   knowledge  DOCS (150) files of 30 KB in one Artifacts folder: indexed without writing the whole index again after each one;
#   tasks      TASKS (300) tasks at once: while they wait for a node the controller is nearly idle, and stopping them all works.
# Bigger sizes find the next limit: FILES=100000 DOCS=500 TASKS=1000 python3 testing/e2e/worklimits.py files knowledge
# Names on the command line run just those parts. About a minute. Removes what it made.
import base64, http.client, io, json, os, random, ssl, sys, threading, time, zipfile
E = os.path.abspath(os.environ.get("OUTPOST_E2E_DIR", ".")) + "/"
CTX = ssl._create_unverified_context()
FILES, ROWS, DOCS, TASKS = (int(os.environ.get(k, d)) for k, d in (("FILES", 12000), ("ROWS", 500000), ("DOCS", 150), ("TASKS", 300)))
LIMIT_MS = float(os.environ.get("LIMIT_MS", 1000))
bad = []

class Client:
    def __init__(self):
        self.cookie, self.local = "", threading.local()
        self.call("POST", "/api/login", {"password": open(E + "pw.txt").read().strip()})
    def raw(self, method, path, body=None, ctype="application/json"):
        data = body if isinstance(body, (bytes, type(None))) else json.dumps(body).encode()
        h = {"Content-Type": ctype, "Cookie": self.cookie}
        for again in (True, False):
            c = getattr(self.local, "c", None) or http.client.HTTPSConnection("127.0.0.1", 18460, context=CTX, timeout=300)
            self.local.c = c
            try:
                c.request(method, path, data, h); r = c.getresponse(); b = r.read(); break
            except (http.client.RemoteDisconnected, BrokenPipeError, ConnectionResetError):
                c.close(); self.local.c = None
                if not again: raise
        for v in r.headers.get_all("Set-Cookie") or []: self.cookie = v.split(";")[0]
        return r.status, b
    def call(self, method, path, body=None, **kw):
        st, b = self.raw(method, path, body, **kw)
        if st >= 300: raise SystemExit(f"FAILED: {method} {path}: {st} {b[:300]}")
        try: return json.loads(b) if b else {}
        except ValueError: return {}

def controller():
    for p in os.listdir("/proc"):
        try:
            a = open(f"/proc/{p}/cmdline").read().split("\0") if p.isdigit() else []
        except OSError: continue
        if len(a) > 1 and os.path.basename(a[0]) == "outpost" and a[1] == "controller" and E + "ctl" in " ".join(a): return p
    raise SystemExit("FAILED: no controller of this rig is running")

def cpu(pid):
    f = open(f"/proc/{pid}/stat").read().rsplit(")", 1)[1].split()
    return (int(f[11]) + int(f[12])) / os.sysconf("SC_CLK_TCK")
def peak(pid): return int(open(f"/proc/{pid}/status").read().split("VmHWM:")[1].split()[0]) // 1024
def written(pid): return int(open(f"/proc/{pid}/io").read().split("wchar: ")[1].split()[0]) / 1e6

class Watch:
    """Times light pages, and the controller's work, while a part runs."""
    def __init__(self, name): self.name = name
    def __enter__(self):
        self.pid = controller()
        try: open(f"/proc/{self.pid}/clear_refs", "w").write("5")  # start the peak anew
        except OSError: pass
        self.t0, self.c0, self.w0, self.ms, self.stop = time.time(), cpu(self.pid), written(self.pid), [], False
        def look():
            c = Client()
            while not self.stop:
                for p in ("/api/state", "/api/chats", "/api/me"):
                    t = time.time(); c.call("GET", p); self.ms.append((time.time() - t) * 1000)
                time.sleep(0.1)
        self.th = threading.Thread(target=look, daemon=True); self.th.start()
        return self
    def __exit__(self, *exc):
        self.stop = True; self.th.join()
        ms = sorted(self.ms); p95 = ms[int(len(ms) * .95)]
        self.wrote = written(self.pid) - self.w0
        print(f"{self.name}: {time.time() - self.t0:.0f} s, controller {cpu(self.pid) - self.c0:.1f} s of CPU, {peak(self.pid)} MB of memory at most, "
              f"{self.wrote:.0f} MB written; light pages p95 {p95:.0f} ms, slowest {ms[-1]:.0f} ms", flush=True)
        if p95 > LIMIT_MS: bad.append(f"{self.name}: light pages took {p95:.0f} ms (p95)")

def wait(what, f, secs):
    end = time.time() + secs
    while time.time() < end:
        v = f()
        if v: return v
        time.sleep(0.25)
    raise SystemExit(f"FAILED: {what}: not after {secs} s")

def files(c):
    p = c.call("POST", "/api/projects", {"name": f"Many files {time.time():.0f}"})["id"]
    repo = E + f"ctl/projects/{p}/repo/"
    text = ("package p\n\n// F does work.\nfunc F(a int) int {\n\treturn a\n}\n" + "// " + "a line of comment \n// " * 130)
    for i in range(FILES):
        d = repo + f"m{i // 2500}/pkg{i // 50}/"
        if i % 50 == 0: os.makedirs(d, exist_ok=True)
        open(d + f"file{i}.go", "w").write(f"// {i}\n" + text)
    with Watch(f"{FILES} files ({FILES * len(text) // 10**6} MB) in a project"):
        t = c.call("POST", "/api/tasks", {"prompt": "Build a word counter", "planner": "claude", "project": p, "cap_usd": 900})["id"]
        st = lambda *want: (lambda d: d if d["status"] in want else None)(c.call("GET", "/api/tasks/" + t))
        d = wait("the plan", lambda: st("awaiting_approval", "failed", "paused_cap"), 120)
        if d["status"] == "awaiting_approval":
            c.call("POST", f"/api/tasks/{t}/approve", {})
            d = wait("the task", lambda: st("done", "failed", "paused_cap"), 300)
        if d["status"] != "done" or d.get("test_status") != "passed":
            bad.append(f"files: the task is {d['status']}, its tests {d.get('test_status')}: " + " | ".join(e["text"][:200] for e in d.get("events", [])[-4:]))
    c.call("DELETE", "/api/tasks/" + t); c.raw("DELETE", "/api/projects/" + p)

def sheet(c):
    s = io.StringIO()
    s.write('<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>')
    for i in range(1, ROWS + 1):
        s.write(f'<row r="{i}"><c r="A{i}"><v>{i}</v></c><c r="B{i}" t="inlineStr"><is><t>otter number {i}</t></is></c><c r="C{i}"><v>{i * 3}</v></c></row>')
    s.write("</sheetData></worksheet>")
    z = io.BytesIO()
    with zipfile.ZipFile(z, "w", zipfile.ZIP_DEFLATED, compresslevel=1) as f:
        f.writestr("xl/workbook.xml", '<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheets><sheet name="S" sheetId="1"/></sheets></workbook>')
        f.writestr("xl/worksheets/sheet1.xml", s.getvalue())
    with Watch(f"a spreadsheet of {ROWS} rows ({len(z.getvalue()) >> 20} MB)"):
        d = c.call("POST", "/api/chats", {"text": "Summarize this", "docs": [{"name": "big.xlsx", "data": base64.b64encode(z.getvalue()).decode()}]})
        doc = c.call("GET", "/api/chats/" + d["id"])["messages"][0]["docs"][0]
        if doc.get("words", 0) < 1000: bad.append(f"sheet: only {doc.get('words')} words were read")
        wait("the answer", lambda: not c.call("GET", "/api/chats/" + d["id"]).get("busy"), 120)
    c.call("DELETE", "/api/chats/" + d["id"])

def knowledge(c):
    r = random.Random(3)
    words = ["".join(r.choice("etaoinshrdlu") for _ in range(2 + i % 9)) for i in range(3000)]
    s = c.call("POST", "/api/stash", {"name": f"Many files {time.time():.0f}"})["id"]
    with Watch(f"{DOCS} files in an Artifacts folder") as w:
        for i in range(DOCS):
            c.call("POST", f"/api/stash/{s}/resources?name=doc{i}.md", (f"marker{i} " + " ".join(r.choice(words) for _ in range(4500))).encode(), ctype="text/plain")
        slow, state = 0, {}
        def ready():
            nonlocal slow, state
            t = time.time(); c.call("POST", f"/api/stash/{s}/search", {"q": "marker3", "k": 4}); slow = max(slow, time.time() - t)
            state = c.call("GET", f"/api/stash/{s}")["stash"]
            return state["status"] != "indexing"
        wait("indexing", ready, 240)
        if state["status"] != "ready" or state.get("failed"): bad.append(f"knowledge: {state}")
        hits = c.call("POST", f"/api/stash/{s}/search", {"q": f"marker{DOCS - 1}", "k": 4})["hits"]
        if not any(f"marker{DOCS - 1} " in h["t"] for h in hits): bad.append("knowledge: the last file is not found")
    size = sum(os.path.getsize(E + f"ctl/stash/{s}/{f}") for f in ("passages.json", "vectors.bin")) / 1e6
    print(f"  the index is {size:.0f} MB, slowest search while indexing {slow * 1000:.0f} ms")
    if w.wrote > 60 + 25 * size: bad.append(f"knowledge: {w.wrote:.0f} MB written for an index of {size:.0f} MB")
    c.call("DELETE", "/api/stash/" + s)

def tasks(c):
    ids, lock = [], threading.Lock()
    def spread(f, items):
        def work(part):
            for x in part: f(x)
        ts = [threading.Thread(target=work, args=(items[k::8],)) for k in range(8)]
        for t in ts: t.start()
        for t in ts: t.join()
    def make(i):
        t = c.call("POST", "/api/tasks", {"prompt": f"Build a word counter {i}", "planner": "claude", "cap_usd": 900})["id"]
        with lock: ids.append(t)
    with Watch(f"{TASKS} tasks at once"):
        spread(make, list(range(TASKS)))
        approved = set()
        def go():
            todo = [t["id"] for t in c.call("GET", "/api/tasks") if t["id"] in ids and t["status"] == "awaiting_approval" and t["id"] not in approved]
            spread(lambda i: c.raw("POST", f"/api/tasks/{i}/approve", {}), todo); approved.update(todo)
            return len(approved) >= TASKS
        wait("the plans", go, 120)
        pid = controller(); time.sleep(2); before = cpu(pid); time.sleep(10); used = (cpu(pid) - before) / 10
        print(f"  while they wait for a node the controller uses {used * 100:.0f}% of one processor core")
        if used > 0.8: bad.append(f"tasks: the controller uses {used * 100:.0f}% of a core while {TASKS} tasks wait")
        spread(lambda i: (c.raw("POST", f"/api/tasks/{i}/cancel", {}), c.raw("DELETE", f"/api/tasks/{i}")), ids)
        left = [t for t in c.call("GET", "/api/tasks") if t["id"] in ids]
        if left: bad.append(f"tasks: {len(left)} are still there after deleting them")

c = Client()
for part in (files, sheet, knowledge, tasks):
    if len(sys.argv) < 2 or part.__name__ in sys.argv[1:]: part(c)
if bad: raise SystemExit("FAILED:\n  " + "\n  ".join(bad))
print("OK: the big project, spreadsheet, Artifacts folder and pile of tasks all work")
