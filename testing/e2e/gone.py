"""Deleted means gone. Puts a marker text into every place a person can put data, uses it, deletes it each way the
app offers, then reads every file the controller and the node keep (also inside gzip and zip files, as base64 and as
UTF-16) and the lists the app serves, and fails when a marker is still there.

    sh testing/e2e/run.sh up
    OUTPOST_E2E_DIR=$PWD/testing/e2e/run python3 testing/e2e/gone.py          about 3 minutes, no browser

Nodes are checked after a finished, a failed, a cancelled, a timed-out and a crashed command (the node is killed in
the middle and started again), and after a task. What may stay, and why, is in KEEPS below: each line there is a
decision, written down in docs/operations.md ("What deleting removes"). A new place that keeps text makes this fail.

3D models need `openscad` on PATH (skipped with a line when it is missing). Not covered here, covered by Go tests
(gone_test.go): pictures (no picture model on the rig), programs as connectors, a node's encrypted chat caches."""
import base64, gzip, http.cookiejar, io, json, os, re, secrets, shutil, signal, ssl, struct, subprocess, sys, tempfile, time, urllib.error, urllib.parse, urllib.request, zipfile, zlib

E = os.path.abspath(os.environ.get("OUTPOST_E2E_DIR", ".")) + "/"
ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
U = "https://127.0.0.1:18460"
TAG = "qz" + secrets.token_hex(5)  # letters and digits only, so it reads the same in JSON, in a URL and in a file name
RIG_ENV = {"OUTPOST_E2E_DIR": E.rstrip("/"), "OUTPOST_ANTHROPIC_URL": "http://127.0.0.1:18700", "OUTPOST_TEST_DDG": "http://127.0.0.1:18700/ddg",
           "OUTPOST_GITHUB_API": "http://127.0.0.1:1", "OUTPOST_TEST_MCP": E + "mcp", "OUTPOST_NO_PYLIBS": "1"}
T0 = time.time()

# What may stay after a delete: (where it was found, marker) patterns -> why. Everything else is a failure.
KEEPS = [
    # "Keep in archive" when deleting a project is a choice to keep its uploads and outputs, in a folder named after it
    (r"ctl/archive/projects/", r"^(aprojname|aprojfile|aprojfilename)$", "the person chose Keep in archive for this project's files"),
    # the audit log is the record of who did what: it names the server, key, connector and account an admin added or
    # removed, and rolls over at 5 MB. It never holds a secret, a chat, a file or a prompt (checked below).
    (r"(ctl/audit\.log(\.1)?|GET /api/audit)$", r"^(sshname|sshuser|apiname|apiurl|connname|connurl|username|username2|tokenname|usertoken|instance)$", "the audit log names what an admin added or removed"),
]
# Markers that must never be readable on disk at any time, deleted or not: secrets are stored encrypted or hashed.
SECRETS = ["sshpw", "apitoken", "connheader", "gittoken", "anthropickey", "ntfytoken", "hftoken", "userpw"]

OWN_JOBS = set()  # ids of the commands this script ran on the node itself
made = set()      # every marker handed out
problems = []     # lines for the end


def mark(place):
    made.add(place)
    return TAG + place + "Q"  # the capital ends the name: in a file, the bytes after a marker can be letters too


def opener():
    return urllib.request.build_opener(urllib.request.HTTPSHandler(context=ssl._create_unverified_context()), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))


admin = opener()


def call(path, body=None, method=None, raw=None, ctype="application/json", op=None, ok=(200, 201, 202, 204), timeout=120):
    data = raw if raw is not None else (json.dumps(body).encode() if body is not None else None)
    r = urllib.request.Request(U + path, data, {"Content-Type": ctype}, method=method)
    try:
        with (op or admin).open(r, timeout=timeout) as f:
            b, code = f.read(), f.status
    except urllib.error.HTTPError as e:
        b, code = e.read(), e.code
    except (urllib.error.URLError, ConnectionError, TimeoutError):
        if ok is None:
            return None  # the controller is restarting
        raise
    if ok is not None and code not in ok:
        raise AssertionError(f"{method or ('POST' if data is not None else 'GET')} {path}: {code} {b[:300]!r}")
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


def multipart(fields, files):
    b = "----gone" + secrets.token_hex(8)
    out = io.BytesIO()
    for k, v in fields:
        out.write(f'--{b}\r\nContent-Disposition: form-data; name="{k}"\r\n\r\n{v}\r\n'.encode())
    for k, name, data in files:
        out.write(f'--{b}\r\nContent-Disposition: form-data; name="{k}"; filename="{name}"\r\nContent-Type: application/octet-stream\r\n\r\n'.encode() + data + b"\r\n")
    out.write(f"--{b}--\r\n".encode())
    return out.getvalue(), "multipart/form-data; boundary=" + b


