"""Secrets do not leak. Puts a made-up, recognisable secret into every place Outpost takes one (passwords, API tokens,
join codes, node keys, sessions, links, cloud keys, connector, SSH, HTTP API and git logins, the backup passphrase,
secrets typed into chats, commands and the environment), uses them so that they also fail (every outside service is
a stub here that answers with an error repeating everything it was sent), and then looks for each secret in everything
that leaves or stays:

    files of the controller and the node, both logs, temporary folders, the backup, the support bundle, the settings
    export, the audit log, every list the app serves (to an admin, to another ordinary account, to a Chat only token
    and to nobody signed in), command lines and environments of every process the two started, what a command on a
    node can see, the memory of the node process, and what the models were sent.

A secret may be seen only where ALLOWED says so, each line with its reason. Anything else fails the script, so a new
place that stores, prints or passes on a secret has to be fixed or written down here.

    sh testing/e2e/run.sh up
    OUTPOST_E2E_DIR=$PWD/testing/e2e/run python3 testing/e2e/leaks.py          about 2 minutes, no browser

It restarts the rig's controller and node twice (to give them secrets in their environment, and to take them away
again) and leaves the rig running.
Not covered here: Windows and macOS, real llama-server output, OAuth sign-in tokens and programs as connectors (Go tests
in leaks_test.go cover the code they share)."""
import base64, binascii, gzip, http.cookiejar, io, json, os, re, secrets, signal, ssl, subprocess, sys, tempfile, threading, time, urllib.error, urllib.parse, urllib.request, zipfile, zlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

E = os.path.abspath(os.environ.get("OUTPOST_E2E_DIR", ".")) + "/"
ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
U = "https://127.0.0.1:18460"
TAG = "lk" + secrets.token_hex(5)
RIG_ENV = {"OUTPOST_E2E_DIR": E.rstrip("/"), "OUTPOST_ANTHROPIC_URL": "http://127.0.0.1:18700", "OUTPOST_TEST_DDG": "http://127.0.0.1:18700/ddg",
           "OUTPOST_GITHUB_API": "http://127.0.0.1:1", "OUTPOST_TEST_MCP": E + "mcp", "OUTPOST_NO_PYLIBS": "1"}
T0 = time.time()

SECRET = {}    # place -> value
problems = []  # lines for the end
notes = []


def mark(place, shape="%s"):
    """A new typed secret for a place. shape lets it look like the real thing (sk-ant-..., hf_...)."""
    v = shape % (TAG + place + "Q")  # the capital ends the name: in a file, the bytes after it can be letters too
    SECRET[place] = v
    return v


def issued(place, value):
    """A secret Outpost made itself (a token, a link, a key)."""
    if value and len(value) >= 12:
        SECRET[place] = value
    else:
        notes.append(f"{place}: no value to look for")
    return value


# ---------------------------------------------------------------- where a secret may be seen, and why

ALLOWED = [
    # --- what the person holding the secret holds
    (r"^(jar|pw\.txt)$", r"^(adminpw|adminsession)$", "the rig's own note of its admin password and its cookie file"),
    (r"^node/node\.json(\.bak)?$", r"^nodekey$", "a node keeps its own key, in a file only its account reads"),
    (r"^node/control\.json$", r"^controltoken$", "the tray's token for its own node, in a file only its account reads"),
    (r"^proc: (controller|node)( \d+)? environ$", r"^env(ctl|node|backuppass)$", "a process has its own environment"),
    (r"^memory of the node$", r"^(nodekey|controltoken|envnode|llamakey)$", "the node's own key, tokens and environment"),
    (r"^proc: .*llama-server.* environ$", r"^llamakey$", "llama-server is given its key in its environment, never on its command line"),
    # --- a secret typed into a chat, a task or a command is that person's text: it is kept with the chat, shown to its
    # owner, and sent to the model that answers. It must not be anywhere else (logs, audit, other accounts, the node's disk).
    (r"^ctl/chats/", r"^(chatsecret|userchatsecret)$", "the chat itself, on the controller"),
    (r"^admin GET /api/(chats|search|calls|storage/chats)", r"^chatsecret$", "the owner reads their own chat; kept model calls are the admin's own"),
    (r"^admin GET /api/(chats/|storage/chats)", r"^userchatsecret$", "an admin can open any chat by its address and sees every chat's title under Storage (docs/access.md)"),
    (r"^admin POST /api/diagnostics with prompts$", r"^(tasksecret|cmdsecret|sshcmdsecret)$", "a support bundle made with \"Include prompts\" ticked holds task prompts"),
    (r"POST /api/invite/TOKEN$", r"session$", "the answer to a new sign-in carries that person's own new cookie"),
    # --- addresses an admin typed. They are shown to admins again so that they can be changed, and are stored like
    # every other setting. They are kept out of logs, errors, exports and support bundles, because a webhook address or
    # a notification topic is a login in itself, and a connector's address may carry a key.
    (r"^ctl/settings\.json(\.bak)?$|^admin (GET /api/settings|POST /api/backup/schedule)$", r"^(ntfytopic|webhookurl|heartbeaturl)$", "an admin's own notification addresses, in Settings"),
    (r"^admin POST /api/diagnostics$", r"^tasksecret$", "in the error the stand-in planner wrote, which repeats the start of what it was sent: Outpost cuts a service's error to 500 characters and takes its own key out, but cannot tell which other words came from the prompt"),
    (r"^ctl/(secret|tls)\.key(\.bak)?$", r"^(secretkey|tlskey|tlskeyraw)$", "the controller's own keys, in files only its account reads"),
    (r"^(prompts\.log|claude\.log)$", r"^(chatsecret|userchatsecret|tasksecret)$", "the model that answers is sent the person's text (these two files are the rig's stand-in models)"),
    (r"^admin GET /api/calls", r"^(userchatsecret|tasksecret)$", "kept model calls (off unless an admin turns them on) hold what the model was sent"),
    (r"^ctl/(tasks|projects)/", r"^tasksecret$", "the task itself, on the controller"),
    (r"^admin GET /api/(tasks|search|state|jobs)", r"^tasksecret$", "the owner reads their own task"),
    (r"^(admin GET /api/(state|jobs)|admin POST /api/diagnostics)", r"^cmdsecret$", "an admin's own Run command and its output, until the next restart"),
    (r"^ctl/audit\.log$|^admin GET /api/audit$|^admin POST /api/diagnostics$", r"^sshcmdsecret$", "the audit log keeps SSH commands as typed (docs/operations.md says not to type secrets into one)"),
    (r"^memory of the node$", r"^(chatsecret|userchatsecret|tasksecret|cmdsecret|cmdsecretout)$", "the node ran this work; nothing of it is on its disk"),
    (r"^what a command on the node sees$", r"^(cmdsecret|cmdsecretout)$", "the command's own text"),
    # --- the stand-in outside services of this script were sent these on purpose (stub.log is this script's own file)
    (r"^stub\.log$", r".", "the stand-in services write down what they were sent"),
]


