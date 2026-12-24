#!/usr/bin/env python3
# Crash drill: kills the controller, a node or both at random moments while many things change at once, starts them again
# and checks after every crash that everything Outpost had confirmed is still there and that work goes on.
#
#   go build -tags e2e -o /tmp/outpost ./cmd/outpost
#   python3 testing/crash_drill.py /tmp/outpost --crashes 40                 kill -9 (nightly: testing/e2e/crash.py)
#   sudo python3 testing/crash_drill.py /tmp/outpost --crashes 40 --power    imitate a power cut (Linux, root)
#
# It runs its own controller, two nodes, stub Claude and fake llama-servers in a temporary folder; --port moves all its
# ports, so several can run side by side. --seed repeats the same choices, though not the exact timing.
#
# What is checked. Every change is written in a ledger: before the request goes out its new value becomes possible, and
# when Outpost answers 200 it becomes the only one allowed. An answer that never came leaves both. After each crash the
# controller is read back and compared: chats with every message and finished answer, deleted chats that must stay
# deleted, settings, accounts and their passwords, API tokens (revoked ones must stay revoked), sign-ins, memories, groups,
# saved tasks, skills, projects, project files byte for byte, Stash files, tasks with their attachments and finished files, model
# uploads and model copies on the nodes by checksum, uploaded releases. Then: every JSON state file parses, no chat or
# task is left "working" with nobody working on it, and every few crashes a chat is answered and a task finishes.
#
# --power: a killed process loses nothing the kernel already has, a power cut does. Here the controller and each node
# keep their data on a small ext4 disk image of their own, and the crash is ext4's own shutdown call without a journal flush
# (what the Linux file system tests use): everything not yet flushed is gone, as after pulling the plug. The images are
# mounted with noauto_da_alloc and a rare journal commit, so ext4 does not paper over a missing flush. It does not
# imitate a disk that lies about flushing, torn sectors, or other file systems (NTFS, APFS, network folders).
import argparse, base64, collections, hashlib, http.client, json, os, random, re, shutil, signal, socket, ssl, struct, subprocess, sys, tarfile, tempfile, threading, time, urllib.parse

HERE = os.path.dirname(os.path.abspath(__file__))
E2E = HERE + "/e2e"
PW = "crash-drill-password"
CTX = ssl.create_default_context(); CTX.check_hostname = False; CTX.verify_mode = ssl.CERT_NONE
GONE = "(gone)"  # the ledger's value for something that must not exist
AUTO = "(the first words of its first message)"

ap = argparse.ArgumentParser()
ap.add_argument("binary"); ap.add_argument("--crashes", type=int, default=40); ap.add_argument("--port", type=int, default=18900)
ap.add_argument("--seed", type=int, default=int(time.time())); ap.add_argument("--power", action="store_true")
ap.add_argument("--keep", action="store_true", help="keep the folder"); ap.add_argument("--no-updates", action="store_true")
ap.add_argument("--stop-on-loss", action="store_true"); ap.add_argument("--out", help="write the result as JSON here")
A = ap.parse_args()
rnd = random.Random(A.seed)
U, HOST, STUB = f"https://127.0.0.1:{A.port}", ("127.0.0.1", A.port), A.port + 1
WORK = tempfile.mkdtemp(prefix="outpost-crash-")
losses, notes, counts = [], [], collections.Counter()
T0 = time.time()


def say(*a):
    print(f"[{time.time() - T0:6.0f}s]", *a, flush=True)


class Lost(Exception):
    """No answer: whether the change happened is unknown."""


class Client:
    def __init__(self, cookie=""):
        self.c, self.cookie = None, cookie

    def raw(self, method, path, body=None, headers=None, timeout=30):
        data = json.dumps(body).encode() if isinstance(body, (dict, list)) else body
        h = {"Content-Type": "application/json", **(headers or {})}
        if self.cookie:
            h["Cookie"] = self.cookie
        try:
            if self.c is None:
                self.c = http.client.HTTPSConnection(*HOST, context=CTX, timeout=timeout)
            self.c.request(method, path, data, h)
            r = self.c.getresponse(); b = r.read()
        except (OSError, http.client.HTTPException) as e:
            self.close()
            raise Lost(str(e))
        for v in r.headers.get_all("Set-Cookie") or []:
            self.cookie = v.split(";")[0]
        return r.status, b

    def close(self):
        if self.c:
            self.c.close()
        self.c = None

    def get(self, path):
        code, b = self.raw("GET", path)
        if code != 200:
            raise AssertionError(f"GET {path}: {code} {b[:200]!r}")
        return json.loads(b or b"{}")