def png(text):
    """A 2x2 PNG that carries text in a tEXt chunk and nowhere else."""
    def chunk(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data))
    return b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", 2, 2, 8, 2, 0, 0, 0)) + chunk(b"tEXt", b"Comment\x00" + text.encode()) + \
        chunk(b"IDAT", zlib.compress(b"\x00\x10\x20\x30\x40\x50\x60" * 2)) + chunk(b"IEND", b"")


def wav(text, seconds=1):
    """A quiet 16 kHz clip whose samples spell text once, so the clip itself can be looked for."""
    pcm = bytearray(16000 * 2 * seconds)
    pcm[100:100 + len(text)] = text.encode()
    return b"RIFF" + struct.pack("<I", 36 + len(pcm)) + b"WAVEfmt " + struct.pack("<IHHIIHH", 16, 1, 1, 16000, 32000, 2, 16) + b"data" + struct.pack("<I", len(pcm)) + bytes(pcm)


def b64(b):
    return base64.b64encode(b).decode()


# ---------------------------------------------------------------- reading every file

def needles():
    t = TAG.encode()
    out = {"plain": t, "utf-16": TAG.encode("utf-16-le")}
    for shift in range(3):  # base64 of the text at each of the three byte offsets, without the edge characters that depend on its neighbours
        enc = base64.b64encode(b"\x00" * shift + t)
        out[f"base64/{shift}"] = enc[(4 if shift else 0):len(enc) - 4]
    return out


NEEDLES = None
KIND = None


def places_in(data, how=""):
    """Markers found in bytes: {place: how it was written}. Looks inside gzip and zip data too."""
    found = {}
    for name, n in NEEDLES.items():
        at = data.find(n)
        while at >= 0:
            if name == "plain":
                m = KIND.match(data, at + len(n))
                place = (m.group(1) or m.group(0)).decode() if m else "?"
                if place not in made and place.endswith("q") and place[:-1] in made:
                    place = place[:-1]  # a name the app made lower-case
                found.setdefault(place, how + name)
            else:
                found.setdefault("?", how + name)
            at = data.find(n, at + 1)
    at = data.find(b"\x1f\x8b\x08")
    tries = 0
    while at >= 0 and tries < 50:
        tries += 1
        try:
            inner = zlib.decompressobj(31).decompress(data[at:], 256 << 20)
            for k, v in places_in(inner, how + "gzip: ").items():
                found.setdefault(k, v)
        except zlib.error:
            pass
        at = data.find(b"\x1f\x8b\x08", at + 1)
    if data[:2] == b"PK":
        try:
            with zipfile.ZipFile(io.BytesIO(data)) as z:
                for i in z.infolist():
                    for k, v in places_in(i.filename.encode() + b"\n" + z.read(i), how + "zip: ").items():
                        found.setdefault(k, v)
        except (zipfile.BadZipFile, RuntimeError, zlib.error):
            pass
    return found


SKIP_FILES = ("outpost", "sshstub", "prompts.log", "claude.log", "pw.txt", "settings-at-start.json")  # the rig's own tools and stubs, not Outpost's data


def _own_output():
    out = set()
    for fd in (1, 2):
        try:
            st = os.fstat(fd)
            out.add((st.st_dev, st.st_ino))
        except OSError:
            pass
    return out


OWN_OUTPUT = _own_output()

def scan_disk():
    """{file: {place: how}} for every file under the rig (controller data, node data, both logs) and every file under the
    temporary folders that changed since this script started, with names and link targets read as text too."""
    hits = {}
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
                    if (st.st_dev, st.st_ino) in OWN_OUTPUT:
                        continue  # this script's own report, sent to a file in a folder that is searched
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
                got = places_in(data)
                if got:
                    hits[p] = got
    return hits