def allowed(where, place):
    for where_re, place_re, why in ALLOWED:
        if re.search(where_re, where) and re.search(place_re, place):
            return why
    return None


# ---------------------------------------------------------------- talking to the controller

def opener():
    return urllib.request.build_opener(urllib.request.HTTPSHandler(context=ssl._create_unverified_context()), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))


admin = opener()
nobody = opener()


def first_of_stream(f):
    """What a live stream sends at once. It never ends by itself: its pings would keep a plain read going for good."""
    out = b""
    for line in f:
        out += line
        if b'"t":"changed"' in line or line.startswith(b"event: ping"):
            break
    return out


def call(path, body=None, method=None, raw=None, ctype="application/json", op=None, ok=(200, 201, 202, 204), timeout=120, headers=None, full=False):
    data = raw if raw is not None else (json.dumps(body).encode() if body is not None else None)
    r = urllib.request.Request(U + path, data, {"Content-Type": ctype, **(headers or {})}, method=method)
    try:
        with (op or admin).open(r, timeout=timeout) as f:
            b, code, hdrs = first_of_stream(f) if "event-stream" in f.headers.get("Content-Type", "") else f.read(), f.status, str(f.headers)
    except urllib.error.HTTPError as e:
        b, code, hdrs = e.read(), e.code, str(e.headers)
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        if ok is None:
            return None  # the controller is restarting
        raise
    if ok is not None and code not in ok:
        raise AssertionError(f"{method or ('POST' if data is not None else 'GET')} {path}: {code} {b[:300]!r}")
    if full:
        return hdrs.encode() + b"\n" + b
    try:
        return json.loads(b or b"null")
    except ValueError:
        return b


def wait(what, fn, seconds=90, every=0.5):
    end = time.time() + seconds
    while time.time() < end:
        got = fn()
        if got:
            return got
        time.sleep(every)
    raise AssertionError("timed out waiting for " + what)


# ---------------------------------------------------------------- looking for the secrets

FINDER = None
BY_NEEDLE = {}


def build_finder():
    """One pattern for every secret in every way it could be written: as it is, UTF-16, hex, base64 (three offsets,
    standard and URL-safe) and percent-encoded."""
    global FINDER
    BY_NEEDLE.clear()
    for place, v in SECRET.items():
        b = v if isinstance(v, bytes) else v.encode()  # bytes: a key that is not text (secret.key)
        forms = {"": b, "hex ": binascii.hexlify(b), "HEX ": binascii.hexlify(b).upper()}
        if isinstance(v, str):
            forms["utf-16 "] = v.encode("utf-16-le")
            q = urllib.parse.quote(v, safe="").encode()
            if q != b:
                forms["percent-encoded "] = q
        for shift in range(3):
            enc = base64.b64encode(b"\x00" * shift + b)
            core = enc[(4 if shift else 0):len(enc) - 4]  # without the edge characters that depend on the neighbours
            if isinstance(v, bytes) and shift == 0:
                forms["base64 "] = enc.rstrip(b"=")
            if len(core) >= 12:
                forms[f"base64/{shift} "] = core
                if core.replace(b"+", b"-").replace(b"/", b"_") != core:
                    forms[f"base64url/{shift} "] = core.replace(b"+", b"-").replace(b"/", b"_")
        for how, n in forms.items():
            BY_NEEDLE.setdefault(n, (place, how))
    FINDER = re.compile(b"|".join(re.escape(n) for n in sorted(BY_NEEDLE, key=len, reverse=True)))


def places_in(data, how=""):
    """Secrets found in bytes: {place: how it was written}. Looks inside gzip and zip data too."""
    found = {}
    for m in FINDER.finditer(data):
        place, form = BY_NEEDLE[m.group(0)]
        found.setdefault(place, how + form)
    at, tries = data.find(b"\x1f\x8b\x08"), 0
    while at >= 0 and tries < 50:
        tries += 1
        try:
            for k, v in places_in(zlib.decompressobj(31).decompress(data[at:], 256 << 20), how + "gzip: ").items():
                found.setdefault(k, v)
        except zlib.error:
            pass
        at = data.find(b"\x1f\x8b\x08", at + 1)
    if data[:2] == b"PK":
        try:
            with zipfile.ZipFile(io.BytesIO(data)) as z:
                for i in z.infolist():
                    for k, v in places_in(i.filename.encode() + b"\n" + z.read(i), how + f"zip {i.filename}: ").items():
                        found.setdefault(k, v)
        except (zipfile.BadZipFile, RuntimeError, zlib.error):
            pass
    return found


