# Many accounts on one controller at the same time (no browser). ACCOUNTS (20) people, each signed in from two browsers and with an
# API token, on NODES (3) nodes with one model slot each:
#   1. sign-in      everyone signs in from both browsers in the same moment, from one address, as behind a reverse proxy;
#   2. mixed work   for SECS (45) seconds they all chat, ask over the API, upload and search Artifacts, add memories, search,
#                   start projects and tasks, change settings, and an admin changes nodes and accounts. Every person's text
#                   carries a mark of their own: no answer, list or live stream may ever show somebody else's, every answer
#                   must hold the mark of the question it answers, and both browsers of a person must see the same;
#   3. fairness     one person sends HOG (12) chats and API requests at once, then everyone else asks one thing: the
#                   others must not have to wait until the first person's pile is done.
# Light pages (the state, chat list, own account) are timed all the while: p95 must stay under LIMIT_MS (1000), so that
# nobody's work holds up everybody's pages. With a controller built with the race detector (OUTPOST_E2E_RACE=1 sh
# testing/e2e/run.sh up) any race report in its log fails the run as well. Removes its accounts' items, nodes and the
# accounts' access again. About 3 minutes.
import collections, http.client, json, os, random, re, shutil, signal, ssl, subprocess, sys, threading, time
E = os.path.abspath(os.environ.get("OUTPOST_E2E_DIR", ".")) + "/"
CTX = ssl._create_unverified_context()
ACCOUNTS, NODES, SECS, HOG = (int(os.environ.get(k, d)) for k, d in (("ACCOUNTS", 20), ("NODES", 3), ("SECS", 45), ("HOG", 12)))
LIMIT_MS = float(os.environ.get("LIMIT_MS", 1000))
RUN = "%05d" % (time.time() % 100000)
MARK = re.compile(r"mark-%s-(\d\d)-" % RUN)
bad, light, codes = [], collections.defaultdict(list), collections.Counter()

class Client:
    """One browser or API client: its own cookie or token, and a check of everything it is sent."""
    def __init__(self, who, token=""):
        self.who, self.cookie, self.token, self.local = who, "", token, threading.local()
    def raw(self, method, path, body=None, timeout=330, ctype="application/json"):
        data = body if isinstance(body, (bytes, type(None))) else json.dumps(body).encode()
        h = {"Content-Type": ctype}
        if self.cookie: h["Cookie"] = self.cookie
        if self.token: h["Authorization"] = "Bearer " + self.token
        for again in (True, False):
            c = getattr(self.local, "c", None) or http.client.HTTPSConnection("127.0.0.1", 18460, context=CTX, timeout=timeout)
            self.local.c = c
            try:
                c.request(method, path, data, h); r = c.getresponse(); b = r.read(); break
            except (http.client.RemoteDisconnected, BrokenPipeError, ConnectionResetError):
                c.close(); self.local.c = None  # a kept connection the server had closed
                if not again: raise
        for v in r.headers.get_all("Set-Cookie") or []:
            self.cookie = v.split(";")[0]
        text = b.decode("utf-8", "replace")
        self.seen(f"{method} {path}", text)
        codes[r.status] += 1
        return r.status, text
    def seen(self, what, text):
        if self.who is None: return  # the admin's node and account work
        for n in set(MARK.findall(text)):
            if int(n) != self.who: bad.append(f"account {self.who} was shown account {n}'s text by {what}")
    def call(self, method, path, body=None, ok=(200, 201, 202), **kw):
        st, text = self.raw(method, path, body, **kw)
        if st not in ok:
            bad.append(f"account {self.who}: {method} {path}: {st} {text[:160]}")
            return {}
        try: return json.loads(text) if text else {}
        except ValueError: return {"text": text}

def together(fns):
    ts = [threading.Thread(target=f, daemon=True) for f in fns]
    for t in ts: t.start()
    for t in ts: t.join()

def until(what, ok, secs=90):
    end = time.time() + secs
    while time.time() < end:
        v = ok()
        if v: return v
        time.sleep(0.4)
    raise SystemExit("timed out: " + what)