def scan_api(op=None, label="admin"):
    """What the app still serves: the lists, search, spending, kept model calls, notifications, the support bundle, the
    settings export."""
    hits = {}
    pages = ["/api/state", "/api/chats", "/api/tasks", "/api/projects", "/api/templates", "/api/groups", "/api/memory", "/api/skills", "/api/stash?all=1",
             "/api/cad", "/api/images", "/api/search?q=" + TAG, "/api/spending", "/api/notifications", "/api/storage", "/api/storage/chats", "/api/me"]
    if op is None:
        pages += ["/api/calls", "/api/audit", "/api/users", "/api/ssh-servers", "/api/http-apis", "/api/connectors", "/api/settings", "/api/apitokens",
                  "/api/node-history", "/api/config/export", "/api/background-skills", "/api/sessions"]
    for path in pages:
        b = call(path, op=op, ok=None)
        got = places_in(b if isinstance(b, bytes) else json.dumps(b).encode())
        for place in got:  # say where in the answer it is
            got[place] = "at " + (where_in(b, TAG + place) or got[place])
        if got:
            hits[f"{label} GET {path}"] = got
    if op is None:
        for j in (call("/api/state", ok=None) or {}).get("jobs") or []:  # the newest jobs, each with what it returned
            if j["id"] in OWN_JOBS:
                continue  # the commands of step 3: nothing deletes a command an admin ran, a restart does
            b = call("/api/jobs/" + j["id"], ok=None)
            got = places_in(json.dumps(b).encode())
            for place in got:
                got[place] = "at " + (where_in(b, TAG + place) or got[place])
            if got:
                hits[f"admin GET /api/jobs/{j['id']} ({j.get('kind')}: {str(j.get('command'))[:40]})"] = got
        b = call("/api/diagnostics", {"node_logs": True, "tray_logs": True, "prompts": True}, ok=None, timeout=180)
        got = places_in(b if isinstance(b, bytes) else json.dumps(b).encode())
        if got:
            hits["admin POST /api/diagnostics"] = got
    return hits


def where_in(o, text, path=""):
    if isinstance(o, dict):
        for k, v in o.items():
            got = where_in(k, text, path + "." + str(k)) or where_in(v, text, path + "." + str(k))
            if got:
                return got
    elif isinstance(o, list):
        for i, v in enumerate(o):
            got = where_in(v, text, f"{path}[{i}]")
            if got:
                return got
    elif isinstance(o, str) and text in o:
        return path
    return ""


def kept(where, place):
    rel = os.path.relpath(where, E) if where.startswith("/") else where
    for file_re, place_re, why in KEEPS:
        if re.search(file_re, rel) and re.search(place_re, place):
            return why
    return None


def report(title, hits, must_be_gone):
    """Prints what was found; a marker in must_be_gone that is not a written-down keep is a problem."""
    bad = 0
    for where in sorted(hits):
        for place, how in sorted(hits[where].items()):
            if place not in must_be_gone and place != "?":
                continue
            why = kept(where, place)
            rel = os.path.relpath(where, E) if where.startswith(E) else where
            if why:
                print(f"  kept   {place:16} {rel} ({why})")
            else:
                bad += 1
                problems.append(f"{title}: {place} is still in {rel} ({how})")
                print(f"  LEFT   {place:16} {rel} ({how})")
    print(f"{title}: {'nothing left' if not bad else str(bad) + ' left behind'}")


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
        if len(a) > 1 and a[0].endswith(b"outpost") and a[1] == kind.encode() and E.rstrip("/").encode() in b" ".join(a):
            out.append(int(p))
    return out


def start(kind):
    args = ["./outpost", "node", "--data", E + "node"] if kind == "node" else ["./outpost", "controller", "--listen", "127.0.0.1:18460", "--advertise", U, "--data", E + "ctl"]
    log = open(E + ("node.log" if kind == "node" else "ctl.log"), "ab")
    subprocess.Popen(args, cwd=E, stdout=log, stderr=log, env={**os.environ, **RIG_ENV}, start_new_session=True)


def stop(kind, sig=signal.SIGTERM):
    ps = pids(kind)
    for p in ps:
        os.kill(p, sig)
    wait(kind + " to stop", lambda: not pids(kind), 30)


def node_online():
    return [n for n in call("/api/state")["nodes"] if n["id"] == NODE and n.get("online")]


def restart_controller():
    stop("controller")
    start("controller")
    wait("the controller to answer", lambda: call("/healthz", ok=None) is not None and (call("/api/login", {"password": PW}, ok=None) or {}).get("error") is None and (call("/api/me", ok=None) or {}).get("name"), 60, 1)
    wait("the node to come back", node_online, 90, 1)


# ---------------------------------------------------------------- start

if not os.path.exists(E + "pw.txt"):
    sys.exit("no rig here: run `sh testing/e2e/run.sh up` first and set OUTPOST_E2E_DIR")
NEEDLES = needles()
KIND = re.compile(rb"([a-z0-9]+?)Q|[a-z0-9]+")  # the second form: a name that was cut short or made lower-case
PW = open(E + "pw.txt").read().strip()
call("/api/login", {"password": PW})
NODE = json.load(open(E + "node/node.json"))["node_id"]
before = {k: call("/api/settings").get(k) for k in ("instance_name", "keep_calls", "kv_cache", "chat_web_search")}
node_before = next(n for n in call("/api/state")["nodes"] if n["id"] == NODE)
call(f"/api/nodes/{NODE}/settings", {"exec_enabled": True})
call("/api/settings", {"keep_calls": 50})  # the fullest setting: model calls are kept in memory for a day
wait("the node's model to be loaded", lambda: [n for n in call("/api/state")["nodes"] if n["id"] == NODE and (n.get("heartbeat") or {}).get("loaded_model")], 180, 1)  # a rig that was started a moment ago
print(f"marker {TAG}")