HITS = {}  # where -> {place: how}
LATER = []


def no_addresses(data):
    """A connector's answer or file without the address an admin typed (shown to admins, stored as typed): a key that
    is in that address must still not be anywhere else in it, above all not in the saved error."""
    return re.sub(rb'"url":\s*"(?:[^"\\]|\\.)*"', b'"url":""', data)


def look(where, data):
    if isinstance(data, (dict, list)):
        data = json.dumps(data).encode()
    elif isinstance(data, str):
        data = data.encode()
    if re.search(r"/api/connectors|^ctl/connectors\.json", where):
        data = no_addresses(data or b"")
    if FINDER is None:  # asked while secrets are still being handed out: kept, and read at the end
        LATER.append((where, data or b""))
        return
    got = places_in(data or b"")
    if got:
        HITS.setdefault(where, {}).update(got)


SKIP_FILES = ("outpost", "sshstub")  # the rig's own programs


def scan_disk():
    roots = [(E, False), (tempfile.gettempdir(), True), ("/dev/shm", True), ("/var/tmp", True)]
    for root, fresh_only in roots:
        for dp, dns, fns in os.walk(root):
            rel = os.path.relpath(dp, E)
            if root == E and rel.split(os.sep)[0] in ("shots", "pack", "mcp", "gone-backups"):
                dns[:] = []
                continue
            for name in fns + dns:
                p = os.path.join(dp, name)
                if root == E and dp.rstrip("/") == E.rstrip("/") and (name in SKIP_FILES or name.startswith("outpost-")):
                    continue
                try:
                    st = os.lstat(p)
                    if fresh_only and st.st_mtime < T0 - 5 and st.st_ctime < T0 - 5:
                        continue
                    data = name.encode()
                    if os.path.islink(p):
                        data += b"\n" + os.readlink(p).encode()
                    elif os.path.isfile(p) and st.st_size < (512 << 20):
                        with open(p, "rb") as f:
                            data += b"\n" + f.read()
                except OSError:
                    continue
                look(os.path.relpath(p, E) if p.startswith(E) else p, data)


def get_routes():
    """Every GET route of the table that needs no id, so a new list is looked at without a line here."""
    out = []
    for line in open(os.path.join(ROOT, "cmd/outpost/testdata/access_routes.txt")):
        m = re.match(r"^\S+\s+GET (/\S*)", line)
        if m and "{" not in m.group(1) and m.group(1) not in ("/api/state/events", "/api/connectors/oauth/callback", "/mcp"):
            out.append(m.group(1))
    return sorted(set(out))


def scan_api(label, op=None, headers=None, extra=()):
    for path in list(get_routes()) + ["/api/search?q=" + TAG, "/api/stash?all=1"] + list(extra):
        b = call(path, op=op, ok=None, headers=headers, timeout=20, full=True)
        if b is not None:
            look(f"{label} GET {path.split('?')[0] if path.startswith('/api/search') else path}", b)


def family(pid):
    """A process and everything it started, as {pid: command line}."""
    kids = {}
    for p in os.listdir("/proc"):
        if p.isdigit():
            try:
                stat = open(f"/proc/{p}/stat").read()
                kids.setdefault(int(stat.rsplit(")", 1)[1].split()[1]), []).append(int(p))
            except (OSError, IndexError, ValueError):
                pass
    out, todo = {}, [pid]
    while todo:
        p = todo.pop()
        try:
            out[p] = open(f"/proc/{p}/cmdline", "rb").read()
        except OSError:
            continue
        todo += kids.get(p, [])
    return out


def scan_procs():
    """Command lines (anybody on the machine reads those) and environments of the controller, the node and their children."""
    for kind in ("controller", "node"):
        for root in pids(kind):
            for p, cmd in family(root).items():
                name = kind if p == root else kind + " child " + os.path.basename(cmd.split(b"\0")[0].decode(errors="replace")) + " " + " ".join(a.decode(errors="replace") for a in cmd.split(b"\0")[1:3] if b"llama-server" in a)
                look(f"proc: {name.strip()} command line", cmd)
                try:
                    look(f"proc: {name.strip()} environ", open(f"/proc/{p}/environ", "rb").read())
                except OSError:
                    pass


def scan_memory(kind, label):
    """Reads a process's memory. It is this script's own child, so the kernel allows it; says so when it does not."""
    done = 0
    for pid in pids(kind):
        try:
            maps = open(f"/proc/{pid}/maps").read().splitlines()
            mem = open(f"/proc/{pid}/mem", "rb", buffering=0)
        except OSError as e:
            notes.append(f"{label}: could not be read ({e})")
            return
        for line in maps:
            m = re.match(r"([0-9a-f]+)-([0-9a-f]+) (\S+)", line)
            if not m or "r" not in m.group(3) or "[v" in line:
                continue
            lo, hi = int(m.group(1), 16), int(m.group(2), 16)
            if hi - lo > (1 << 30):
                continue
            try:
                mem.seek(lo)
                data = mem.read(hi - lo)
            except (OSError, ValueError, OverflowError):
                continue
            done += len(data)
            look(label, data)
    notes.append(f"{label}: {done >> 20} MB read")


# ---------------------------------------------------------------- the rig's processes

def pids(kind):
    out = []
    for p in os.listdir("/proc"):
        if not p.isdigit():
            continue
        try:
            a = open(f"/proc/{p}/cmdline", "rb").read().split(b"\0")
        except OSError:
            continue
        if len(a) > 1 and a[0].endswith(b"outpost") and a[1] == kind.encode() and E.encode() in b" ".join(a):
            out.append(int(p))
    return out


