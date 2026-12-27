#!/usr/bin/env python3
# Random whole-cluster actions until something breaks. Earlier drills each test one kind of trouble; the faults they
# miss come from features meeting each other: a load beside a restart, a task's model beside a pause, a deleted
# project beside a message on its way. This drill starts a real controller and NODES (3) real nodes on 127.0.0.1
# (stub Claude, stand-in llama-server, no model or key needed) and plays a long random list of actions on them:
#
#   models    load, unload, load another model over the running one
#   chats     new chat (quick or slow answer, on any node, on one node, in a project), another message, the answer
#             again, Stop, delete, a request over the outside API
#   tasks     new task (planned by the stub Claude or by a node), with or without models of its own, cancel, resume,
#             a message, delete; plans are approved a moment after they appear, as a person would
#   projects  new project, a question in its chat, a task from its chat, delete
#   nodes     pause (let work finish, or now), resume, restart, kill and start again, remove and add again
#   controller  restart, kill and start again
#
# Every so often, and at the end, it lets the cluster come to rest (starts stopped nodes again, resumes paused ones,
# waits for work to end) and checks rules that must always hold:
#
#   loaded      what the controller says a node runs is what the node's model server process is
#   stuck       no chat stays busy, no task stays planning or running, no node operation stays under way
#   deleted     a deleted chat, task or project is gone and has no work running for it
#   own-model   a model a person loaded on a node is still the one loaded there (no task or chat took it away)
#   answer      every message has an answer or a clear error, every outside API request ended, no reply was a
#               server error or without words
#   leftover    no slot held, nobody in line, no model setup, no job, no loan to a task is left behind
#   crash       no process ended by a fault, no data race (with --race)
#
# A run is a seed: the list of actions comes from it alone, so `--seed N` plays the same list again (timing still
# differs from run to run, so a fault that needs luck may need a few plays). A failed run is written to a file,
# `--replay FILE` plays it, and `--shrink FILE` cuts it down to a short list that still breaks the same rule.
#
#   python3 testing/cluster_drill.py                    # one run of 60 actions with a seed from the clock
#   python3 testing/cluster_drill.py --seed 7 --steps 200
#   python3 testing/cluster_drill.py --runs 20          # seeds 1..20, stops at the first failure
#   python3 testing/cluster_drill.py --replay testing/drill-run/fail-7.json --times 3
#   python3 testing/cluster_drill.py --shrink testing/drill-run/fail-7.json
#
# --bin FILE uses a program that is already built (with -tags e2e) instead of building one into --dir.
# --port P (18560) is the first of two ports; runs side by side need ports ten apart and their own --dir.
# State is in testing/drill-run/ (git-ignored). The nightly version is testing/e2e/drill.py.
import argparse, datetime, hashlib, http.client, json, os, random, re, shutil, signal, socket, ssl, subprocess, sys, tarfile, threading, time

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(HERE)
CTX = ssl._create_unverified_context()
MODELS = ["tiny-test", "tiny-two"]
REST = {"done", "failed", "cancelled", "interrupted", "awaiting_answers", "awaiting_approval", "paused_cap"}
PW = "drill-test-password"

# kind -> weight. a and b are numbers the action turns into "the a-th node", "the b-th chat" when it runs, so a list
# stays playable after steps were cut out of it.
WEIGHTS = {
    "load": 8, "unload": 5, "swap": 5,
    "chat": 8, "chat_slow": 6, "chat_node": 4, "chat_project": 3, "chat_more": 6, "chat_again": 3, "chat_stop": 4, "chat_delete": 4, "api": 5,
    "task": 5, "task_models": 4, "task_cancel": 3, "task_resume": 2, "task_msg": 2, "task_delete": 3,
    "project": 2, "project_ask": 3, "project_task": 2, "project_delete": 2,
    "pause": 3, "pause_now": 2, "resume": 3, "node_restart": 3, "node_kill": 3, "node_remove": 2, "node_add": 2,
    "ctl_restart": 2, "ctl_kill": 1,
    "rest": 5,
}
PAUSES = [0, 0, 0.2, 0.5, 1, 2, 4]


def make_steps(seed, n):
    rnd = random.Random(seed)
    kinds, weights = list(WEIGHTS), list(WEIGHTS.values())
    return [[rnd.choices(kinds, weights)[0], rnd.randrange(1000), rnd.randrange(1000), rnd.choice(PAUSES)] for _ in range(n)]


def when(t):
    """An RFC 3339 time from the controller, as seconds."""
    try: return datetime.datetime.fromisoformat(re.sub(r"(\.\d{6})\d+", r"\1", (t or "").replace("Z", "+00:00"))).timestamp()
    except ValueError: return 0


class Broke(Exception):
    """The drill itself could not go on (not a broken rule)."""