def chat_idle(cid, op=None):
    c = call("/api/chats/" + cid, op=op)
    return c if not c.get("busy") else None


def new_chat(text, op=None, **more):
    cid = call("/api/chats", {"text": text, "node": "auto", **more}, op=op)["id"]
    # A picture makes the rig fetch a vision model for its node, the first time (3.2 GB from Hugging Face where the
    # rig has the internet): two minutes were too few for that on a slower line.
    wait("the chat's answer", lambda: chat_idle(cid, op), 900 if more.get("images") else 120)
    return cid


def say(cid, text, op=None, **more):
    call(f"/api/chats/{cid}/messages", {"text": text, "node": "auto", **more}, op=op)
    return wait("the chat's answer", lambda: chat_idle(cid, op), 120)


# ---------------------------------------------------------------- 1. put a marker everywhere

ids = {}

# chats: text, a picture, a document, instructions, a title, an edit, another version, a reaction note, a branch
cid = new_chat("Tell me about " + mark("chattext"), images=[{"name": mark("chatimgname") + ".png", "data": b64(png(mark("chatimg")))}],
               docs=[{"name": mark("chatdocname") + ".csv", "data": b64(("a,b\n1," + mark("chatdoc") + "\n").encode())}], instructions="Always mention " + mark("chatinstr"))
c = say(cid, "And then " + mark("chattext2"))
user_msgs = [m for m in c["messages"] if m["role"] == "user"]
bot_msgs = [m for m in c["messages"] if m["role"] != "user"]
call(f"/api/chats/{cid}/edit", {"msg_id": user_msgs[-1]["id"], "text": "Edited to " + mark("chatedit"), "node": "auto"})
wait("the edited answer", lambda: chat_idle(cid), 120)
call(f"/api/chats/{cid}/meta", {"title": "Title " + mark("chattitle")})
call(f"/api/chats/{cid}/instructions", {"instructions": "Now mention " + mark("chatinstr2")})
call(f"/api/chats/{cid}/react", {"msg_id": bot_msgs[0]["id"], "react": "\U0001F44E", "note": "too long " + mark("chatreact")})
branch = call(f"/api/chats/{cid}/branch", {"msg_id": user_msgs[0]["id"]}, ok=None)
ids["chat"], ids["branch"] = cid, (branch or {}).get("id")
# a chat that is archived before it is deleted, and one deleted while its answer is still being written
arch = new_chat("Archive me " + mark("archtext"))
call(f"/api/chats/{arch}/meta", {"archived": True})
busy = call("/api/chats", {"text": "Delete me while you answer " + mark("busytext"), "node": "auto"})["id"]
ids["arch"], ids["busy"] = arch, busy

# memory
mem = call("/api/memory", {"text": "I keep bees called " + mark("memtext")})
call("/api/memory/" + mem["id"], {"text": "I keep bees called " + mark("memedit")})
ids["mem"] = mem["id"]

# a knowledge base (Artifacts): name, description, a file, a search
st = call("/api/stash", {"name": "Notes " + mark("stashname"), "description": "About " + mark("stashdesc")})
ids["stash"] = st["id"]
for place in ("stashdoc", "stashdoc2"):
    call(f"/api/stash/{st['id']}/resources?name=" + mark(place + "name") + ".txt", raw=("The harbour light is called " + mark(place) + ". " * 3).encode() * 4, ctype="text/plain")
wait("the knowledge base to be read", lambda: (lambda r: len(r) == 2 and all(x.get("status") in ("ready", "error", "failed") for x in r))(call("/api/stash/" + st["id"]).get("resources") or []), 120, 1)
call(f"/api/stash/{st['id']}/search", {"q": mark("stashquery") + " harbour light", "k": 3}, ok=None)
say(cid, "What is the harbour light called? " + mark("chatstash"), stashes=[st["id"]])

# skills: a new one, then a second version
skill_name = "gone-" + TAG
skill = "---\nname: %s\ndescription: Use when asked about %s\n---\nSay %s.\n"
sk = call("/api/skills/upload", raw=(skill % (skill_name, mark("skilldesc"), mark("skillbody"))).encode(), ctype="text/markdown", ok=None)
skills = [s for s in call("/api/skills")["skills"] if s["name"] == skill_name]
assert skills, f"the skill was not saved: {sk}"
ids["skill"] = skills[0]["id"]
call("/api/skills/upload?replace=" + ids["skill"], raw=(skill % (skill_name, mark("skilldesc2"), mark("skillbody2"))).encode(), ctype="text/markdown", ok=None)