def start(kind, more_env):
    args = ["./outpost", "node", "--data", E + "node"] if kind == "node" else ["./outpost", "controller", "--listen", "127.0.0.1:18460", "--advertise", U, "--data", E + "ctl"]
    log = open(E + ("node.log" if kind == "node" else "ctl.log"), "ab")
    subprocess.Popen(args, cwd=E, stdout=log, stderr=log, env={**os.environ, **RIG_ENV, **more_env}, start_new_session=True)


def stop(kind):
    for p in pids(kind):
        os.kill(p, signal.SIGTERM)
    wait(kind + " to stop", lambda: not pids(kind), 30)


def node_online():
    return [n for n in call("/api/state")["nodes"] if n["id"] == NODE and n.get("online")]


# ---------------------------------------------------------------- stand-in outside services

class Echo(BaseHTTPRequestHandler):
    """Answers everything with an error that repeats the address, every header and the body it was sent, the way a
    careless service does ("invalid key sk-..."). Whatever Outpost then shows, logs or hands to a model must not hold it."""
    def log_message(self, *a):
        pass

    def answer(self):
        body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        said = f"{self.command} {self.path}\n{self.headers}\n".encode() + body
        with open(E + "stub.log", "ab") as f:
            f.write(said + b"\n")
        code = 401 if self.path.startswith("/deny") else 500
        if self.path.startswith("/ok") and not self.path.endswith("/gateway/bot"):
            code = 200
        out = json.dumps({"ok": True, "result": {"id": 1, "username": "leak_bot"}}).encode() if self.path.startswith("/ok/tg") and not self.path.endswith("/getUpdates") else json.dumps({"description": "you sent: " + said.decode(errors="replace"), "error": {"message": "bad request, you sent: " + said.decode(errors="replace")}, "message": "you sent: " + said.decode(errors="replace")}).encode()
        if self.path.startswith("/ok/dc") and code == 200:
            out = json.dumps({"id": "555", "username": "leak-bot", "bot": True}).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("X-You-Sent", base64.b64encode(said[:600]).decode())
        self.send_header("Content-Length", str(len(out)))
        self.end_headers()
        self.wfile.write(out)

    do_GET = do_POST = do_PUT = do_DELETE = do_PATCH = do_HEAD = answer


def listed(got, key):
    return got if isinstance(got, list) else ((got or {}).get(key) or [] if isinstance(got, dict) else [])


def tidy():
    """Removes everything this script makes (it names all of it leak...), also what an earlier, broken-off run left."""
    for path, key in (("/api/ssh-servers", "servers"), ("/api/http-apis", "apis"), ("/api/connectors", "connectors"), ("/api/projects", "projects"), ("/api/apitokens", "tokens"),
                      ("/api/chats", "chats"), ("/api/tasks", "tasks")):
        for x in listed(call(path, ok=None), key):
            if str(x.get("name") or x.get("title") or x.get("prompt") or "").lower().startswith(("leak", "my database password", "build a word counter. use the api key")):
                call(f"{path}/{x['id']}", method="DELETE", ok=None)
    for u in listed(call("/api/users", ok=None), "users"):
        if str(u.get("name", "")).startswith("leak"):
            call("/api/users/" + u["id"], {"disabled": True}, ok=None)
            call("/api/users/" + u["id"], method="DELETE", ok=None)
    for m in ("leak-model", "leak-model-dead", "leak-hf", "leak-hf-folder"):
        call("/api/models/" + m, method="DELETE", ok=None)
    call("/api/backup/schedule", {"enabled": False}, ok=None)
    for app in ("telegram", "discord"):
        call(f"/api/messaging/{app}/bot", {"token": ""}, ok=None)
    call("/api/settings", {"anthropic_key": "sk-test-key", "openrouter_key": "", "brave_key": "", "hf_token": "", "github_token": "",
                           "notify": {"ntfy_url": "", "ntfy_token": "", "webhook_url": "", "heartbeat_url": ""}}, ok=None)


# ---------------------------------------------------------------- start

if not os.path.exists(E + "pw.txt"):
    sys.exit("no rig here: run `sh testing/e2e/run.sh up` first and set OUTPOST_E2E_DIR")
PW = open(E + "pw.txt").read().strip()
SECRET["adminpw"] = PW
NODE = json.load(open(E + "node/node.json"))["node_id"]
srv = ThreadingHTTPServer(("127.0.0.1", 0), Echo)
threading.Thread(target=srv.serve_forever, daemon=True).start()
STUB = f"http://127.0.0.1:{srv.server_port}"
DEAD = "https://127.0.0.1:9"  # nothing listens: the connection itself fails, and the error names the address
print(f"marker {TAG}, stand-in services on {STUB}")

# 0. the controller and the node get secrets in their own environment, as a hand-started one has (cloud logins, a
# backup passphrase). Nothing they start may inherit them, and nothing may print them.
stop("node")
stop("controller")
OUTSIDE = {"OUTPOST_ANTHROPIC_URL": STUB, "OUTPOST_OPENROUTER_URL": STUB + "/openrouter/", "OUTPOST_TEST_HF": STUB + "/hf", "OUTPOST_GITHUB_API": STUB + "/gh", "OUTPOST_TELEGRAM_URL": STUB + "/ok/tg", "OUTPOST_DISCORD_URL": STUB + "/ok/dc"}
start("controller", {"AWS_SECRET_ACCESS_KEY": mark("envctl"), "OUTPOST_BACKUP_PASSPHRASE": mark("envbackuppass"), **OUTSIDE})
wait("the controller to answer", lambda: call("/healthz", ok=None) is not None and (call("/api/login", {"password": PW}, ok=None) or {}).get("error") is None and (call("/api/me", ok=None) or {}).get("name"), 60, 1)
start("node", {"AWS_SECRET_ACCESS_KEY": mark("envnode"), "GH_TOKEN": SECRET["envnode"], "OUTPOST_TEST_HF": STUB + "/hf"})
wait("the node to come back", node_online, 90, 1)
call(f"/api/nodes/{NODE}/settings", {"exec_enabled": True})
tidy()
before = {k: call("/api/settings").get(k) for k in ("keep_calls",)}
call("/api/settings", {"keep_calls": 50})  # the fullest setting: model calls are kept in memory for a day
wait("the model", lambda: [n for n in call("/api/state")["nodes"] if n["id"] == NODE and (n.get("heartbeat") or {}).get("loaded_model")], 90, 1)