class Person:
    def __init__(self, n):
        self.n, self.name, self.a, self.b, self.k = n, f"load{RUN}{n:02d}", Client(n), Client(n), 0
        self.waits, self.chats, self.tasks, self.lock = [], [], [], threading.Lock()
    def mark(self):
        with self.lock: self.k += 1; return f"mark-{RUN}-{self.n:02d}-{self.k:03d}"
    def ask(self, chat=None):
        """One chat message, read back in the other browser. The stub answers a message with ```html in it word for word."""
        m, t = self.mark(), time.time()
        text = f"{m}\n```html\n<p>{m}</p>\n```"
        if chat: self.a.call("POST", f"/api/chats/{chat}/messages", {"text": text})
        else:
            chat = self.a.call("POST", "/api/chats", {"text": text}).get("id")
            if not chat: return None
            self.chats.append(chat)
        while True:
            d = self.b.call("GET", f"/api/chats/{chat}")
            if not d: return chat
            if not d.get("busy"): break
            if time.time() - t > 600: bad.append(f"account {self.n}: a chat never ended"); return chat
            time.sleep(0.4)
        last = d["messages"][-1]
        if last.get("error"): bad.append(f"account {self.n}: a chat failed after {time.time() - t:.0f} s: {last['error']}")
        elif m not in last.get("text", ""): bad.append(f"account {self.n}: the answer to {m} is not its own: {last.get('text', '')[:80]!r}")
        self.waits.append(time.time() - t)
        return chat
    def api(self):
        m, t = self.mark(), time.time()
        d = self.t.call("POST", "/v1/chat/completions", {"model": "tiny-test", "messages": [{"role": "user", "content": f"```html\n{m}\n```"}]})
        if d and m not in d["choices"][0]["message"]["content"]: bad.append(f"account {self.n}: an API answer is not its own")
        self.waits.append(time.time() - t)

def listen(p, chat, stop):
    """A second browser's live stream of the account's state."""
    c = http.client.HTTPSConnection("127.0.0.1", 18460, context=CTX, timeout=5)
    c.request("GET", chat, headers={"Cookie": p.b.cookie}); r = c.getresponse()
    while not stop.is_set():
        try: line = r.fp.readline()
        except TimeoutError: return
        if not line: return
        p.b.seen("the live stream", line.decode("utf-8", "replace"))
    c.close()