# ---- the ledger ----
class Ledger:
    def __init__(self):
        self.mu, self.ok, self.dying, self.sets = threading.RLock(), {}, False, 0
        self.left, self.hit = 0, None  # half of the crashes come right after a confirmation: hit() runs when left more have come

    def change(self, key, value, call):
        """Runs call(), a request that sets key to value. Returns its decoded answer, or None."""
        with self.mu:
            self.ok.setdefault(key, {GONE}).add(value)
        return self.settle(key, value, call)

    def settle(self, key, value, call):
        code, b = call()  # Lost: both stay possible
        with self.mu:
            if self.dying:
                return None  # the disk may be gone already: not a confirmation
            if code in (200, 201, 202):
                self.ok[key] = {value}; self.count()
                return json.loads(b or b"{}")
            self.ok[key].discard(value)
            if not self.ok[key]:
                del self.ok[key]
            counts[f"refused {code}"] += 1
            if code >= 500 and code != 503:
                notes.append(f"{key}: {code} {b[:200]!r}")
        return None

    def confirm(self, key, value):
        """Something that has no request of its own to wait for, such as an id that is only known from the answer."""
        with self.mu:
            if self.dying:
                self.ok.setdefault(key, {GONE}).add(value)
            else:
                self.ok[key] = {value}; self.count()

    def count(self):
        self.sets += 1
        if self.hit:
            self.left -= 1
            if self.left <= 0:
                self.dying = self.dying or self.hit()
                self.hit = None
                self.struck.set()

    def check(self, kind, have):
        """Compares everything of one kind with what is there now, and goes on from that."""
        with self.mu:
            for key in [k for k in self.ok if k[0] == kind]:
                got = have.get(key[1:], GONE)
                counts["checked"] += 1
                if got not in self.ok[key]:
                    loss(f"{key}: have {str(got)[:160]!r}, confirmed {[str(v)[:160] for v in self.ok[key]]}")
                self.ok[key] = {got}

    def of(self, kind, live=True):
        with self.mu:
            return [k for k, v in self.ok.items() if k[0] == kind and (not live or GONE not in v)]

    def value(self, key):
        with self.mu:
            v = self.ok.get(key) or {GONE}
            return next(iter(v)) if len(v) == 1 else None


L = Ledger()
crash_no = 0
crash_what = ""


def loss(text):
    line = f"crash {crash_no} ({crash_what}): {text}"
    losses.append(line)
    say("LOST", line)


def sha(b):
    return hashlib.sha256(b).hexdigest()