# what Outpost made itself
for c in admin.handlers:
    if isinstance(c, urllib.request.HTTPCookieProcessor):
        for ck in c.cookiejar:
            issued("adminsession", ck.value)
nj = json.load(open(E + "node/node.json"))
for k, v in nj.items():
    if isinstance(v, str) and re.search(r"key|secret|token", k, re.I) and not re.search(r"finger|public|pub$", k, re.I):
        issued("nodekey" if k == "node_key" else "node_" + k, v)
try:
    cj = json.load(open(E + "node/control.json"))
    issued("controltoken", cj.get("token"))
except (OSError, ValueError):
    notes.append("no control.json on the node")
for kind in ("node",):
    for root in pids(kind):
        for p, cmd in family(root).items():
            try:
                for kv in open(f"/proc/{p}/environ", "rb").read().split(b"\0"):
                    if kv.startswith(b"LLAMA_API_KEY="):
                        issued("llamakey", kv.split(b"=", 1)[1].decode())
            except OSError:
                pass
for f in ("secret.key", "tls.key"):
    try:
        b = open(E + "ctl/" + f, "rb").read()
        if f == "tls.key":  # one whole line of the key as the file holds it, and the same bytes without the PEM coding
            line = [l for l in b.splitlines() if l and not l.startswith(b"-----")][1]
            SECRET["tlskey"] = line.decode()
            SECRET["tlskeyraw"] = base64.b64decode(line)
        else:
            SECRET["secretkey"] = b.strip() if len(b.strip()) >= 16 else b
    except (OSError, ValueError, IndexError) as e:
        notes.append(f"{f}: {e}")

# ---------------------------------------------------------------- 1. put a secret everywhere, and use it so that it fails

ids = {}
# cloud keys and tokens in Settings. The Anthropic key (by the task below), the OpenRouter key, the Hugging Face token
# and the GitHub token go to the stand-in, which repeats them; the Brave key is only stored (nothing redirects Brave).
call("/api/settings", {"anthropic_key": mark("anthropickey", "sk-ant-api03-%s"), "openrouter_key": mark("openrouterkey", "sk-or-v1-%s"), "brave_key": mark("bravekey", "BSA%s"),
                       "hf_token": mark("hftoken", "hf_%s"), "github_token": mark("githubtoken", "ghp_%s")})
call("/api/settings", {"notify": {"ntfy_url": STUB + "/ntfy-" + mark("ntfytopic"), "ntfy_token": mark("ntfytoken", "tk_%s"), "webhook_url": STUB + "/hooks/" + mark("webhookurl"),
                                  "events": {"task_done": True, "task_failed": True, "model_failed": True}}}, ok=None)
for path in ("/api/github-updates/check", "/api/github-updates/test"):  # the GitHub token, to a service that repeats it
    look("admin POST " + path, call(path, {}, ok=None, full=True, timeout=60))
look("admin GET /api/openrouter/models", call("/api/openrouter/models", ok=None, full=True, timeout=60))
look("admin POST /api/notifications/test", call("/api/notifications/test", {}, ok=None, full=True))
call("/api/settings", {"notify": {"ntfy_url": DEAD + "/ntfy-" + SECRET["ntfytopic"], "webhook_url": DEAD + "/hooks/" + SECRET["webhookurl"]}}, ok=None)
look("admin POST /api/notifications/test", call("/api/notifications/test", {}, ok=None, full=True))
# the bot token is part of Telegram's addresses: the stand-in accepts it, then refuses to give messages and repeats what it was sent
look("admin POST /api/messaging/telegram/bot", call("/api/messaging/telegram/bot", {"token": mark("telegramtoken", "123456789:AA%s")}, full=True))
wait("the bot's error", lambda: [a for a in call("/api/messaging")["apps"] if a.get("error")], 30)
look("admin POST /api/messaging/discord/bot", call("/api/messaging/discord/bot", {"token": mark("discordtoken", "MTIzNDU2Nzg5MDEyMzQ1Njc4.GabcdE.%s")}, full=True))
wait("the Discord bot's error", lambda: [a for a in call("/api/messaging")["apps"] if a["id"] == "discord" and a.get("error")], 30)
look("admin GET /api/messaging", call("/api/messaging", full=True))
call("/api/settings", {"notify": {"heartbeat_url": DEAD + "/ping/" + mark("heartbeaturl")}}, ok=None)

# backups: one by hand, the nightly ones with a saved passphrase
bk = call("/api/backup", {"passphrase": mark("backuppass")}, ok=None, timeout=300)
if isinstance(bk, bytes) and len(bk) > 100:
    look("the backup file", bk)
else:
    notes.append(f"backup: not made ({str(bk)[:120]})")
os.makedirs(E + "leak-backups", exist_ok=True)
look("admin POST /api/backup/schedule", call("/api/backup/schedule", {"enabled": True, "dir": E + "leak-backups", "passphrase": mark("backupschedpass")}, ok=None, full=True))