# secrets an admin types: an SSH server, an HTTP API, a connector, a notification token, cloud keys
ids["ssh"] = call("/api/ssh-servers", {"name": mark("sshname"), "host": "127.0.0.1", "port": 9, "user": mark("sshuser"), "auth": "password", "password": mark("sshpw")})["id"]
ids["api"] = call("/api/http-apis", {"name": mark("apiname"), "kind": "gitea", "url": "https://127.0.0.1:9/" + mark("apiurl"), "token": mark("apitoken")})["id"]
ids["conn"] = call("/api/connectors", {"name": mark("connname"), "url": "https://127.0.0.1:9/" + mark("connurl"), "header_name": "Authorization", "header_value": "Bearer " + mark("connheader")})["id"]
call("/api/settings", {"instance_name": mark("instance")[:24], "notify": {"ntfy_url": "https://127.0.0.1:9/" + mark("ntfytopic"), "ntfy_token": mark("ntfytoken")}}, ok=None)
call("/api/settings", {"hf_token": "hf_" + mark("hftoken")}, ok=None)
tok = call("/api/apitokens", {"name": mark("tokenname"), "scope": ""})
ids["token"], token_secret = tok["id"], tok["token"]

# groups and saved tasks
ids["group"] = call("/api/groups", {"name": mark("group")[:40], "color": "blue"})["id"]
call("/api/groups/" + ids["group"], {"name": mark("group2")[:40], "color": "red"})
ids["tpl"] = call("/api/templates", {"name": "Saved " + mark("tplname"), "request": {"prompt": "Build " + mark("tplprompt"), "planner": "claude", "cap_usd": 1}})["id"]
call("/api/templates/" + ids["tpl"], {"name": "Saved " + mark("tplname2")})

# a project: name, instructions, a git token, uploads, a file, its own knowledge base, its conversation, a task in it
pid = call("/api/projects", {"name": "Project " + mark("projname"), "instructions": "House rule " + mark("projinstr"), "git_token": mark("gittoken")})["id"]
ids["proj"] = pid
call("/api/projects/" + pid, {"name": "Project " + mark("projname2"), "instructions": "House rule " + mark("projinstr2")})
body, ct = multipart([("dir", mark("projdir"))], [("files", mark("projfilename") + ".txt", ("upload " + mark("projfile")).encode())])
call(f"/api/projects/{pid}/artifacts", raw=body, ctype=ct)
call(f"/api/projects/{pid}/file", {"path": "notes/" + mark("projrepofile") + ".md", "content": "repo " + mark("projrepo")}, ok=None)
pst = call(f"/api/projects/{pid}/stash", {}, ok=None) or {}
if pst.get("id"):
    call(f"/api/stash/{pst['id']}/resources?name=" + mark("projstashname") + ".txt", raw=("The mill is called " + mark("projstash") + ". ").encode() * 6, ctype="text/plain")
pchat = new_chat("Project question " + mark("projchat"), project_id=pid)
ids["pchat"] = pchat
# a second project, deleted with "Keep in archive": its uploads are what the person asked to keep, nothing else is
apid = call("/api/projects", {"name": "Old " + mark("aprojname"), "instructions": "House rule " + mark("aprojinstr")})["id"]
ids["aproj"] = apid
body, ct = multipart([], [("files", mark("aprojfilename") + ".txt", ("upload " + mark("aprojfile")).encode())])
call(f"/api/projects/{apid}/artifacts", raw=body, ctype=ct)
call(f"/api/projects/{apid}/file", {"path": mark("aprojrepofile") + ".md", "content": "repo " + mark("aprojrepo")}, ok=None)
new_chat("Project question " + mark("aprojchat"), project_id=apid)


def task_state(tid, op=None):
    return call("/api/tasks/" + tid, op=op)


def new_task(prompt, files=(), op=None, **more):
    payload = {"prompt": prompt, "planner": "claude", "cap_usd": 2, **more}
    if files:
        body, ct = multipart([("payload", json.dumps(payload))], [("files", n, d) for n, d in files])
        tid = call("/api/tasks", raw=body, ctype=ct, op=op)["id"]
    else:
        tid = call("/api/tasks", payload, op=op)["id"]
    return tid


def run_task(tid, op=None, until=("done", "failed")):
    t = wait("the plan", lambda: (lambda t: t if t["status"] in ("awaiting_approval", "awaiting_answers", "done", "failed", "running", "testing", "fixing") else None)(task_state(tid, op)), 120, 1)
    if t["status"] == "awaiting_answers":
        call(f"/api/tasks/{tid}/answers", {"answers": {}}, op=op, ok=None)
        t = wait("the plan", lambda: (lambda t: t if t["status"] != "awaiting_answers" else None)(task_state(tid, op)), 120, 1)
    if t["status"] == "awaiting_approval":
        call(f"/api/tasks/{tid}/approve", {}, op=op)
    return wait("the task to end", lambda: (lambda t: t if t["status"] in until else None)(task_state(tid, op)), 300, 1)