class Cluster:
    built = False

    def __init__(self, a, log):
        self.a, self.log = a, log
        self.dir = os.path.abspath(a.dir)
        self.port = a.port
        self.url = f"https://127.0.0.1:{self.port}"
        self.cookie = ""
        self.bad = []            # (rule, text)
        self.slots = []          # per node slot: {"dir", "proc", "id", "intent"}
        self.chats, self.tasks, self.projects = [], [], []
        self.gone = {"chat": [], "task": [], "project": []}
        self.sent = {}           # chat id -> user messages sent
        self.chat_project = {}   # chat id -> its project, if any
        self.restarts = []       # when the controller was down: (from, to)
        self.api_threads = []
        self.ctl = self.claude = None
        self.stop_driver = threading.Event()
        self.k = 0
        self.local = threading.local()
        self.down = threading.Event()   # the controller is being restarted: failed calls are no fault
        self.env = {**os.environ,
            "OUTPOST_E2E_DIR": self.dir,
            "OUTPOST_ANTHROPIC_URL": f"http://127.0.0.1:{self.port + 1}",
            "OUTPOST_TEST_DDG": f"http://127.0.0.1:{self.port + 1}/ddg",
            "OUTPOST_TEST_HF": f"http://127.0.0.1:{self.port + 1}/hf",
            "OUTPOST_GITHUB_API": "http://127.0.0.1:1", "OUTPOST_NO_PYLIBS": "1",
            "OUTPOST_TEST_LOAN": "2s,6s,10s"}

    # ---- processes ----
    def build(self):
        self.bin = os.path.join(self.dir, "outpost")
        if self.a.bin:                      # a program built with -tags e2e, as testing/e2e/run.sh builds it
            os.makedirs(self.dir, exist_ok=True)
            if not os.path.exists(self.bin) or os.path.getmtime(self.bin) < os.path.getmtime(self.a.bin): shutil.copy2(self.a.bin, self.bin)
            return
        if self.built: return               # once per run of the drill; go build itself is quick when nothing changed
        os.makedirs(self.dir, exist_ok=True)
        cmd = ["go", "build", "-tags", "e2e", "-o", self.bin, "./cmd/outpost"]
        env = {**os.environ, "CGO_ENABLED": "0"}
        if self.a.race:
            cmd.insert(2, "-race"); env["CGO_ENABLED"] = "1"
        subprocess.run(cmd, cwd=ROOT, env=env, check=True)
        Cluster.built = True

    def spawn(self, args, logname):
        return subprocess.Popen(args, cwd=self.dir, env=self.env, stdout=open(os.path.join(self.dir, logname), "ab"),
                                stderr=subprocess.STDOUT, start_new_session=True)

    def end(self, proc, sig=signal.SIGTERM, wait=20):
        """End a process and everything it started, as a service manager does."""
        if proc is None or getattr(proc, "ended", False): return
        proc.ended = True                   # its number may belong to somebody else after this
        if proc.poll() is not None:
            try: os.killpg(proc.pid, signal.SIGKILL)   # what it left behind in its group
            except OSError: pass
            return
        try: os.killpg(proc.pid, sig)
        except OSError: pass
        try: proc.wait(wait)
        except subprocess.TimeoutExpired: pass
        try: os.killpg(proc.pid, signal.SIGKILL)   # what is left of its group
        except OSError: pass
        proc.wait()

    def start_ctl(self):
        self.ctl = self.spawn([self.bin, "controller", "--listen", f"127.0.0.1:{self.port}", "--advertise", self.url,
                               "--data", os.path.join(self.dir, "ctl")], "ctl.log")

    def start_node(self, s, token=None):
        args = [self.bin, "node", "--data", s["dir"]] + (["--join", token] if token else [])
        s["proc"] = self.spawn(args, os.path.basename(s["dir"]) + ".log")

    def up(self):
        mark = os.path.join(self.dir, "cluster-drill-folder")
        if os.path.isdir(self.dir) and os.listdir(self.dir) and not os.path.exists(mark):
            raise SystemExit(f"{self.dir} is not empty and was not made by this drill: give --dir an empty or new folder")
        os.makedirs(self.dir, exist_ok=True); open(mark, "w").close()
        for port in (self.port, self.port + 1):
            with socket.socket() as sk:
                if sk.connect_ex(("127.0.0.1", port)) == 0: raise SystemExit(f"port {port} is in use: another run, or pick --port")
        for name in os.listdir(self.dir):
            if name not in ("outpost", "cluster-drill-folder"):
                p = os.path.join(self.dir, name)
                shutil.rmtree(p) if os.path.isdir(p) else os.remove(p)
        self.build()
        seed, ctl = os.path.join(HERE, "e2e", "fixtures", "ctl-seed"), os.path.join(self.dir, "ctl")
        shutil.copytree(seed, ctl)
        # the stand-in llama-server rides in a stub llama.cpp archive, as in testing/e2e/run.sh
        rt, arc = os.path.join(ctl, "runtime", "linux-x64-cpu"), "llama-b99999-bin-ubuntu-x64.tar.gz"
        pack = os.path.join(self.dir, "pack", "llama-fake"); os.makedirs(pack)
        shutil.copy(os.path.join(HERE, "e2e", "fake_llama_server.py"), os.path.join(pack, "llama-server"))
        os.chmod(os.path.join(pack, "llama-server"), 0o755)
        with tarfile.open(os.path.join(rt, arc), "w:gz") as t: t.add(pack, "llama-fake")
        b = open(os.path.join(rt, arc), "rb").read(); m = json.load(open(os.path.join(rt, "runtime.json")))
        m["sha256"], m["bytes"] = hashlib.sha256(b).hexdigest(), len(b)
        json.dump(m, open(os.path.join(rt, "runtime.json"), "w"))
        # a second model, so that there is something to change to
        two = os.path.join(ctl, "models", "tiny-two"); shutil.copytree(os.path.join(ctl, "models", "tiny-test"), two)
        m = json.load(open(os.path.join(two, "model.json"))); m["name"], m["label"] = "tiny-two", "Second tiny test model"
        json.dump(m, open(os.path.join(two, "model.json"), "w"))

        self.claude = self.spawn([sys.executable, os.path.join(HERE, "e2e", "mock_claude.py"), str(self.port + 1)], "claude.log")
        self.start_ctl()
        self.until("the controller to start", lambda: "no admin password yet" in self.read_log("ctl.log"), 30)
        self.raw("POST", "/api/setup", {"password": PW})
        self.call("POST", "/api/settings", {"anthropic_key": "sk-test-key", "default_planner": "claude", "default_cap_usd": 2, "setup_wizard_done": True})
        for i in range(self.a.nodes):
            s = {"dir": os.path.join(self.dir, f"node{i}"), "proc": None, "id": None, "intent": None, "n": i}
            self.slots.append(s)
            self.join(s)
        self.call("POST", f"/api/nodes/{self.slots[0]['id']}/settings", {"exec_enabled": True})
        for s in self.slots[:2]:
            self.call("POST", f"/api/nodes/{s['id']}/load", {"name": "tiny-test", "ctx": 4096}); s["intent"], s["at"] = "tiny-test", 0
        self.until("the first models", lambda: all(self.debug()["nodes"][s["id"]]["ready"] for s in self.slots[:2]), 120)
        threading.Thread(target=self.driver, daemon=True).start()

    def join(self, s):
        before = set(self.node_ids())
        os.makedirs(s["dir"], exist_ok=True)
        tok = self.call("POST", "/api/tokens", {})
        if not tok: raise Broke("the controller gave no join code")
        self.start_node(s, tok["token"])
        s["id"] = self.until("a node to join", lambda: next(iter(set(i for i, n in self.nodes().items() if n["online"]) - before), None), 60)
        s["intent"] = None

    def close(self):
        self.stop_driver.set()
        for s in self.slots: self.end(s["proc"], wait=5)
        self.end(self.ctl, wait=10); self.end(self.claude, wait=3)

    def read_log(self, name):
        try: return open(os.path.join(self.dir, name), errors="replace").read()
        except OSError: return ""

    # ---- HTTP ----
    def raw(self, method, path, body=None, timeout=60):
        data = None if body is None else json.dumps(body).encode()
        h = {"Content-Type": "application/json"}
        if self.cookie: h["Cookie"] = self.cookie
        c = http.client.HTTPSConnection("127.0.0.1", self.port, context=CTX, timeout=timeout)
        try:
            c.request(method, path, data, h); r = c.getresponse(); b = r.read()
        finally:
            c.close()
        for v in r.headers.get_all("Set-Cookie") or []:
            self.cookie = v.split(";")[0]
        return r.status, b.decode("utf-8", "replace")

    def call(self, method, path, body=None, ok=(), timeout=60):
        """A call that should work; `ok` are further codes that are a fair answer here. Returns the JSON, or None."""
        try:
            st, text = self.raw(method, path, body, timeout)
            if st == 401 and path != "/api/login":
                self.raw("POST", "/api/login", {"password": PW})
                st, text = self.raw(method, path, body, timeout)
        except (OSError, http.client.HTTPException) as e:
            if not self.down.is_set():
                self.bad.append(("answer", f"{method} {path}: no reply: {e!r}"))
            return None
        try: d = json.loads(text) if text.strip() else {}
        except ValueError: d = None
        told = isinstance(d, dict) and len(str(d.get("error") or "")) > 20 and not re.search(r"failed to write msg|closed network|EOF$|broken pipe|nil pointer", str(d.get("error")))
        if st >= 500 and not (st in (502, 503) and told):   # 502 and 503 with words a person can act on are fair
            self.bad.append(("answer", f"{method} {path}: {st} {text[:200]}"))
        elif st >= 400 and not (isinstance(d, dict) and str(d.get("error") or "").strip()):
            self.bad.append(("answer", f"{method} {path}: {st} without a reason: {text[:200]!r}"))
        if st >= 400:
            self.log(f"      {method} {path}: {st} {text[:140]}")
            return None
        return d

    def until(self, what, fn, secs):
        end, last = time.time() + secs, None
        while time.time() < end:
            try:
                v = fn()
                if v: return v
            except Exception as e:   # the controller may be starting
                last = e
            time.sleep(0.3)
        raise Broke(f"timed out after {secs} s waiting for {what}" + (f" ({last!r})" if last else ""))

    def quiet_get(self, path):
        try:
            st, text = self.raw("GET", path)
            if st == 401:
                self.raw("POST", "/api/login", {"password": PW}); st, text = self.raw("GET", path)
            return json.loads(text) if st == 200 else None
        except (OSError, http.client.HTTPException, ValueError):
            return None

    def nodes(self): return {n["id"]: n for n in (self.quiet_get("/api/state") or {}).get("nodes", [])}
    def node_ids(self): return list(self.nodes())
    def debug(self): return self.quiet_get("/api/debug/drill") or {"nodes": {}}

    def look(self, path):
        """A read at a rest: no answer is a finding, not an empty list."""
        d = self.quiet_get(path)
        if d is None: raise OSError(f"no answer from {path}")
        return d

    # ---- a person who approves plans ----
    def driver(self):
        while not self.stop_driver.wait(1.5):
            for t in self.quiet_get("/api/tasks") or []:
                want = next((x for x in self.tasks if x["id"] == t["id"]), None)
                if not want: continue
                try:
                    if want.get("hands_off") and t["status"] in REST: pass   # cancelled: its person leaves it alone
                    elif t["status"] == "interrupted":   # cut off by a controller restart: its person clicks Resume
                        self.raw("POST", f"/api/tasks/{t['id']}/resume", {})
                    elif t["status"] == "awaiting_answers":
                        self.raw("POST", f"/api/tasks/{t['id']}/answers", {"answers": {}, "note": "use your defaults"})
                    elif t["status"] not in REST:   # a question from the agent in the middle of its work
                        for m in (self.quiet_get(f"/api/tasks/{t['id']}") or {}).get("messages") or []:
                            if m.get("kind") == "agent_question" and m.get("pending"):
                                self.raw("POST", f"/api/tasks/{t['id']}/agent-answer", {"id": m["id"], "answer": "Yes"})
                    elif t["status"] == "awaiting_approval":
                        self.raw("POST", f"/api/tasks/{t['id']}/approve", {"auto_models": want["models"]})
                except (OSError, http.client.HTTPException):
                    pass

    # ---- actions ----
    def mark(self):
        self.k += 1
        return f"drill-{self.k:04d}"

    def pick(self, items, n):
        return items[n % len(items)] if items else None

    def live_slots(self):
        return [s for s in self.slots if s["id"]]

    def act(self, kind, a, b):
        s = self.pick(self.live_slots(), a)
        now = time.time() - 1
        if kind in ("load", "swap") and s:
            cur = (self.debug()["nodes"].get(s["id"]) or {}).get("loaded")
            name = MODELS[b % 2] if kind == "load" or cur not in MODELS else MODELS[1 - MODELS.index(cur)]
            if self.call("POST", f"/api/nodes/{s['id']}/load", {"name": name, "ctx": 4096}, timeout=30) is not None:
                s["intent"], s["at"] = name, now
            return f"node{s['n']} {name}"
        if kind == "unload" and s:
            if self.call("POST", f"/api/nodes/{s['id']}/unload", {}) is not None:
                s["intent"] = None
            return f"node{s['n']}"
        if kind in ("chat", "chat_slow", "chat_node", "chat_project"):
            m = self.mark()
            body = {"text": f"{m} slow write test: what is a hash map?" if kind == "chat_slow" or b % 3 == 0 else f"{m} what is a hash map?"}
            if kind == "chat_node" and s: body["node"] = s["id"]             # a chat for one node only
            if kind == "chat_project":
                if not self.projects: return "nothing to do it to"
                body["project_id"] = self.pick(self.projects, a)
            d = self.call("POST", "/api/chats", body)
            if d: self.chats.append(d["id"]); self.sent[d["id"]] = 1; self.chat_project[d["id"]] = body.get("project_id")
            return m + (f" on node{s['n']}" if "node" in body else "")
        if kind == "chat_again" and self.chats:
            c = self.pick(self.chats, a)
            last = [m for m in (self.quiet_get(f"/api/chats/{c}") or {}).get("messages") or [] if m.get("role") == "assistant"]
            if last: self.call("POST", f"/api/chats/{c}/regenerate", {"msg_id": last[-1]["id"]})
            return c[-6:]
        if kind == "chat_more" and self.chats:
            c = self.pick(self.chats, a)
            if self.call("POST", f"/api/chats/{c}/messages", {"text": self.mark() + " and a linked list?"}) is not None:
                self.sent[c] += 1
            return c[-6:]
        if kind == "chat_stop" and self.chats:
            c = self.pick(self.chats, a); self.call("POST", f"/api/chats/{c}/stop", {}); return c[-6:]
        if kind == "chat_delete" and self.chats:
            c = self.pick(self.chats, a)
            if self.call("DELETE", f"/api/chats/{c}") is not None:
                self.chats.remove(c); self.gone["chat"].append(c)
            return c[-6:]
        if kind == "api":
            m, model = self.mark(), MODELS[b % 2] if a % 3 else ""
            t = threading.Thread(target=self.api_call, args=(m, model), daemon=True); t.start(); self.api_threads.append((t, m, time.time()))
            return f"{m} {model or 'any model'}"
        if kind in ("task", "task_models"):
            d = self.call("POST", "/api/tasks", {"prompt": f"Build a small word counter CLI, {self.mark()}.", "planner": "claude" if b % 2 else "auto", "cap_usd": 2})
            if d: self.tasks.append({"id": d["id"], "models": kind == "task_models"})
            return (d or {}).get("id", "")[-6:]
        if kind.startswith("task_") and self.tasks:
            t = self.pick(self.tasks, a); i = t["id"]
            if kind == "task_cancel": self.call("POST", f"/api/tasks/{i}/cancel", {}, ok=(409,)); t["hands_off"] = True
            elif kind == "task_resume": self.call("POST", f"/api/tasks/{i}/resume", {}); t["hands_off"] = False
            elif kind == "task_msg": t["hands_off"] = False; self.call("POST", f"/api/tasks/{i}/messages", {"text": self.mark() + " also print the total"})
            elif kind == "task_delete":
                if self.call("DELETE", f"/api/tasks/{i}") is not None:
                    self.tasks.remove(t); self.gone["task"].append(i)
            return i[-6:]
        if kind == "project":
            d = self.call("POST", "/api/projects", {"name": self.mark()})
            if d: self.projects.append(d["id"])
            return (d or {}).get("id", "")[-6:]
        if kind in ("project_ask", "project_task", "project_delete") and self.projects:
            p = self.pick(self.projects, a)
            if kind == "project_ask": self.call("POST", f"/api/projects/{p}/chat", {"text": self.mark() + " what is in this project?"})
            elif kind == "project_task": self.call("POST", f"/api/projects/{p}/chat", {"text": f"Build a small word counter CLI, {self.mark()}.", "mode": "task"})
            elif self.call("DELETE", f"/api/projects/{p}") is not None:
                self.projects.remove(p); self.gone["project"].append(p)
                for c in [c for c in self.chats if self.chat_project.get(c) == p]:   # its chats go with it
                    self.chats.remove(c); self.gone["chat"].append(c)
            return p[-6:]
        if kind in ("pause", "pause_now", "resume") and s:
            self.call("POST", f"/api/nodes/{s['id']}/pause", {"mode": {"pause": "drain", "pause_now": "now", "resume": "resume"}[kind]})
            return f"node{s['n']}"
        if kind == "node_restart" and s:
            self.call("POST", f"/api/nodes/{s['id']}/restart", {}); return f"node{s['n']}"
        if kind == "node_kill" and s:
            self.end(s["proc"], signal.SIGKILL); time.sleep(1); self.start_node(s); return f"node{s['n']}"
        if kind == "node_remove" and len(self.live_slots()) > 1 and s:
            self.call("DELETE", f"/api/nodes/{s['id']}")
            self.end(s["proc"]); shutil.rmtree(s["dir"], ignore_errors=True); s["id"] = None
            return f"node{s['n']}"
        if kind == "node_add":
            s = next((x for x in self.slots if not x["id"]), None)
            if s: self.join(s); return f"node{s['n']}"
        if kind in ("ctl_restart", "ctl_kill"):
            self.down.set(); t0 = time.time()
            try:
                self.end(self.ctl, signal.SIGTERM if kind == "ctl_restart" else signal.SIGKILL, wait=30)
                self.start_ctl()
                self.until("the controller to come back", lambda: self.quiet_get("/api/state"), 60)
            finally:
                self.down.clear(); self.restarts.append((t0, time.time()))
            return ""
        if kind == "rest":
            self.rest(); return ""
        return "nothing to do it to"

    def api_call(self, mark, model):
        """One request over the outside API: it must end with an answer or an error that says why."""
        body = {"messages": [{"role": "user", "content": f"```html\n{mark}\n```"}]}
        if model: body["model"] = model
        t0 = time.time()
        try:
            c = http.client.HTTPSConnection("127.0.0.1", self.port, context=CTX, timeout=420)
            c.request("POST", "/v1/chat/completions", json.dumps(body), {"Content-Type": "application/json", "Cookie": self.cookie})
            r = c.getresponse(); text = r.read().decode("utf-8", "replace"); c.close()
        except (OSError, http.client.HTTPException) as e:
            if isinstance(e, TimeoutError): self.bad.append(("answer", f"API request {mark} had no reply in 7 minutes"))
            elif not self.down.is_set() and not any(a <= time.time() + 1 and b >= t0 - 1 for a, b in self.restarts):
                self.bad.append(("answer", f"API request {mark} was cut off with no controller restart: {e!r}"))
            return
        try: d = json.loads(text)
        except ValueError: d = None
        if r.status == 200:
            if not d or mark not in json.dumps(d): self.bad.append(("answer", f"API request {mark}: 200 without its answer: {text[:160]!r}"))
        elif not (isinstance(d, dict) and isinstance(d.get("error"), dict) and str(d["error"].get("message", "")).strip()):
            self.bad.append(("answer", f"API request {mark}: {r.status} without a reason: {text[:160]!r}"))
        elif r.status == 500:
            self.bad.append(("answer", f"API request {mark}: 500 {d['error']['message'][:160]}"))

    # ---- rest, and the rules ----
    def settle(self, what, fn, secs):
        """Waits for fn() to give nothing; what is left after secs is returned."""
        end = time.time() + secs
        while True:
            try: left = fn()
            except Exception as e: left = [f"could not look: {e!r}"]
            if not left or time.time() > end: return left
            time.sleep(0.5)

    def rest(self):
        t0 = time.time()
        if self.ctl.poll() is not None:
            self.bad.append(("crash", f"the controller ended by itself with code {self.ctl.returncode}")); self.crashes()
            raise Broke("the controller is not running")
        for s in self.slots:                       # everything a person would put right first
            if s["id"] and s["proc"].poll() is not None:
                # 0: it restarted itself as asked and the drill is its service manager. Anything else is a finding.
                if s["proc"].returncode not in (0, 75) and not getattr(s["proc"], "ended", False):
                    self.bad.append(("crash", f"node{s['n']} ended by itself with code {s['proc'].returncode}"))
                self.start_node(s)
        for s in self.slots:
            if not s["id"]: self.join(s)
        left = self.settle("nodes", lambda: [f"node{s['n']} is not connected" for s in self.slots if not (self.nodes().get(s["id"]) or {}).get("online")], 90)
        for x in left: self.bad.append(("stuck", x + " 90 s after it was started"))
        for s in self.slots:
            if (self.debug()["nodes"].get(s["id"]) or {}).get("paused"):
                self.call("POST", f"/api/nodes/{s['id']}/pause", {"mode": "resume"})
        for t, m, at in self.api_threads:
            t.join(max(1, 430 - (time.time() - at)))
            if t.is_alive(): self.bad.append(("answer", f"API request {m} never ended"))
        self.api_threads = []

        def busy():
            out = []
            for c in self.look("/api/chats?project=all"):
                if c.get("busy"): out.append(f"chat {c['id']} is {c['busy']}")
            for t in self.look("/api/tasks"):
                mine = next((x for x in self.tasks if x["id"] == t["id"]), None)
                if t["status"] not in REST or (t["status"] in ("awaiting_approval", "awaiting_answers", "interrupted") and mine and not mine.get("hands_off")):
                    out.append(f"task {t['id']} is {t['status']}")
            for p in self.projects:
                o = self.quiet_get(f"/api/projects/{p}/overview")
                if o and (o.get("chat") or {}).get("busy"): out.append(f"the chat of project {p} is busy")
            return out
        for x in self.settle("work", busy, self.a.wait): self.bad.append(("stuck", f"{x} after {self.a.wait} s of rest"))

        def leftovers():
            d, out = self.look("/api/debug/drill"), []
            if d.get("line"): out.append(f"{len(d['line'])} calls in line: {d['line'][:3]}")
            for k in ("pipelines", "api_loads", "waiters"):
                if d.get(k): out.append(f"{k}: {d[k]}")
            if d.get("copying"): out.append("a second copy is loading")
            for i, j in (d.get("jobs") or {}).items(): out.append(f"job {i} has not ended: {j}")
            for i, n in d["nodes"].items():
                who = next((f"node{s['n']}" for s in self.slots if s["id"] == i), i)
                if n["reserved"]: out.append(f"{who} has {n['reserved']} slots held")
                for k in ("placing", "peer_copies", "loan_back"):
                    if n.get(k): out.append(f"{who} {k}: {n[k]}")
                if n.get("op_state") in ("preparing", "downloading", "loading", "verifying", "installing", "queued", "starting", "removing"):
                    out.append(f"{who} {n['op']} of {n['op_target']} is {n['op_state']}")
                if n["busy"] or n.get("jobs"): out.append(f"{who} reports work: busy {n['busy']}, jobs {n.get('jobs')}")
            return out
        for x in self.settle("leftovers", leftovers, 60):
            self.bad.append(("stuck" if " is " in x and (" of " in x) else "leftover", f"{x} after work ended and 60 s more"))

        # A model goes back two minutes after its node reconnected at the earliest, so loans get longer.
        def loans():
            return [f"node{s['n']} is still on loan to task {n['loan']['task']} for {n['loan']['model']} (it runs {n.get('loaded') or 'no model'})"
                    for s in self.slots for n in [self.debug()["nodes"].get(s["id"]) or {}] if n.get("loan")]
        for x in self.settle("loans", loans, 200): self.bad.append(("leftover", x + " 200 s after every task ended"))
        for x in self.settle("leftovers", leftovers, 30): self.bad.append(("leftover", x + " after the models went back"))

        def loaded():
            d, out = self.debug(), []
            for s in self.slots:
                n = d["nodes"].get(s["id"])
                if not n: out.append(f"node{s['n']} is not known to the controller"); continue
                runs = self.model_procs(s)
                says = [n["loaded"]] if n.get("loaded") else []
                if runs != says: out.append(f"node{s['n']}: the controller says it runs {says or 'no model'}, its model servers are {runs or 'none'}")
                elif says and not n["ready"]: out.append(f"node{s['n']}: {says[0]} is loaded but not ready")
            return out
        for x in self.settle("loaded", loaded, 30): self.bad.append(("loaded", x))

        d = self.debug()
        for s in self.slots:
            n = d["nodes"].get(s["id"]) or {}
            if s["intent"] and n.get("loaded") != s["intent"]:
                # An API request may name a model no node has loaded: an idle node in Automatic mode then changes to it
                # (docs/chat-and-api.md, "Models by name"). From then on that is the node's own model.
                asked = [e for e in (self.quiet_get("/api/placement") or {}).get("events") or [] if e.get("node") == s["id"]
                         and e.get("why") == "asked for through the API" and when(e.get("at")) >= s["at"]]
                if asked:
                    last = max(asked, key=lambda e: when(e["at"]))
                    s["intent"], s["at"] = last["model"], when(last["at"])
            if s["intent"] and n.get("loaded") != s["intent"] and not n.get("loan"):
                # A load the node refused or could not do is in its History, with the reason: the person was told.
                ev = self.quiet_get(f"/api/nodes/{s['id']}/events")
                ev = ev if isinstance(ev, list) else (ev or {}).get("events") or []
                told = [e for e in ev if e.get("kind") == "load_failed" and when(e.get("t")) >= s["at"] and s["intent"] in json.dumps(e) and (e.get("error") or e.get("text"))]
                if told:
                    s["intent"] = None; continue
                self.bad.append(("own-model", f"node{s['n']}: a person loaded {s['intent']}, it now runs {n.get('loaded') or 'no model'}"))

        for kind, path in (("chat", "/api/chats"), ("task", "/api/tasks"), ("project", "/api/projects")):
            ids = {x["id"] for x in self.look(path + ("?project=all" if kind == "chat" else ""))}
            for i in self.gone[kind]:
                if i in ids: self.bad.append(("deleted", f"deleted {kind} {i} is in the list again"))
                if self.raw("GET", f"{path}/{i}" + ("/overview" if kind == "project" else ""))[0] != 404:
                    self.bad.append(("deleted", f"deleted {kind} {i} can still be opened"))
        for i, j in (d.get("jobs") or {}).items():
            if any(g in j for g in self.gone["chat"] + self.gone["task"]): self.bad.append(("deleted", f"job {i} still runs for a deleted item: {j}"))
        for t in self.quiet_get("/api/tasks") or []:
            if t.get("project_id") in self.gone["project"] and t["status"] not in REST | {"done"}:
                self.bad.append(("deleted", f"task {t['id']} of a deleted project is {t['status']}"))

        for c in self.chats:
            ch = self.quiet_get(f"/api/chats/{c}")
            if not ch: self.bad.append(("answer", f"chat {c} cannot be opened")); continue
            last = ch["messages"][-1] if ch.get("messages") else {}
            if last.get("role") == "user" and last.get("tasks"): continue  # it started a task, whose card is the answer
            if last.get("role") != "assistant" or not (str(last.get("text", "")).strip() or last.get("error") or last.get("stopped")):
                self.bad.append(("answer", f"chat {c} ends without an answer or an error: {json.dumps(last)[:200]}"))
        self.crashes()
        if self.bad: self.snapshot()
        self.log(f"      rest: {time.time() - t0:.0f} s, {len(self.chats)} chats, {len(self.tasks)} tasks, {len(self.bad)} broken")

    def snapshot(self):
        """What the controller holds, written next to the logs for whoever looks into a broken rule."""
        snap = {"debug": self.debug(), "state_nodes": self.nodes(), "tasks": [], "chats": []}
        for t in self.quiet_get("/api/tasks") or []:
            d = self.quiet_get(f"/api/tasks/{t['id']}") or {}
            d["events"] = (d.get("events") or [])[-25:]
            snap["tasks"].append(d)
        for c in self.quiet_get("/api/chats") or []:
            snap["chats"].append(self.quiet_get(f"/api/chats/{c['id']}"))
        json.dump(snap, open(os.path.join(self.dir, "snapshot.log"), "w"), indent=1, default=str)

    def model_procs(self, s):
        """The models whose server processes run out of this node's folder right now."""
        out = []
        for p in os.listdir("/proc"):
            if not p.isdigit(): continue
            try: a = open(f"/proc/{p}/cmdline", "rb").read().decode("utf-8", "replace").split("\0")
            except OSError: continue
            if len(a) > 3 and a[1].startswith(s["dir"] + "/") and a[1].endswith("/llama-server") and "-a" in a and "--help" not in a and "--version" not in a:
                out.append(a[a.index("-a") + 1])
        return sorted(out)

    def crashes(self):
        for name in ["ctl.log"] + [f"node{i}.log" for i in range(self.a.nodes)]:
            text = self.read_log(name)
            for pat, what in (("WARNING: DATA RACE", "a data race"), (r"^panic: ", "a fault that ended the program"), (r"fatal error: ", "a fatal error"),
                              (r"internal error", "an internal error")):
                m = re.search(pat, text, re.M)
                if m and (name, what) not in getattr(self, "seen_crash", set()):
                    self.seen_crash = getattr(self, "seen_crash", set()) | {(name, what)}
                    self.bad.append(("crash", f"{name}: {what}: {text[m.start():m.start() + 300]!r}"))