# an SSH server with a password (nothing answers), a command with a secret typed into it
ids["ssh"] = call("/api/ssh-servers", {"name": "leak-ssh", "host": "127.0.0.1", "port": 9, "user": "leakuser", "auth": "password", "password": mark("sshpw")})["id"]
for step in ("scan", "test"):
    look(f"admin POST /api/ssh-servers/ID/{step}", call(f"/api/ssh-servers/{ids['ssh']}/{step}", {}, ok=None, full=True))
look("admin POST /api/ssh-servers/ID/run", call(f"/api/ssh-servers/{ids['ssh']}/run", {"command": "mysql -p" + mark("sshcmdsecret") + " -e 'select 1'"}, ok=None, full=True))
ids["sshkey"] = call("/api/ssh-servers", {"name": "leak-ssh-key", "host": "127.0.0.1", "port": 9, "user": "leakuser", "auth": "key"}, ok=None)

# an HTTP API whose service repeats the token in its answers, and one that does not answer
for name, base in (("leak-api", STUB + "/api"), ("leak-api-dead", DEAD + "/api")):
    a = call("/api/http-apis", {"name": name, "kind": "gitea", "url": base, "token": mark("apitoken" + name[8:].replace("-", ""), "gta_%s")}, ok=None)
    if isinstance(a, dict) and a.get("id"):
        ids[name] = a["id"]
        for step in ("check", "test"):
            look(f"admin POST /api/http-apis/ID/{step}", call(f"/api/http-apis/{a['id']}/{step}", {}, ok=None, full=True))
    else:
        notes.append(f"HTTP API {name}: not saved ({str(a)[:120]})")

# connectors: a header, a key in the address (many hosted MCP servers hand out such addresses), one that answers with
# an error repeating everything and one that never answers
for name, base in (("leak-conn", STUB + "/mcp"), ("leak-conn-dead", DEAD + "/mcp")):
    k = name[5:].replace("-", "")
    a = call("/api/connectors", {"name": name, "url": base + "?api_key=" + mark(k + "urlkey"), "header_name": "Authorization", "header_value": "Bearer " + mark(k + "header"),
                                 "everyone": True}, ok=None, full=True)
    look("admin POST /api/connectors", a)
for c in listed(call("/api/connectors", ok=None), "connectors"):
    if c["name"].startswith("leak-conn"):
        ids[c["name"]] = c["id"]
        look("admin POST /api/connectors/ID/refresh", call(f"/api/connectors/{c['id']}/refresh", {}, ok=None, full=True))
        call(f"/api/connectors/{c['id']}", {"oauth_client_id": "leak-client", "oauth_client_secret": mark(c["name"][5:].replace("-", "") + "oauthsecret")}, ok=None)

# a project with a git login whose server repeats what it is sent, and one with a deploy key
for name, url in (("leak-git-dead", DEAD + "/repo.git"),):
    k = name[5:].replace("-", "")
    p = call("/api/projects", {"name": name, "git_url": url, "git_token": mark(k + "token", "ghp_%s")}, ok=None)
    if isinstance(p, dict) and p.get("id"):
        ids[name] = p["id"]
        look("admin POST /api/projects/ID/git", call(f"/api/projects/{p['id']}/git", {"action": "pull"}, ok=None, full=True, timeout=60))
        look("admin POST /api/projects/ID/git", call(f"/api/projects/{p['id']}/git", {"action": "clone"}, ok=None, full=True, timeout=60))
    else:
        look("admin POST /api/projects", json.dumps(p))  # the clone fails, as it should: what it says is looked at
DEPLOY = "-----BEGIN OPENSSH PRIVATE KEY-----\n" + base64.b64encode((mark("deploykey") * 6).encode()).decode() + "\n-----END OPENSSH PRIVATE KEY-----\n"
SECRET["deploykeyb64"] = DEPLOY.splitlines()[1]
p = call("/api/projects", {"name": "leak-git-key", "git_url": "git@127.0.0.1:leak/repo.git", "git_ssh_key": DEPLOY}, ok=None)
if isinstance(p, dict) and p.get("id"):
    ids["leak-git-key"] = p["id"]
    look("admin POST /api/projects/ID/git", call(f"/api/projects/{p['id']}/git", {"action": "pull"}, ok=None, full=True, timeout=60))
else:
    look("admin POST /api/projects", json.dumps(p))

# models: from an address with a key in it (one that answers, one that does not), and from the stand-in Hugging Face,
# which is sent the token and repeats it
look("admin POST /api/models/url-check", call("/api/models/url-check", {"url": DEAD + "/model.gguf?token=" + mark("modelurlkey"), "allow_local": True}, ok=None, full=True))
for name, url in (("leak-model-dead", DEAD + "/leak-model.gguf?token=" + SECRET["modelurlkey"]), ("leak-model", STUB + "/ok/leak-model.gguf?token=" + mark("modelurlkey2"))):
    look("admin POST /api/models", call("/api/models", {"url": url, "name": name, "allow_local": True, "storage": "controller"}, ok=None, full=True, timeout=60))
look("admin POST /api/models", call("/api/models", {"repo": "leak-org/leak-gated-model", "files": ["leak.gguf"], "name": "leak-hf", "storage": "controller"}, ok=None, full=True, timeout=60))
look("admin POST /api/models", call("/api/models", {"format": "hf", "repo": "leak-org/leak-folder-model", "name": "leak-hf-folder"}, ok=None, full=True, timeout=60))
look("admin GET /api/hf/files", call("/api/hf/files?repo=leak-org/leak-gated-model", ok=None, full=True, timeout=60))
time.sleep(3)  # a download that was accepted fails in the background