# ---- the machines ----
class Machine:
    """A controller or a node with a data folder of its own; with --power that is a disk of its own."""
    def __init__(self, name, args, mb):
        self.name, self.args, self.dir, self.proc, self.img = name, args, f"{WORK}/{name}", None, f"{WORK}/{name}.img"
        self.struck = False
        os.mkdir(self.dir)
        if A.power:
            with open(self.img, "wb") as f:
                f.truncate(mb << 20)
            subprocess.run(["mkfs.ext4", "-q", "-F", self.img], check=True)
            self.mount()
        self.data = self.dir + "/data"
        os.mkdir(self.data)
        self.log = open(f"{WORK}/{name}.log", "ab")

    def mount(self):
        for i in range(100):
            subprocess.run(["mount", "-o", "loop,noauto_da_alloc,commit=300", self.img, self.dir], check=True)
            try:
                with open(self.dir + "/.mounted", "w"):
                    return
            except OSError:  # a sandbox that is just ending still held the old mount, so this is the dead one again
                subprocess.run(["umount", self.dir], check=True); time.sleep(0.1)
        raise SystemExit("cannot mount " + self.img)

    def start(self, *extra):
        env = {**os.environ, "OUTPOST_ANTHROPIC_URL": f"http://127.0.0.1:{STUB}", "OUTPOST_GITHUB_API": "http://127.0.0.1:1", "OUTPOST_NO_PYLIBS": "1",
               "OUTPOST_TEST_HF": "http://127.0.0.1:1"}
        try:  # three starts in five minutes would be safe mode, which leaves tasks alone: here every crash stands for itself
            os.remove(self.data + "/starts.json")
        except FileNotFoundError:
            pass
        self.proc = subprocess.Popen([A.binary, self.args[0], *self.args[1:], "--data", self.data, *extra], cwd=WORK, stdout=self.log, stderr=self.log, env=env, start_new_session=True)

    def family(self):
        """Every process that works in this machine's folder: the program, a copy it started, its model servers."""
        out = []
        for p in filter(str.isdigit, os.listdir("/proc")):
            try:
                a = open(f"/proc/{p}/cmdline", "rb").read()
                st = open(f"/proc/{p}/stat").read().rsplit(")", 1)[1].split()[0]
                cwd = os.readlink(f"/proc/{p}/cwd")
            except OSError:
                continue
            if int(p) != os.getpid() and st != "Z" and (self.data.encode() in a or cwd.startswith(self.dir + "/")):
                out.append(int(p))
        return out

    def strike(self):
        """The crash itself, at once: the plug is pulled or the program is killed."""
        if self.struck:
            return
        self.struck = True
        if A.power:
            fd = os.open(self.dir, os.O_RDONLY)
            try:
                import fcntl
                fcntl.ioctl(fd, 0x8004587D, struct.pack("I", 2))  # EXT4_IOC_SHUTDOWN, NOLOGFLUSH
            finally:
                os.close(fd)
        try:
            os.kill(self.proc.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass

    def crash(self):
        self.strike()
        # the program itself first, as "kill -9" does; then what a service manager would end with it
        end = time.time() + 20
        while True:
            left = self.family()
            if not left:
                break
            for p in left:
                try:
                    os.kill(p, signal.SIGKILL)
                except ProcessLookupError:
                    pass
            if time.time() > end:
                raise SystemExit(f"{self.name}: processes do not end: {left}")
            time.sleep(0.01)
        self.proc.wait()
        if A.power:
            for i in range(50):
                if subprocess.run(["umount", self.dir], capture_output=True).returncode == 0:
                    break
                time.sleep(0.1)
            else:
                raise SystemExit("cannot unmount " + self.dir)
            self.mount()
        self.struck = False

    def ended_by_itself(self):
        return self.proc.poll() is not None and not self.family()

    def json_files(self):
        """Every state file must parse as it lies on disk, before anything repairs it."""
        for root, dirs, files in os.walk(self.data):
            dirs[:] = [d for d in dirs if d not in ("agent", "work", "llama", "runtime", "repo", "artifacts", "attachments") and not d.startswith(".")]
            for f in files:
                if f.endswith((".json", ".json.bak")) and not f.startswith("."):
                    p = os.path.join(root, f)
                    try:
                        json.loads(open(p, "rb").read())
                    except ValueError as e:
                        loss(f"{os.path.relpath(p, WORK)} is damaged ({os.path.getsize(p)} bytes): {e}")


def seed_controller(data):
    shutil.copytree(E2E + "/fixtures/ctl-seed", data, dirs_exist_ok=True)
    os.sync()  # these files were not saved by Outpost: a power cut must not be able to empty them
    rt, arc = data + "/runtime/linux-x64-cpu", "llama-b99999-bin-ubuntu-x64.tar.gz"
    with tarfile.open(f"{rt}/{arc}", "w:gz") as t:
        t.add(E2E + "/fake_llama_server.py", "llama-fake/llama-server", filter=lambda i: (setattr(i, "mode", 0o755), i)[1])
    m = json.load(open(rt + "/runtime.json"))
    b = open(f"{rt}/{arc}", "rb").read()
    m["sha256"], m["bytes"] = sha(b), len(b)
    json.dump(m, open(rt + "/runtime.json", "w"))


def until(what, fn, secs):
    end, last = time.time() + secs, None
    while time.time() < end:
        try:
            v = fn()
            if v:
                return v
        except (Lost, AssertionError, KeyError, IndexError, ValueError, OSError) as e:
            last = e
        time.sleep(0.1)
    raise AssertionError(f"timed out after {secs} s waiting for {what}" + (f" (last: {last})" if last else ""))


class Patient(Client):
    """Reads again when the controller restarts in between: one that was told to update does so in its own time."""
    def raw(self, method, path, *a, **k):
        end = time.time() + 30
        while True:
            try:
                return super().raw(method, path, *a, **k)
            except Lost:
                if method != "GET" or path == "/healthz" or time.time() > end:
                    raise
                time.sleep(0.1)


adm = Patient()


def up():
    c = Client()
    return c.raw("GET", "/healthz", timeout=3)[0] == 200


def ready_nodes():
    out = []
    for n in adm.get("/api/state")["nodes"]:
        hb = n.get("heartbeat") or {}
        if n.get("online") and hb.get("inference_ready"):
            out.append(n["id"])
    return out


# ---- what people do meanwhile ----
words = "amber birch cedar delta ember fjord grove heron inlet jetty knoll ledge maple north ocean pearl quill river stone thorn".split()


def name():
    return "-".join(rnd.choice(words) for _ in range(2)) + f"-{rnd.randrange(10**6)}"


def trim(kind, most):
    """True when there are enough of a kind, so that one is removed instead of added."""
    return len(L.of(kind)) >= most


def do_chat(c):
    text = f"{name()}\n```html\n<p>{name()}</p>\n```"  # the stub sends this back word for word
    mine = [k for k in L.of("chat-title")]
    if mine and rnd.random() < 0.6:
        k = rnd.choice(mine)
        did = rnd.random()
        if did < 0.3:
            n = name(); L.change(k, n, lambda: c.raw("POST", f"/api/chats/{k[1]}/meta", {"title": n}))
        elif did < 0.5 or trim("chat-title", 25):
            forget_chat(c, k[1])
        else:
            L.change(("chat-text", k[1], text), True, lambda: c.raw("POST", f"/api/chats/{k[1]}/messages", {"text": text}))
        return
    code, b = c.raw("POST", "/api/chats", {"text": text})
    if code == 200:
        i = json.loads(b)["id"]
        L.confirm(("chat-text", i, text), True); L.confirm(("chat-title", i), AUTO)
        n = name()  # a name of its own: the automatic one changes by itself
        L.change(("chat-title", i), n, lambda: c.raw("POST", f"/api/chats/{i}/meta", {"title": n}))


def forget_chat(c, i):
    texts = [k for kind in ("chat-text", "chat-answer") for k in L.of(kind, live=False) if k[1] == i]
    with L.mu:
        for k in texts:
            L.ok[k].add(GONE)
        L.ok[("chat-title", i)].add(GONE)
    if L.settle(("chat-title", i), GONE, lambda: c.raw("DELETE", f"/api/chats/{i}")) is not None:
        for k in texts:
            L.confirm(k, GONE)


def do_answers(c):
    """Reads chats back: an answer somebody has seen finished must not disappear."""
    for k in rnd.sample(L.of("chat-title"), min(3, len(L.of("chat-title")))):
        code, b = c.raw("GET", f"/api/chats/{k[1]}")
        d = json.loads(b) if code == 200 else {}
        if d and not d.get("busy"):
            for m in d["messages"]:
                if m["role"] == "assistant" and m.get("text") and not m.get("error") and L.value(k) not in (GONE, None):
                    L.confirm(("chat-answer", k[1], sha(m["text"].encode())[:16]), True)


def do_settings(c):
    v = rnd.randrange(1, 900) / 10
    L.change(("setting", "default_cap_usd"), v, lambda: c.raw("POST", "/api/settings", {"default_cap_usd": v}))
    t = name()
    L.change(("pref", "chat_instructions"), t, lambda: c.raw("POST", "/api/me/prefs", {"chat_instructions": t}))


def simple(kind, path, make, most, field, edit=None):
    """Things with an id, one line of text, a list, an edit and a delete."""
    def do(c):
        have = L.of(kind)
        if have and (trim(kind, most) or rnd.random() < 0.5):
            k = rnd.choice(have)
            if edit and rnd.random() < 0.6 and not trim(kind, most):
                n = name(); L.change(k, n, lambda: c.raw("POST", f"{path}/{k[1]}", edit(n)))
            else:
                L.change(k, GONE, lambda: c.raw("DELETE", f"{path}/{k[1]}"))
            return
        n = name()
        code, b = c.raw("POST", path, make(n))
        if code in (200, 201):
            d = json.loads(b)
            L.confirm((kind, (d.get("skill") or d)["id"]), n)
        else:
            notes.append(f"{kind}: {code} {b[:200]!r}")
    return do


skill_md = lambda n: {"files": {"SKILL.md": f"---\nname: {n}\ndescription: Use when testing {n}.\n---\nSay {n}.\n"}}
do_memory = simple("memory", "/api/memory", lambda n: {"text": "Likes " + n}, 12, "text", lambda n: {"text": "Likes " + n})
do_group = simple("group", "/api/groups", lambda n: {"name": n}, 8, "name", lambda n: {"name": n})
do_template = simple("template", "/api/templates", lambda n: {"name": n, "request": {"prompt": "do " + n}}, 12, "name")
do_skill = simple("skill", "/api/skills", skill_md, 8, "name")
do_stash = simple("stash", "/api/stash", lambda n: {"name": n}, 4, "name", lambda n: {"name": n})


def do_stash_file(c):
    st = L.of("stash")
    if not st:
        return
    s, n = rnd.choice(st)[1], name() + ".md"
    body = (f"# {n}\n\n" + "The pump warranty lasts twelve months. " * rnd.randrange(5, 60)).encode()
    code, b = c.raw("POST", f"/api/stash/{s}/resources?name={n}", body, {"Content-Type": "text/markdown"})
    if code in (200, 201, 202):
        L.confirm(("stash-file", s, n), True)


def do_account(c):
    have = [k for k in L.of("user")]
    if have and rnd.random() < 0.5:
        k = rnd.choice(have)
        off = not json.loads(L.value(k) or '{"off":0}')["off"]
        was = json.loads(L.value(k) or "{}")
        if was:
            L.change(k, json.dumps({**was, "off": off}, sort_keys=True), lambda: c.raw("POST", f"/api/users/{k[1]}", {"disabled": off}))
        return
    if len(L.of("user")) >= 40:
        return
    n = name()
    code, b = c.raw("POST", "/api/users", {"name": n})
    if code != 200:
        return
    d = json.loads(b); i = d["user"]["id"]
    L.confirm(("user", i), json.dumps({"name": n, "off": False}, sort_keys=True))
    L.confirm(("user-password", n), False)
    L.change(("user-password", n), True, lambda: Client().raw("POST", "/api/invite/" + d["invite"].split("/")[-1], {"password": "pw " + n}))


def do_token(c):
    have = L.of("token")
    if have and (len(have) > 20 or rnd.random() < 0.5):
        k = rnd.choice(have)
        L.change(k, GONE, lambda: c.raw("DELETE", f"/api/apitokens/{k[1]}"))
        return
    code, b = c.raw("POST", "/api/apitokens", {"name": name()})
    if code == 200:
        d = json.loads(b); L.confirm(("token", d["id"], d["token"]), True)


def do_signin(c):
    """A sign-in lasts, and signing out does too."""
    have = L.of("session")
    if have and rnd.random() < 0.4:
        k = rnd.choice(have)
        L.change(k, GONE, lambda: Client(k[1]).raw("POST", "/api/logout"))
        return
    if len(have) < 15:
        n = Client()
        if n.raw("POST", "/api/login", {"password": PW})[0] == 200:
            L.confirm(("session", n.cookie), True)


def do_project(c):
    have = L.of("project")
    if have and rnd.random() < 0.7:
        k = rnd.choice(have); did = rnd.random()
        if did < 0.35:
            n = name(); L.change(k, n, lambda: c.raw("POST", f"/api/projects/{k[1]}", {"name": n}))
        elif did < 0.9:
            put_file(c, k[1])
        elif len(have) > 3:
            files = [f for f in L.of("project-file") if f[1] == k[1]]
            with L.mu:
                for f in files:
                    L.ok[f].add(GONE)
            if L.change(k, GONE, lambda: c.raw("DELETE", f"/api/projects/{k[1]}")) is not None:
                for f in files:
                    L.confirm(f, GONE)
        return
    if len(have) < 8:
        n = name()
        code, b = c.raw("POST", "/api/projects", {"name": n})
        if code == 200:
            L.confirm(("project", json.loads(b)["id"]), n)


def put_file(c, pid):
    """Adds a file or replaces one: afterwards it is the old one or the new one, whole."""
    old = [f for f in L.of("project-file") if f[1] == pid]
    path = rnd.choice(old)[2] if old and rnd.random() < 0.5 else name() + ".bin"
    body = rnd.randbytes(rnd.choice([10, 3000, 200000, 3 << 20]))
    form = b"--XX\r\nContent-Disposition: form-data; name=\"files\"; filename=\"" + path.encode() + b"\"\r\n\r\n" + body + b"\r\n--XX--\r\n"
    L.change(("project-file", pid, path), sha(body), lambda: c.raw("POST", f"/api/projects/{pid}/artifacts", form, {"Content-Type": "multipart/form-data; boundary=XX"}))


def do_task(c):
    have = L.of("task")
    if len(have) >= 6 or (have and rnd.random() < 0.15):
        k = rnd.choice(have)
        code, b = c.raw("GET", f"/api/tasks/{k[1]}")
        if code == 200 and json.loads(b)["status"] not in ("planning", "running", "queued", "testing", "fixing", "building"):
            drop = [x for x in L.ok if x[0] in ("task-file", "task-attachment", "task-done") and x[1] == k[1]]
            with L.mu:
                for x in drop:
                    L.ok[x].add(GONE)
            if L.change(k, GONE, lambda: c.raw("DELETE", f"/api/tasks/{k[1]}")) is not None:
                for x in drop:
                    L.confirm(x, GONE)
        return
    note, body = name() + ".txt", (name() + "\n") * rnd.randrange(1, 3000)
    form = b""
    for k, v in (("payload", json.dumps({"prompt": "Build a word counter " + name(), "planner": "claude"})),):
        form += f'--XX\r\nContent-Disposition: form-data; name="{k}"\r\n\r\n{v}\r\n'.encode()
    form += f'--XX\r\nContent-Disposition: form-data; name="files"; filename="{note}"\r\nContent-Type: text/plain\r\n\r\n{body}\r\n--XX--\r\n'.encode()
    code, b = c.raw("POST", "/api/tasks", form, {"Content-Type": "multipart/form-data; boundary=XX"})
    if code in (200, 201):
        i = json.loads(b)["id"]
        L.confirm(("task", i), True)
        L.confirm(("task-attachment", i, note), sha(body.encode()))
    else:
        notes.append(f"task: {code} {b[:200]!r}")


def do_task_steps(c):
    """Approves plans and resumes what a crash stopped, and notes finished files."""
    for t in c.get("/api/tasks"):
        if ("task", t["id"]) not in L.ok:
            continue
        if t["status"] == "awaiting_approval":
            c.raw("POST", f"/api/tasks/{t['id']}/approve", {})
        elif t["status"] in ("interrupted", "failed"):
            counts["task resumes"] += 1
            c.raw("POST", f"/api/tasks/{t['id']}/resume", {})
        elif t["status"] == "done" and ("task-done", t["id"]) not in L.ok:
            d = c.get(f"/api/tasks/{t['id']}")
            files = {}
            for f in d.get("files") or []:
                p = f["path"] if isinstance(f, dict) else f
                code, b = c.raw("GET", f"/api/tasks/{t['id']}/file?path={urllib.parse.quote(p)}")
                if code == 200:
                    files[p] = sha(b)
            if not L.dying and L.value(("task", t["id"])) is True:
                counts["tasks finished"] += 1
                L.confirm(("task-done", t["id"]), True)
                for p, h in files.items():
                    L.confirm(("task-file", t["id"], p), h)


uploads = {}  # name -> bytes


def do_upload(c):
    """A model upload in parts: goes on where the controller says it is, and is whole at the end."""
    todo = [n for n in uploads if L.value(("model", n)) == "uploading"]
    if not todo:
        done = [k for k in L.of("model")]
        if len(done) >= 3:
            k = rnd.choice(done)
            for x in L.of("node-model"):
                if x[2] == k[1]:
                    return
            L.change(k, GONE, lambda: c.raw("DELETE", f"/api/models/{k[1]}"))
            return
        n = "up-" + name(); uploads[n] = b"GGUF" + rnd.randbytes(rnd.choice([1 << 20, 6 << 20, 20 << 20]))
        if L.change(("model", n), "uploading", lambda: c.raw("POST", "/api/models/upload", {"name": n, "files": [{"name": n + ".gguf", "size": len(uploads[n])}]})) is None:
            return
        todo = [n]
    n = todo[0]; b = uploads[n]
    code, a = c.raw("POST", "/api/models/upload", {"name": n, "files": [{"name": n + ".gguf", "size": len(b)}]})
    if code != 200:
        return
    have = json.loads(a)["have"][0]
    while have < len(b):
        part = b[have:have + (2 << 20)]
        last = have + len(part) == len(b)
        if last:
            with L.mu:
                L.ok[("model", n)].add("ready")
        code, a = c.raw("PUT", f"/api/models/{n}/upload/0?offset={have}", part, {"Content-Type": "application/octet-stream"})
        if code != 200:
            return
        have = json.loads(a)["have"]
        if not L.dying:
            L.confirm(("upload-bytes", n), have)
    if have == len(b):
        for _ in range(100):
            m = {m["name"]: m for m in c.get("/api/models")["models"]}.get(n)
            if not m or m["status"] != "uploading":
                break
            time.sleep(0.05)
        if m and m["status"] == "ready":
            L.confirm(("model", n), "ready")


def do_release(c):
    """Uploads the program as a higher release; now and then a node or the controller installs it, or goes back."""
    if A.no_updates or rnd.random() > 0.25:
        return
    st = c.get("/api/state")
    if rnd.random() < 0.4 or not L.of("release"):
        global rel_n
        rel_n = rel_n % 9 + 1
        v = f"8.8.{rel_n}"
        L.change(("release", "linux-amd64"), v, lambda: c.raw("POST", "/api/releases", BIN.replace(VERSION.encode(), v.encode()), {"X-Filename": "outpost-linux-amd64", "Content-Type": "application/octet-stream"}))
    elif rnd.random() < 0.5:
        n = rnd.choice(st["nodes"]); back = rnd.random() < 0.4
        code, b = c.raw("POST", f"/api/nodes/{n['id']}/" + ("rollback" if back else "update"), {})
        counts[f"node {'rollback' if back else 'update'} {code}"] += 1
    else:
        back = rnd.random() < 0.4
        code, b = c.raw("POST", "/api/controller/" + ("rollback" if back else "update"), {})
        counts[f"controller {'rollback' if back else 'update'} {code}"] += 1


rel_n = 0


def do_node(c):
    """Copies a model to a node and loads it, and changes a node's settings."""
    nodes = c.get("/api/state")["nodes"]
    n = rnd.choice(nodes)["id"]
    v = rnd.randrange(1, 9)
    L.change(("node-setting", n), v, lambda: c.raw("POST", f"/api/nodes/{n}/settings", {"max_jobs_override": v}))
    if rnd.random() < 0.3:
        ms = [k[1] for k in L.of("model") if L.value(k) == "ready"]
        if rnd.random() < 0.6 and ms:
            m = rnd.choice(ms)
            if L.of("node-model"):
                return
            code, _ = c.raw("POST", f"/api/nodes/{n}/load", {"name": m, "ctx": 4096})
            counts[f"model copy {code}"] += 1
        else:
            c.raw("POST", f"/api/nodes/{n}/load", {"name": "tiny-test", "ctx": 4096})


JOBS = [(do_chat, 6), (do_answers, 3), (do_settings, 3), (do_memory, 2), (do_group, 1), (do_template, 2), (do_skill, 1), (do_stash, 1), (do_stash_file, 2),
        (do_account, 2), (do_token, 2), (do_signin, 1), (do_project, 5), (do_task, 2), (do_task_steps, 3), (do_upload, 3), (do_release, 1), (do_node, 1)]


def worker(stop):
    c = Client(adm.cookie)
    while not stop.is_set():
        fn = rnd.choices([j[0] for j in JOBS], [j[1] for j in JOBS])[0]
        lock = LOCKS[fn.__name__ if fn.__name__ != "do" else id(fn)]
        if not lock.acquire(blocking=False):
            continue  # one at a time per kind: two changes of the same thing at once have no single right answer
        try:
            fn(c); counts["steps"] += 1
        except Lost:
            if stop.wait(0.05):
                return
        except (AssertionError, KeyError, ValueError) as e:
            if not stop.is_set() and not L.dying:
                notes.append(f"{fn.__name__}: {type(e).__name__} {str(e)[:200]}")
        finally:
            lock.release()


LOCKS = collections.defaultdict(threading.Lock)


# ---- reading it all back ----
def check_all():
    code, _ = adm.raw("GET", "/api/me")
    if code == 401:
        loss("the drill's own sign-in is gone")
        assert adm.raw("POST", "/api/login", {"password": PW})[0] == 200, "cannot sign in"
    chats = {}
    for k in L.of("chat-title", live=False):
        code, b = adm.raw("GET", f"/api/chats/{k[1]}")
        if code == 200:
            chats[k[1]] = json.loads(b)
    L.check("chat-title", {(i,): AUTO if "```html" in d["title"] or "Untitled" in d["title"] else d["title"] for i, d in chats.items()})
    L.check("chat-text", {(i, m["text"]): True for i, d in chats.items() for m in d["messages"] if m["role"] == "user"})
    L.check("chat-answer", {(i, sha(m["text"].encode())[:16]): True for i, d in chats.items() for m in d["messages"] if m["role"] == "assistant" and m.get("text")})
    if crash_what != "node":
        for i, d in chats.items():
            last = d["messages"][-1]
            if d.get("busy"):
                loss(f"chat {i} is busy ({d['busy']}) right after a restart")
            elif last["role"] == "user":
                loss(f"chat {i} ends with a question and says nothing about it")
    L.check("setting", {("default_cap_usd",): adm.get("/api/settings")["default_cap_usd"]})
    L.check("pref", {("chat_instructions",): adm.get("/api/me")["prefs"]["chat_instructions"] or GONE})
    L.check("memory", {(m["id"],): m["text"].replace("Likes ", "") for m in adm.get("/api/memory")["memories"] or []})
    L.check("group", {(g["id"],): g["name"] for g in adm.get("/api/groups") or []})
    L.check("template", {(g["id"],): g["name"] for g in adm.get("/api/templates") or []})
    L.check("skill", {(g["id"],): g["name"] for g in adm.get("/api/skills")["skills"]})
    L.check("stash", {(g["id"],): g["name"] for g in adm.get("/api/stash")["stashes"] or []})
    files = {}
    for k in L.of("stash"):
        for r in adm.get(f"/api/stash/{k[1]}").get("resources") or []:
            files[(k[1], r["name"])] = True
    for k in L.of("stash-file"):
        if L.value(("stash", k[1])) == GONE:
            L.confirm(k, GONE)
    L.check("stash-file", files)
    users = adm.get("/api/users")
    L.check("user", {(u["id"],): json.dumps({"name": u["name"], "off": u["disabled"]}, sort_keys=True) for u in users})
    L.check("user-password", {(u["name"],): not u["pending"] for u in users})
    L.check("token", {k[1:]: True for k in L.of("token", live=False) if Patient().raw("GET", "/api/state", headers={"Authorization": "Bearer " + k[2]})[0] == 200})
    L.check("session", {k[1:]: True for k in L.of("session", live=False) if Patient(k[1]).raw("GET", "/api/me")[0] == 200})
    L.check("project", {(p["id"],): p["name"] for p in adm.get("/api/projects")})
    have = {}
    for k in L.of("project-file", live=False):
        code, b = adm.raw("GET", f"/api/projects/{k[1]}/artifacts/file?download=1&path={urllib.parse.quote(k[2])}")
        if code == 200:
            have[k[1:]] = sha(b)
    L.check("project-file", have)
    tasks = {t["id"]: t for t in adm.get("/api/tasks")}
    L.check("task", {(i,): True for i in tasks})
    L.check("task-done", {(i,): True for i, t in tasks.items() if t["status"] == "done"})
    have = {}
    for k in L.of("task-file", live=False):
        code, b = adm.raw("GET", f"/api/tasks/{k[1]}/file?path={urllib.parse.quote(k[2])}")
        if code == 200:
            have[k[1:]] = sha(b)
    L.check("task-file", have)
    have = {}
    for k in L.of("task-attachment", live=False):
        p = f"{ctl.data}/tasks/{k[1]}/attachments/{k[2]}"
        if os.path.exists(p):
            have[k[1:]] = sha(open(p, "rb").read())
    L.check("task-attachment", have)
    # Models: the record, the bytes that were acknowledged, and a finished file by checksum
    ms = {m["name"]: m for m in adm.get("/api/models")["models"]}
    L.check("model", {(n,): m["status"] for n, m in ms.items()})
    for n, b in list(uploads.items()):
        p = f"{ctl.data}/models/{n}/{n}.gguf"
        got = open(p if os.path.exists(p) else p + ".part", "rb").read() if os.path.exists(p) or os.path.exists(p + ".part") else b""
        k = ("upload-bytes", n)
        if L.value(("model", n)) in (GONE, None):
            L.ok.pop(k, None); uploads.pop(n, None); continue
        want = L.value(k)
        want = want if isinstance(want, int) else 0
        if len(got) < want:
            loss(f"upload {n}: {len(got)} of {want} acknowledged bytes are there")
        if not b.startswith(got):
            loss(f"upload {n}: the {len(got)} bytes on disk are not the ones that were sent")
            uploads.pop(n)
        L.ok[k] = {len(got)}
    for x in adm.get("/api/state").get("recovered") or []:
        if "Safe mode" not in str(x):  # updates and rollbacks start it often too
            loss(f"the controller says something was damaged: {x}")
    adm.raw("POST", "/api/recovered/dismiss", {})
    L.check("node-setting", {(n["id"],): n.get("max_jobs_override") or GONE for n in adm.get("/api/state")["nodes"]})
    rel = adm.get("/api/state").get("releases") or []
    rel = {(r["platform"],): r["version"] for r in (rel.values() if isinstance(rel, dict) else rel)}
    L.check("release", rel)


def check_nodes():
    """A model file under its final name is whole."""
    for m in nodes:
        root = m.data + "/models"
        for n in os.listdir(root) if os.path.isdir(root) else []:
            p = f"{root}/{n}/{n}.gguf"
            if n in uploads and os.path.exists(p) and sha(open(p, "rb").read()) != sha(uploads[n]):
                loss(f"{m.name}: the copy of {n} is damaged and has its final name")


def check_work():
    """The cluster still does its job: both nodes are back, a chat is answered, a task finishes."""
    until("both nodes online", lambda: sum(1 for n in adm.get("/api/state")["nodes"] if n.get("online")) == len(nodes), 90)
    st = adm.get("/api/state")
    for n in st["nodes"]:
        if (n.get("heartbeat") or {}).get("loaded_model") != "tiny-test":
            adm.raw("POST", f"/api/nodes/{n['id']}/load", {"name": "tiny-test", "ctx": 4096})
    until("a ready model", ready_nodes, 90)
    ask_chat()


def ask_chat(tries=3):
    mark = name()
    code, b = adm.raw("POST", "/api/chats", {"text": f"{mark}\n```html\n<p>{mark}</p>\n```"})
    assert code == 200, f"chat: {code} {b[:200]!r}"
    i = json.loads(b)["id"]
    d = until("a chat's answer", lambda: (lambda d: d if not d.get("busy") and d["messages"][-1]["role"] == "assistant" else None)(adm.get(f"/api/chats/{i}")), 600)  # it stands in line behind the tasks that go on after the crash
    a = d["messages"][-1]
    if tries > 1 and "The controller restarted while" in (a.get("error") or ""):
        return ask_chat(tries - 1)  # an update asked for before the crash restarted it just now, and it says so
    assert not a.get("error") and mark in a.get("text", ""), f"the chat after the crash: {a.get('error') or a.get('text', '')[:100]}"
    adm.raw("DELETE", f"/api/chats/{i}")
    counts["work checks"] += 1


def start_all(ms):
    for m in ms:
        m.start()
    until("the controller", up, 60)


def main():
    global crash_no, crash_what, ctl, nodes, BIN, VERSION
    A.binary = os.path.abspath(A.binary)
    BIN = open(A.binary, "rb").read()
    VERSION = re.search(rb"OUTPOST_BUILD_INFO\|([0-9.]+)\|", BIN).group(1).decode()
    say(f"seed {A.seed}, folder {WORK}, version {VERSION}, {'power cuts' if A.power else 'kill -9'}")
    stub = subprocess.Popen([sys.executable, E2E + "/mock_claude.py", str(STUB)], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    ctl, nodes = Machine("ctl", ["controller", "--listen", f"127.0.0.1:{A.port}", "--advertise", U], 3000), []
    down = []
    try:
        seed_controller(ctl.data)
        ctl.start(); until("the controller", up, 60)
        assert adm.raw("POST", "/api/setup", {"password": PW})[0] == 200
        assert adm.raw("POST", "/api/settings", {"anthropic_key": "sk-test-key", "default_planner": "claude", "default_cap_usd": 2, "setup_wizard_done": True})[0] == 200
        for i in range(2):
            m = Machine(f"node{i}", ["node"], 1500); nodes.append(m)
            m.start("--join", json.loads(adm.raw("POST", "/api/tokens", {})[1])["token"])
            until("a node", lambda: len(adm.get("/api/state")["nodes"]) == i + 1, 60)
        for n in adm.get("/api/state")["nodes"]:
            adm.raw("POST", f"/api/nodes/{n['id']}/settings", {"exec_enabled": True})
        L.confirm(("setting", "default_cap_usd"), 2)
        check_work()
        while crash_no < A.crashes:
            r = rnd.random()
            down = [ctl] if r < 0.6 else [rnd.choice(nodes)] if r < 0.85 else [ctl] + rnd.sample(nodes, rnd.randrange(1, 3))
            stop, L.dying = threading.Event(), False
            ts = [threading.Thread(target=worker, args=(stop,), daemon=True) for _ in range(6)]
            for t in ts:
                t.start()
            L.struck = threading.Event()
            if rnd.random() < 0.5:
                def hit(down=down):
                    for m in down:
                        m.strike()
                    return ctl in down
                with L.mu:
                    L.left, L.hit = rnd.randrange(1, 60), hit
                L.struck.wait(4)
            else:
                time.sleep(rnd.random() ** 2 * 4)
            with L.mu:
                L.hit = None
            for m in [ctl, *nodes]:
                if not m.struck and m.ended_by_itself():
                    loss(f"{m.name} ended by itself with code {m.proc.returncode}")
            with L.mu:
                L.dying = ctl in down  # an answer that arrives from here on confirms nothing
            crash_what = "+".join(sorted({m.name.rstrip("01") for m in down}))
            for m in down:
                crash_no += 1; counts["crashes of a " + ("controller" if m is ctl else "node")] += 1
                m.crash()
            stop.set()
            for t in ts:
                t.join(90)
            for m in down:
                m.json_files()
            for m in down:
                m.start()
            if ctl in down and rnd.random() < 0.2:  # and again while it starts
                time.sleep(rnd.random() * 0.5)
                crash_no += 1; counts["crashes of a controller"] += 1; counts["crashes during a start"] += 1
                ctl.crash(); ctl.json_files(); ctl.start()
            until("the controller", up, 60)
            L.dying = False
            adm.close()
            check_all(); check_nodes()
            if crash_no // 8 != (crash_no - len(down)) // 8:
                check_work()
            if crash_no // 50 != (crash_no - len(down)) // 50:
                say(f"{crash_no} crashes, {L.sets} confirmed changes, {counts['checked']} checks, {len(losses)} lost")
            if losses and A.stop_on_loss:
                break
        check_work()
        # Nothing may stay stuck: every task ends, by itself or with Resume
        def tasks_end():
            do_task_steps(adm)
            for t in adm.get("/api/tasks"):  # made just before a crash, which swallowed the answer with its id
                if ("task", t["id"]) not in L.ok and t["status"] in ("interrupted", "awaiting_approval"):
                    adm.raw("POST", f"/api/tasks/{t['id']}/" + ("resume" if t["status"] == "interrupted" else "approve"), {})
            return all(t["status"] in ("done", "failed", "cancelled") for t in adm.get("/api/tasks"))
        until("every task to end", tasks_end, 900)
    except (AssertionError, Lost) as e:
        loss(f"{type(e).__name__}: {e}")
    finally:
        for m in [ctl, *nodes]:
            for p in m.family():
                try:
                    os.kill(p, signal.SIGKILL)
                except ProcessLookupError:
                    pass
        stub.kill()
        for m in [ctl, *nodes]:
            text = open(f"{WORK}/{m.name}.log", errors="replace").read()
            for l in text.splitlines():
                if re.match(r"(panic:|fatal error:)", l) or "DATA RACE" in l:
                    losses.append(f"{m.name}.log: {l}")
            tmp = [os.path.relpath(os.path.join(r, f), m.data) for r, _, fs in os.walk(m.data) for f in fs if ".tmp-" in f or f.startswith(".upload-")]
            counts[f"temporary files left on {m.name}"] = len(tmp)
            if tmp:
                notes.append(f"{m.name}: temporary files left: {tmp[:8]}")
            if A.power and not A.keep:
                time.sleep(0.3); subprocess.run(["umount", m.dir])
        for n, k in collections.Counter(re.sub(r"[0-9a-f]{12,}", "#", x) for x in notes).most_common(25):
            say(f"note x{k}: {n}")
        res = {"crashes": crash_no, "confirmed_changes": L.sets, "lost": len(losses), "seconds": round(time.time() - T0), "seed": A.seed, "power": A.power, "counts": dict(counts), "losses": losses}
        say(json.dumps({k: v for k, v in res.items() if k != "losses"}))
        if A.out:
            json.dump(res, open(A.out, "w"), indent=1)
        if not losses and not A.keep:
            shutil.rmtree(WORK, ignore_errors=True)
        else:
            say("kept", WORK)
    print("crash_drill: " + ("ok" if not losses else f"{len(losses)} faults"))
    sys.exit(1 if losses else 0)


if __name__ == "__main__":
    main()