# tasks: one alone (finished, then deleted), one in the project, one cancelled while it runs, one from the saved task
tid = new_task("Build a word counter for " + mark("tasktext"), files=[(mark("taskfilename") + ".txt", ("attached " + mark("taskfile")).encode())],
               images=[{"name": mark("taskimgname") + ".png", "data": b64(png(mark("taskimg")))}])
ids["task"] = tid
t = run_task(tid)
print(f"task alone: {t['status']}")
call(f"/api/tasks/{tid}/meta", {"title": "Title " + mark("tasktitle")})
call(f"/api/tasks/{tid}/messages", {"text": "Also add " + mark("taskmsg")}, ok=None)
wait("the follow-up round", lambda: (lambda t: t if t["status"] in ("done", "failed", "awaiting_approval") else None)(task_state(tid)), 300, 1)
if task_state(tid)["status"] == "awaiting_approval":
    call(f"/api/tasks/{tid}/approve", {})
    wait("the follow-up round", lambda: (lambda t: t if t["status"] in ("done", "failed") else None)(task_state(tid)), 300, 1)
share = call(f"/api/tasks/{tid}/shares", {"expires_days": 1}, ok=None)
ptid = new_task("Build a word counter for " + mark("ptasktext"), project=pid)
ids["ptask"] = ptid
print(f"task in the project: {run_task(ptid)['status']}")
pshare = call(f"/api/tasks/{ptid}/shares", {"expires_days": 1}, ok=None)
ctid = new_task("Build a word counter for " + mark("canceltext"), files=[(mark("cancelfilename") + ".txt", ("attached " + mark("cancelfile")).encode())])
ids["ctask"] = ctid
wait("the plan", lambda: task_state(ctid)["status"] in ("awaiting_approval", "running"), 120, 1)
if task_state(ctid)["status"] == "awaiting_approval":
    call(f"/api/tasks/{ctid}/approve", {})
wait("the task to start", lambda: task_state(ctid)["status"] in ("running", "testing", "fixing", "done", "failed"), 60, 0.2)
call(f"/api/tasks/{ctid}/cancel", {}, ok=None)
wait("the cancel", lambda: task_state(ctid)["status"] in ("cancelled", "done", "failed"), 60, 1)
print(f"task cancelled while running: {task_state(ctid)['status']}")
ran = call(f"/api/templates/{ids['tpl']}/run", {}, ok=None) or {}
ids["tpltask"] = ran.get("id") or ran.get("task") or ""
if ids["tpltask"]:
    run_task(ids["tpltask"])

# speech: the clip itself carries the marker
sp = call("/api/speech/transcribe", {"audio": b64(wav(mark("speech")))}, ok=None)

# a 3D model
ids["cad"] = ""
if shutil.which("openscad"):
    made_cad = call("/api/cad", {"prompt": "A phone stand, 70 mm wide base, called " + mark("cadprompt")}, ok=None) or {}
    ids["cad"] = (made_cad.get("model") or {}).get("id", "") or made_cad.get("id", "")
    if ids["cad"]:
        def cad_done():
            got = call("/api/cad/" + ids["cad"], ok=None) or {}
            got = got.get("model") or got
            return got.get("status") in ("done", "failed", "stopped")

        wait("the 3D model", cad_done, 180, 1)
        asked = call(f"/api/cad/{ids['cad']}/ask", {"text": "Make it wider, " + mark("cadask")}, ok=None)
        if asked is None or asked.get("error"):
            print(f"3D model: the change was not taken ({asked})")
        time.sleep(1)
        wait("the 3D model change", cad_done, 180, 1)
    else:
        print(f"3D model: not made ({made_cad})")
else:
    print("3D model: skipped, no openscad on PATH")