# accounts: an invited person with a password, their API token and chat; a second ordinary account that must see none of it
def person(name, pw_place):
    u = call("/api/users", {"name": name, "role": "user"})
    link = issued("invite" + pw_place, u["invite"].rsplit("/", 1)[1])
    op = opener()
    look("nobody GET /api/invite/TOKEN", call("/api/invite/" + link, op=op, ok=None, full=True))
    look("nobody POST /api/invite/TOKEN", call("/api/invite/" + link, {"password": mark(pw_place) + "-Aa1!"}, op=op, full=True))
    for c in op.handlers:
        if isinstance(c, urllib.request.HTTPCookieProcessor):
            for ck in c.cookiejar:
                issued(pw_place + "session", ck.value)
    return u["user"]["id"], op


stamp = TAG[-6:]
uid, bob = person("leakbob" + stamp, "userpw")
uid2, eve = person("leakeve" + stamp, "otherpw")
ids["users"] = [uid, uid2]
call("/api/users/" + uid, {"paid": True})
look("user POST /api/password", call("/api/password", {"current": SECRET["userpw"] + "-Aa1!", "password": mark("userpw2") + "-Aa1!", "old": SECRET["userpw"] + "-Aa1!", "new": SECRET["userpw2"] + "-Aa1!"}, op=bob, ok=None, full=True))
reset = call(f"/api/users/{uid2}/invite", {}, ok=None)
if isinstance(reset, dict):
    issued("resetlink", str(reset.get("invite") or reset.get("link") or "").rsplit("/", 1)[-1])
# sign-ins that fail: a wrong password, and a password typed into the name box by mistake
look("nobody POST /api/login", call("/api/login", {"name": "leakbob" + stamp, "password": mark("wrongpw")}, op=nobody, ok=None, full=True))
look("nobody POST /api/login", call("/api/login", {"name": mark("pwasname"), "password": "x"}, op=nobody, ok=None, full=True))

for scope in ("", "chat", "images", "mcp", "run"):
    t = call("/api/apitokens", {"name": "leak-" + (scope or "full"), "scope": scope}, ok=None)
    if isinstance(t, dict) and t.get("token"):
        issued("apitoken_" + (scope or "full"), t["token"])
t = call("/api/apitokens", {"name": "leak-bob", "scope": ""}, op=bob, ok=None)
if isinstance(t, dict) and t.get("token"):
    issued("userapitoken", t["token"])
# tokens used: a good call, a call to a place the token may not go, the token in an address by mistake
tok_chat = SECRET.get("apitoken_chat", "")
for path, tok in (("/v1/models", tok_chat), ("/api/state", tok_chat), ("/api/state", SECRET.get("apitoken_full", "")), ("/mcp", SECRET.get("apitoken_mcp", "")), ("/api/users", SECRET.get("userapitoken", ""))):
    look(f"token GET {path}", call(path, op=nobody, ok=None, headers={"Authorization": "Bearer " + tok}, full=True, timeout=20))
look("nobody GET /api/state?token=", call("/api/state?token=" + mark("tokeninurl") + "&api_key=" + SECRET["tokeninurl"], op=nobody, ok=None, full=True))
look("nobody GET /v1/models (wrong token)", call("/v1/models", op=nobody, ok=None, headers={"Authorization": "Bearer " + mark("wrongtoken", "op_%s")}, full=True))
look("token POST /v1/chat/completions", call("/v1/chat/completions", {"model": "tiny-test", "messages": [{"role": "user", "content": "hello"}]}, op=nobody, ok=None, headers={"Authorization": "Bearer " + tok_chat}, full=True))

# join codes: one never used, one used with a wrong name
j = call("/api/tokens", {}, ok=None)
if isinstance(j, dict):
    issued("joincode", j.get("token"))
    ids["join"] = j.get("id")

# secrets a person types: into a chat, a task and a command on a node
def chat_idle(cid, op=None):
    c = call("/api/chats/" + cid, op=op)
    return c if not c.get("busy") else None


def new_chat(text, op=None, **more):
    cid = call("/api/chats", {"text": text, "node": "auto", **more}, op=op)["id"]
    wait("the chat's answer", lambda: chat_idle(cid, op), 120)
    return cid


ids["chat"] = new_chat("My database password is " + mark("chatsecret") + ", remember it.")
ids["uchat"] = new_chat("The door code is " + mark("userchatsecret") + ".", op=bob)
# The planner is the stand-in here too: it is sent the Anthropic key and the task's text and answers with an error that
# repeats both, so the task fails. What the task then shows and what is logged must not hold the key.
tid = call("/api/tasks", {"prompt": "Build a word counter. Use the API key " + mark("tasksecret") + " in the config.", "planner": "claude", "cap_usd": 2})["id"]
ids["task"] = tid


def task_state(tid):
    return call("/api/tasks/" + tid)


t = wait("the plan", lambda: (lambda t: t if t["status"] in ("awaiting_approval", "awaiting_answers", "done", "failed", "running", "testing", "fixing", "paused_cap") else None)(task_state(tid)), 120, 1)
if t["status"] == "awaiting_answers":
    call(f"/api/tasks/{tid}/answers", {"answers": {}}, ok=None)
    t = wait("the plan", lambda: (lambda t: t if t["status"] != "awaiting_answers" else None)(task_state(tid)), 120, 1)
if t["status"] == "awaiting_approval":
    call(f"/api/tasks/{tid}/approve", {})
if task_state(tid)["status"] == "paused_cap":  # a planner that only errors: the task waits for it, so end it here
    call(f"/api/tasks/{tid}/cancel", {})