def play(a, steps, log):
    """Plays the list on a fresh cluster. Returns the broken rules as (rule, text)."""
    cl = Cluster(a, log)
    try:
        cl.up()
        for n, (kind, x, y, pause) in enumerate(steps):
            t = time.time()
            what = cl.act(kind, x, y)
            log(f"  {n:3d} {kind:14s} {what}  ({time.time() - t:.1f} s)")
            if cl.bad and a.first: break
            time.sleep(pause)
        if not (cl.bad and a.first):
            cl.rest()
    except Broke as e:
        cl.bad.append(("drill", str(e)))
    except Exception as e:   # the drill's own slip, or a controller that stopped answering in the middle of a check
        cl.bad.append(("drill", f"{e!r}"))
    finally:
        try: cl.crashes()
        except Exception: pass
        cl.close()
        if cl.bad and not a.keep_quiet:
            keep = os.path.join(os.path.dirname(cl.dir), f"logs-{os.path.basename(cl.dir)}-{int(time.time())}")
            os.makedirs(keep, exist_ok=True)
            for f in os.listdir(cl.dir):
                if f.endswith(".log"): shutil.copy(os.path.join(cl.dir, f), keep)
            log(f"  logs kept in {keep}")
    return cl.bad


def rules(bad):
    return sorted({r for r, _ in bad})