# a second person: their name, their instructions, their chat, memory, project and task; then the account goes
u = call("/api/users", {"name": mark("username"), "role": "user"})
uid = u["user"]["id"]
ids["user"] = uid
person = opener()
call("/api/invite/" + u["invite"].rsplit("/", 1)[1], {"password": mark("userpw") + "-Aa1!"}, op=person)
call("/api/users/" + uid, {"name": mark("username2"), "paid": True})  # the rig's planner is the stub Claude
call("/api/me/prefs", {"chat_instructions": "Call me " + mark("userchatinstr"), "task_instructions": "Sign with " + mark("usertaskinstr")}, op=person)
ids["uchat"] = new_chat("My own question " + mark("userchat"), op=person)
call("/api/memory", {"text": "My dog is " + mark("usermem")}, op=person)
upid = call("/api/projects", {"name": "Mine " + mark("userproj")}, op=person)["id"]
utid = new_task("Build a word counter for " + mark("usertask"), op=person)
run_task(utid, op=person)
ust = call("/api/stash", {"name": "Mine " + mark("userstash")}, op=person)
call("/api/groups", {"name": mark("usergroup")[:40], "color": "blue"}, op=person)
call("/api/templates", {"name": "Mine " + mark("usertpl"), "request": {"prompt": "Build " + mark("usertplprompt"), "planner": "claude", "cap_usd": 1}}, op=person, ok=None)
call("/api/apitokens", {"name": mark("usertoken"), "scope": ""}, op=person, ok=None)

# ---------------------------------------------------------------- 2. it is all there (so the search below can see it)

time.sleep(3)  # background saves
disk = scan_disk()
seen = {}
for where, got in disk.items():
    for place in got:
        seen.setdefault(place, where)
api_seen = set()
for got in scan_api().values():
    api_seen |= set(got)
never = sorted(p for p in made if p not in seen and p not in api_seen and p not in SECRETS)
print(f"{len(made)} markers put in, {len(seen)} of them readable on disk before deleting")
# A place this script believes it filled but that left no trace anywhere tests nothing: say so, loudly.
# never stored, stored only for a moment, or replaced by an edit before this look
EXPECT_NOWHERE = {"speech", "stashquery", "busytext", "canceltext", "cancelfile", "cancelfilename", "chatinstr", "group", "memtext", "projinstr", "projname", "tplname",
                  "username", "chatimgname", "taskimgname", "skilldesc"}
for p in never:
    if p not in EXPECT_NOWHERE:
        print(f"  note: {p} was never seen on disk or in the app (is that place still filled the same way?)")
for s in SECRETS:
    if s in seen:
        problems.append(f"secret {s} is readable in {os.path.relpath(seen[s], E)}")
        print(f"  SECRET READABLE {s} in {seen[s]}")
# the node holds nothing of all that work now, apart from encrypted chat caches
node_hits = {w: g for w, g in disk.items() if w.startswith(E + "node/") or w.startswith(E + "node.log") or not w.startswith(E)}
report("node after the chats and tasks, before anything is deleted", node_hits, made)

# ---------------------------------------------------------------- 3. nodes after a command ends in each way

def node_job(place, command, timeout_s=60, then=None):
    j = call(f"/api/nodes/{NODE}/jobs", {"command": command, "input_name": mark(place + "name") + ".txt", "input_text": "input " + mark(place + "input"), "collect": "out.txt", "timeout_s": timeout_s})
    jid = j.get("id") or j.get("job_id")
    OWN_JOBS.add(jid)
    if then:
        then(jid)
    else:
        wait(place + " to end", lambda: call("/api/jobs/" + jid).get("status") not in ("queued", "running", "dispatched", ""), 90)
    return jid


def inside(place):  # writes a marker into the workspace, the temp folder and the home folder a command gets
    m = mark(place + "written")
    return f"echo {m} > out.txt; echo {m} > made-{m}.txt; echo {m} > \"${{TMPDIR:-/tmp}}/tmp-{m}.txt\"; echo {m} > \"$HOME/home-{m}.txt\" 2>/dev/null; echo {m}; "


def job_files(place):
    return {w: g for w, g in scan_disk().items() if any(p.startswith(place) for p in g) and (w.startswith(E + "node") or not w.startswith(E))}


def cancel_when_running(jid):
    wait("the command to start", lambda: call("/api/jobs/" + jid).get("status") == "running", 30, 0.2)
    time.sleep(1.5)
    call(f"/api/jobs/{jid}/cancel", {}, ok=None)
    wait("the cancel", lambda: call("/api/jobs/" + jid).get("status") not in ("queued", "running"), 60)


def kill_node_when_running(jid):
    wait("the command to start", lambda: call("/api/jobs/" + jid).get("status") == "running", 30, 0.2)
    time.sleep(1.5)
    assert job_files("jobcrash"), "the crash test must catch the node with the command's files on disk"
    for p in pids("node"):
        os.kill(p, signal.SIGKILL)
    for p in subprocess.run(["pgrep", "-x", "llama-server"], capture_output=True, text=True).stdout.split():  # the model server it started, as in chaos.py
        try:
            if E.encode() in open(f"/proc/{p}/cmdline", "rb").read():
                os.kill(int(p), signal.SIGKILL)
        except OSError:
            pass
    time.sleep(2)
    start("node")
    wait("the node to come back", node_online, 90, 1)
    time.sleep(3)  # the sweep of old work runs as the node starts