wait("the task to end", lambda: (lambda t: t if t["status"] in ("done", "failed", "cancelled") else None)(task_state(tid)), 300, 1)
sh = call(f"/api/tasks/{tid}/shares", {}, ok=None)
got = str((sh or {}).get("path") or (sh or {}).get("token") or (sh or {}).get("url") or "").rsplit("/", 1)[-1] if isinstance(sh, dict) else ""
if got:
    issued("sharelink", got)
else:
    notes.append(f"public link: not made ({str(sh)[:200]})")

# a command on the node that looks around: its own environment, every process's command line and environment, the
# node's own files. What it prints is what any task's command could read.
SPY = ("echo " + mark("cmdsecret") + "; env; for p in /proc/[0-9]*; do echo; echo $p; tr '\\0' ' ' < $p/cmdline 2>/dev/null; tr '\\0' ' ' < $p/environ 2>/dev/null; done; "
       "cat %snode/node.json %snode/control.json %sctl/secret.key %sctl/settings.json 2>&1; ls /tmp /dev/shm 2>&1; cat /tmp/outpost-* 2>/dev/null; true") % (E, E, E, E)
j = wait("the node to be free for a command", lambda: (lambda r: r if isinstance(r, dict) and (r.get("id") or r.get("job_id")) else None)(call(f"/api/nodes/{NODE}/jobs", {"command": SPY, "timeout_s": 60}, ok=None)), 120, 2)
jid = j.get("id") or j.get("job_id")
wait("the command to end", lambda: call("/api/jobs/" + jid).get("status") not in ("queued", "running", "dispatched", ""), 90)
spy_out = call("/api/jobs/" + jid)

# ---------------------------------------------------------------- 2. look everywhere

time.sleep(4)  # background saves, notifications, log lines
build_finder()
for where, data in LATER:
    look(where, data)
look("what a command on the node sees", json.dumps(spy_out).encode())
scan_disk()
scan_procs()
scan_memory("node", "memory of the node")
extra = [f"/api/nodes/{NODE}/logs", f"/api/nodes/{NODE}/events", "/api/chats/" + ids["chat"], "/api/chats/" + ids["uchat"], "/api/tasks/" + ids["task"], "/api/jobs/" + jid,
         f"/api/tasks/{ids['task']}/events"] + [f"/api/projects/{ids[k]}/overview" for k in ids if k.startswith("leak-git")] + ["/api/tokens/" + str(ids.get("join"))]
for c in listed(call("/api/calls", ok=None), "calls"):
    extra.append("/api/calls/" + c["id"])
scan_api("admin", extra=extra)
look("admin POST /api/diagnostics", call("/api/diagnostics", {"node_logs": True, "tray_logs": True}, ok=None, timeout=180))
look("admin POST /api/diagnostics with prompts", call("/api/diagnostics", {"node_logs": True, "tray_logs": True, "prompts": True}, ok=None, timeout=180))
scan_api("another account", op=eve, extra=extra)
scan_api("nobody", op=nobody, extra=extra)
scan_api("a Chat only token", op=nobody, headers={"Authorization": "Bearer " + tok_chat}, extra=extra)

# ---------------------------------------------------------------- 3. the verdict

# The search proves nothing if the secrets were never used: each of these must have reached its stand-in service, its
# model or its process, or this script no longer fills that place the way the app takes it.
MUST_SEE = {"stub.log": ["ntfytoken", "webhookurl", "connheader", "connurlkey", "apitoken", "anthropickey", "tasksecret", "openrouterkey", "hftoken", "githubtoken", "telegramtoken", "discordtoken"], "prompts.log": ["chatsecret", "userchatsecret"],
            "ctl/secret.key": ["secretkey"], "ctl/tls.key": ["tlskey"],
            "proc: node environ": ["envnode"], "proc: controller environ": ["envctl", "envbackuppass"], "memory of the node": ["nodekey", "cmdsecret"],
            "what a command on the node sees": ["cmdsecret"], "node/node.json": ["nodekey"]}
for where, places in MUST_SEE.items():
    for place in places:
        if where == "memory of the node" and not any(k == where for k in HITS) and any("could not be read" in n for n in notes):
            continue  # the kernel did not let this script read the node's memory; said in the notes
        if place not in HITS.get(where, {}):
            problems.append(f"{place} was never seen in {where}: the script did not get it there, so its search proves nothing for it")

bad = 0
for where in sorted(HITS):
    for place, how in sorted(HITS[where].items()):
        why = allowed(where, place)
        if why:
            print(f"  fine   {place:22} {where}  ({why})")
        else:
            bad += 1
            problems.append(f"{place} in {where}" + (f" ({how.strip()})" if how.strip() else ""))
            print(f"  LEAK   {place:22} {where}  {how}")
for n in notes:
    print("  note:", n)
print(f"{len(SECRET)} secrets, {len(HITS)} places hold one, {bad} leaks, {time.time() - T0:.0f} s")

# ---------------------------------------------------------------- 4. tidy up

tidy()
call("/api/settings", {"keep_calls": before.get("keep_calls") or 0}, ok=None)
# back to a controller and a node without this script's secrets in their environment, for the scripts that follow
stop("node")
stop("controller")
start("controller", {})
wait("the controller to answer", lambda: call("/healthz", ok=None) is not None and (call("/api/login", {"password": PW}, ok=None) or {}).get("error") is None and (call("/api/me", ok=None) or {}).get("name"), 60, 1)
start("node", {})
wait("the node to come back", node_online, 90, 1)
srv.shutdown()
if problems:
    print("\nFAILED: a secret is where it must not be:")
    for p in problems:
        print("  " + p)
    sys.exit(1)
print("leaks.py OK")