def shrink(a, steps, rule, log):
    """Delta debugging: cut the list down while some play of it still breaks `rule`."""
    def fails(cand):
        for _ in range(a.times):
            if rule in rules(play(a, cand, lambda s: None)): return True
        return False
    n = 2
    while len(steps) >= 2:
        size = max(1, len(steps) // n)
        cut = False
        for i in range(0, len(steps), size):
            cand = steps[:i] + steps[i + size:]
            if cand and fails(cand):
                steps, n, cut = cand, max(n - 1, 2), True
                log(f"  still breaks with {len(steps)} steps")
                break
        if not cut:
            if size == 1: break
            n = min(n * 2, len(steps))
    return steps


def main():
    ap = argparse.ArgumentParser(description="Random whole-cluster actions on a local controller and nodes.")
    ap.add_argument("--seed", type=int); ap.add_argument("--steps", type=int, default=60)
    ap.add_argument("--runs", type=int, default=1, help="how many seeds to play, counting up from --seed (or from 1)")
    ap.add_argument("--nodes", type=int, default=3); ap.add_argument("--port", type=int, default=18560)
    ap.add_argument("--dir", default=os.path.join(HERE, "drill-run", "rig"))
    ap.add_argument("--wait", type=int, default=240, help="seconds work may take to end at a rest")
    ap.add_argument("--bin", help="an Outpost program built with -tags e2e (default: built into --dir)")
    ap.add_argument("--race", action="store_true", help="build with the race detector")
    ap.add_argument("--go-on", action="store_true", help="with --runs: play every seed, whatever breaks")
    ap.add_argument("--first", action="store_true", help="stop a play at the first broken rule")
    ap.add_argument("--replay"); ap.add_argument("--shrink"); ap.add_argument("--rule", help="with --shrink: the rule to keep broken")
    ap.add_argument("--times", type=int, default=2, help="plays of each list with --replay and --shrink")
    ap.add_argument("--only", help="comma-separated kinds of action to keep"); ap.add_argument("--without", help="kinds to leave out")
    a = ap.parse_args()
    a.keep_quiet = False
    if a.race and a.bin: raise SystemExit("--race builds its own program: leave out --bin")
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(143))   # so that a stopped drill still ends what it started
    out = os.path.dirname(os.path.abspath(a.dir)); os.makedirs(out, exist_ok=True)
    log = lambda s: print(s, flush=True)
    if a.only or a.without:
        keep, drop = set((a.only or "").split(",")) - {""}, set((a.without or "").split(",")) - {""}
        for k in list(WEIGHTS):
            if (keep and k not in keep) or k in drop: del WEIGHTS[k]

    if a.replay or a.shrink:
        rec = json.load(open(a.replay or a.shrink)); steps = rec["steps"]
        if a.replay:
            broke = 0
            for i in range(a.times):
                bad = play(a, steps, log)
                for r, t in bad: log(f"BROKEN {r}: {t}")
                broke += bool(bad)
            log(f"{broke} of {a.times} plays broke a rule")
            sys.exit(1 if broke else 0)
        rule = a.rule or rec["rules"][0]
        a.keep_quiet = True
        log(f"cutting down {len(steps)} steps that break '{rule}'")
        steps = shrink(a, steps, rule, log)
        path = os.path.splitext(a.shrink)[0] + "-short.json"
        json.dump({"seed": rec.get("seed"), "rules": [rule], "steps": steps}, open(path, "w"), indent=1)
        log(f"{len(steps)} steps left, in {path}:")
        for s in steps: log(f"  {s[0]} {s[1]} {s[2]} then {s[3]} s")
        return

    first = a.seed if a.seed is not None else (1 if a.runs > 1 else int(time.time()) % 100000)
    failed = 0
    for seed in range(first, first + a.runs):
        steps = make_steps(seed, a.steps)
        log(f"seed {seed}: {a.steps} actions on {a.nodes} nodes")
        t = time.time()
        bad = play(a, steps, log)
        if bad:
            path = os.path.join(out, f"fail-{seed}.json")
            json.dump({"seed": seed, "rules": rules(bad), "broken": [list(b) for b in bad], "steps": steps}, open(path, "w"), indent=1)
            for r, text in bad: log(f"BROKEN {r}: {text}")
            log(f"FAIL: seed {seed} broke {', '.join(rules(bad))} in {time.time() - t:.0f} s. Play it again: --replay {path}   Cut it down: --shrink {path}")
            failed += 1
            if not a.go_on: sys.exit(1)
            continue
        log(f"seed {seed}: no rule broken in {time.time() - t:.0f} s")
    if failed: log(f"FAIL: {failed} of {a.runs} seeds broke a rule"); sys.exit(1)
    log("PASS")


if __name__ == "__main__":
    main()