jobs = {"jobdone": node_job("jobdone", inside("jobdone") + "exit 0"), "jobfail": node_job("jobfail", inside("jobfail") + "exit 3"),
        "jobtimeout": node_job("jobtimeout", inside("jobtimeout") + "sleep 300", timeout_s=3),
        "jobcancel": node_job("jobcancel", inside("jobcancel") + "sleep 300", then=cancel_when_running)}
time.sleep(2)
for place in jobs:
    hits = job_files(place)
    # what a finished command wrote to out.txt was asked for: the controller holds it until it is fetched or the node sweeps it
    report(f"node after a command that {dict(jobdone='finished', jobfail='failed', jobtimeout='ran out of time', jobcancel='was cancelled')[place]}", hits, made)
jobs["jobcrash"] = node_job("jobcrash", inside("jobcrash") + "sleep 300", then=kill_node_when_running)
report("node after it was killed in the middle of a command and started again", job_files("jobcrash"), made)

# ---------------------------------------------------------------- 4. delete it all, each way the app offers

call("/api/chats/" + ids["busy"], method="DELETE", ok=None)
call(f"/api/storage/chats/clear-runs", {"id": cid}, ok=None)
for k in ("chat", "branch", "arch"):
    if ids.get(k):
        call("/api/chats/" + ids[k], method="DELETE")
call("/api/memory/" + ids["mem"], method="DELETE")
res = call("/api/stash/" + ids["stash"]).get("resources") or []
first = [r for r in res if "stashdocname" in r.get("name", "") and "stashdoc2name" not in r.get("name", "")]
if first:
    call(f"/api/stash/{ids['stash']}/resources/{first[0]['id']}", method="DELETE")  # one file alone first, the rest with the knowledge base
call("/api/stash/" + ids["stash"], method="DELETE")
call("/api/skills/" + ids["skill"], method="DELETE")
call("/api/ssh-servers/" + ids["ssh"], method="DELETE")
call("/api/http-apis/" + ids["api"], method="DELETE")
call("/api/connectors/" + ids["conn"], method="DELETE")
call("/api/apitokens/" + ids["token"], method="DELETE")
call("/api/groups/" + ids["group"], method="DELETE")
call("/api/tasks/" + ids["task"], method="DELETE")
call("/api/tasks/" + ids["ctask"], method="DELETE")
if ids["tpltask"]:
    call("/api/tasks/" + ids["tpltask"], method="DELETE")
call("/api/templates/" + ids["tpl"], method="DELETE")
call("/api/projects/" + ids["proj"], method="DELETE")  # with its conversation, its task, its files and its knowledge base
call("/api/projects/" + ids["aproj"] + "?artifacts=archive", method="DELETE")
if ids["cad"]:
    call("/api/cad/" + ids["cad"], method="DELETE")
call("/api/settings", {"instance_name": before.get("instance_name") or "", "notify": {"ntfy_url": "", "ntfy_token": ""}}, ok=None)
call("/api/settings", {"hf_token": ""}, ok=None)
call("/api/users/" + ids["user"], {"disabled": True})
owned = call(f"/api/users/{ids['user']}/data")
assert owned["chats"] >= 1 and owned["tasks"] >= 1 and owned["projects"] == 1 and owned["memories"] == 1 and owned["saved_tasks"] == 1, owned
call("/api/users/" + ids["user"], method="DELETE")  # the account and all it owns
assert call("/api/me", op=person, ok=None).get("name") is None, "a deleted account is signed out"

time.sleep(4)
gone_now = {p for p in made if not p.startswith("job")}  # a command's output stays in the controller's memory until a restart: there is nothing to delete it with
report("controller and node files after deleting", scan_disk(), gone_now)
report("what the app serves after deleting", scan_api(), gone_now)
for label, s in (("task", share), ("project task", pshare)):
    assert (s or {}).get("path"), f"no share link was made for the {label}: {s}"
    got = call(s["path"], ok=None)
    if places_in(got if isinstance(got, bytes) else json.dumps(got).encode()):
        problems.append(f"the share link of the deleted {label} still shows it")

# ---------------------------------------------------------------- 5. and it stays gone over a restart
restart_controller()
time.sleep(3)
report("controller and node files after a restart", scan_disk(), gone_now)
report("what the app serves after a restart", scan_api(), gone_now)

call(f"/api/nodes/{NODE}/settings", {"exec_enabled": bool(node_before.get("exec_enabled"))})
call("/api/settings", {"keep_calls": before.get("keep_calls") or 0})
if problems:
    print(f"\ngone: {len(problems)} problem(s)")
    for p in problems:
        print("  " + p)
    sys.exit(1)
print("gone ok")