def main():
    adm = Client(None)
    adm.call("POST", "/api/login", {"password": open(E + "pw.txt").read().strip()})
    nodes = lambda: {n["id"]: n for n in adm.call("GET", "/api/state")["nodes"] if n["online"]}
    before, procs = set(nodes()), []
    people = [Person(i) for i in range(ACCOUNTS)]
    try:
        for i in range(NODES - len(before)):
            d = E + f"load-node{i}"; os.makedirs(d, exist_ok=True)
            procs.append((subprocess.Popen([E + "outpost", "node", "--data", d, "--join", adm.call("POST", "/api/tokens", {})["token"]],
                stdout=open(d + ".log", "w"), stderr=subprocess.STDOUT, cwd=E, start_new_session=True), d))
            until("a node to join", lambda: len(nodes()) >= len(before) + i + 1)
        for i in set(nodes()) - before: adm.call("POST", f"/api/nodes/{i}/load", {"name": "tiny-test", "ctx": 8192})
        until("the models", lambda: all((n.get("heartbeat") or {}).get("inference_ready") and not n.get("benching") for n in nodes().values()), 150)

        # 1. sign-in
        def invite(p):
            p.a.call("POST", "/api/invite/" + adm.call("POST", "/api/users", {"name": p.name})["invite"].split("/")[-1], {"password": "pw " + p.name})
        together([lambda p=p: invite(p) for p in people])
        t = time.time()
        together([lambda p=p, c=c: c.call("POST", "/api/login", {"name": p.name, "password": "pw " + p.name}) for p in people for c in (p.a, p.b)])
        print(f"sign-in: {2 * ACCOUNTS} at once took {time.time() - t:.1f} s", flush=True)
        if bad: return
        for p in people: p.t = Client(p.n, p.a.call("POST", "/api/apitokens", {"name": "load", "scope": "chat"})["token"])

        # 2. mixed work
        stop = threading.Event()
        def person(p):
            rnd = random.Random(p.n)
            st = p.a.call("POST", "/api/stash", {"name": p.mark()}).get("id")
            pj = p.a.call("POST", "/api/projects", {"name": p.mark()}).get("id")
            chat = None
            while not stop.is_set():
                do = rnd.choice(["chat", "chat", "chat", "api", "upload", "find", "memory", "search", "prefs", "task", "project"])
                if do == "chat": chat = p.ask(chat if rnd.random() < 0.5 else None)
                elif do == "api": p.api()
                elif do == "upload": p.a.call("POST", f"/api/stash/{st}/resources?name={p.mark()}.md", (f"# Notes {p.mark()}\n\n" + "The pump warranty lasts twelve months. " * 40).encode(), ctype="text/markdown")
                elif do == "find": p.b.call("POST", f"/api/stash/{st}/search", {"q": "pump warranty", "k": 5})
                elif do == "memory": p.a.call("POST", "/api/memory", {"text": "Likes " + p.mark()}); p.b.call("GET", "/api/memory")
                elif do == "search": p.b.call("GET", "/api/search?q=mark-" + RUN)
                elif do == "prefs": p.a.call("POST", "/api/me/prefs", {"chat_instructions": p.mark()})
                elif do == "project" and pj: p.b.call("GET", f"/api/projects/{pj}/overview")
                elif do == "task" and not p.tasks:
                    d = p.a.call("POST", "/api/tasks", {"prompt": f"Build a word counter {p.mark()}", "planner": "auto"})
                    if d: p.tasks.append(d["id"])
                for path in ("/api/chats", "/api/tasks", "/api/groups", "/api/stash", "/api/projects"): p.b.call("GET", path)
        def pages(p):
            while not stop.is_set():
                for path in ("/api/me", "/api/state", "/api/chats"):
                    t = time.time(); p.b.call("GET", path); light[path].append((time.time() - t) * 1000)
                time.sleep(1)
        def admin():
            k = 0
            while not stop.is_set():
                k += 1; n = sorted(nodes())[k % len(nodes())]
                adm.call("POST", f"/api/nodes/{n}/settings", {"exec_enabled": k % 2 == 0})
                adm.call("POST", "/api/users", {"name": f"tmp{RUN}{k}"})
                for path in ("/api/users", "/api/audit", "/api/models"): adm.call("GET", path)
                time.sleep(1)
        ts = [threading.Thread(target=f, args=(p,), daemon=True) for p in people for f in (person, pages)] + [threading.Thread(target=admin, daemon=True)]
        ts += [threading.Thread(target=listen, args=(p, "/api/state/events", stop), daemon=True) for p in people]
        for x in ts: x.start()
        time.sleep(SECS); stop.set()
        for x in ts: x.join(660)
        waits = sorted(w for p in people for w in p.waits)
        print(f"mixed work: {len(waits)} answers, wait median {waits[len(waits) // 2]:.0f} s, longest {waits[-1]:.0f} s; replies by code {dict(codes)}", flush=True)
        for path, ms in sorted(light.items()):
            ms.sort(); p95 = ms[int(len(ms) * 0.95)]
            print(f"  {path}: {len(ms)} reads, median {ms[len(ms) // 2]:.0f} ms, p95 {p95:.0f} ms, longest {ms[-1]:.0f} ms", flush=True)
            if p95 > LIMIT_MS: bad.append(f"{path} took {p95:.0f} ms at p95 while everyone worked")
        def end_tasks(p):
            for i in p.tasks: p.a.call("POST", f"/api/tasks/{i}/cancel", {}, ok=(200, 409))
        together([lambda p=p: end_tasks(p) for p in people])

        # 3. fairness
        for p in people: p.waits = []
        hog, rest = people[0], people[1:]
        pile = [threading.Thread(target=hog.ask if i % 2 else hog.api, daemon=True) for i in range(HOG)]
        for x in pile: x.start()
        time.sleep(1.5)
        together([p.ask if p.n % 2 else p.api for p in rest])
        for x in pile: x.join(660)
        mine, theirs = sorted(hog.waits), sorted(p.waits[0] for p in rest if p.waits)
        print(f"fairness: the others waited {theirs[0]:.0f} to {theirs[-1]:.0f} s (median {theirs[len(theirs) // 2]:.0f}); the person with {HOG} at once up to {mine[-1]:.0f} s", flush=True)
        ahead = sum(1 for w in mine if w < theirs[len(theirs) // 2])
        if theirs[-1] > mine[-1]: bad.append(f"somebody with one request waited {theirs[-1]:.0f} s, longer than the whole pile of {HOG} took")
        if ahead > NODES * 2: bad.append(f"{ahead} of one person's {HOG} requests were answered before half of the others got their only one")
    finally:
        for p in people:
            if p.a.cookie:
                for i in p.chats: p.a.raw("DELETE", f"/api/chats/{i}")
                for i in p.tasks: p.a.raw("DELETE", f"/api/tasks/{i}")
                for kind in ("projects", "stash"):
                    d = json.loads(p.a.raw("GET", f"/api/{kind}")[1])
                    for x in (d.get("stashes", []) if isinstance(d, dict) else d): p.a.raw("DELETE", f"/api/{kind}/{x['id']}")
        for u in adm.call("GET", "/api/users") or []:
            if RUN in u["name"]: adm.raw("POST", f"/api/users/{u['id']}", {"disabled": True})
        for proc, d in procs:
            os.killpg(proc.pid, signal.SIGTERM)
            try: proc.wait(20)
            except subprocess.TimeoutExpired: os.killpg(proc.pid, signal.SIGKILL); proc.wait()
            shutil.rmtree(d, ignore_errors=True)
        for i in set(nodes()) - before if not procs else [n["id"] for n in adm.call("GET", "/api/state")["nodes"] if n["id"] not in before]:
            adm.raw("DELETE", f"/api/nodes/{i}")
        races = open(E + "ctl.log", errors="replace").read().count("WARNING: DATA RACE")
        if races: bad.append(f"{races} data races in the controller's log")
        if bad:
            for b, n in collections.Counter(bad).most_common(25): print(f"FAIL x{n}: {b}")
            sys.exit(1)
        print("PASS")

if __name__ == "__main__": main()
