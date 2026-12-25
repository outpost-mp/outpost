#!/usr/bin/env python3
# Move drill: a controller with accounts, a chat, a project, three nodes and a memory pool is moved in every way a
# self-hoster would try, and its certificate is replaced and left to expire, with nodes online and offline.
#
#   go build -tags e2e -o /tmp/outpost ./cmd/outpost
#   python3 testing/move_drill.py /tmp/outpost                 every case, about 6 minutes
#   python3 testing/move_drill.py /tmp/outpost --only address  the cases whose name contains this
#   python3 testing/move_drill.py /tmp/outpost --other /tmp/outpost-arm64 --runner qemu-aarch64-static
#                                                              also: the copied folder under a controller built for
#                                                              another processor (GOARCH=arm64 go build -tags e2e ...)
#
# It fills one cluster through the API, makes a backup, stops everything and keeps the folders. Every case starts from
# a copy of them:
#   restore   the backup restored into a fresh folder, same address: everything is back, nodes return by themselves
#   copy      the data folder copied, same address; a second controller on the folder in use is refused
#   address   the controller on another address and port: the owner is told; one node follows with
#             `outpost repin --controller`, one with the Add node command again, and both stay the nodes they were;
#             a wrong address and a controller with another certificate are refused
#   machine   the data on another machine (where.json edited): the owner is told to stop the old controller
#   older     a backup that is older than what the nodes have lived through: a node added since is named, not wiped,
#             and joins again; the owner is told that nodes knew a newer copy
#   return    the old controller started again beside the moved one: no node goes back to it by itself, and a node
#             pointed back at it makes it say that it is the older copy
#   cert      a new certificate with one node online and one offline, a restart in between; then a backup from before
#             the swap is restored and the nodes are let back in by putting the same certificate in again
#   expiry    a certificate that ends while the cluster runs: nodes stay and come back, a new node joins, the owner
#             is told
#   codes     join codes do not outlive a restart, and say so; a code of another controller makes a new node there
#
# Addresses are 127.0.0.1 to 127.0.0.3 on this machine; nothing leaves it. Linux, about 40 MB of disk per case.
import argparse, hashlib, http.client, json, os, shutil, signal, ssl, subprocess, sys, tarfile, tempfile, time

HERE = os.path.dirname(os.path.abspath(__file__))
E2E = HERE + "/e2e"
PW, PASS = "move-drill-password", "move drill passphrase"
CTX = ssl.create_default_context(); CTX.check_hostname = False; CTX.verify_mode = ssl.CERT_NONE
RPC_STUB = """#!/usr/bin/env python3
import socket, sys
s = socket.create_server(("127.0.0.1", int(sys.argv[sys.argv.index("-p") + 1])))
while True:
    c = s.accept()[0]
    c.settimeout(5)
    try: c.sendall(c.recv(256, socket.MSG_WAITALL))
    except OSError: pass
    c.close()
"""

ap = argparse.ArgumentParser()
ap.add_argument("binary"); ap.add_argument("--port", type=int, default=19300)
ap.add_argument("--only", default=""); ap.add_argument("--keep", action="store_true")
ap.add_argument("--other", help="a controller binary for another processor type"); ap.add_argument("--runner", default="", help="what runs it, e.g. qemu-aarch64-static")
A = ap.parse_args()
A.binary = os.path.abspath(A.binary)
WORK = tempfile.mkdtemp(prefix="outpost-move-")
P = A.port
OLD, NEW, OTHER = ("127.0.0.1", P), ("127.0.0.2", P + 10), ("127.0.0.3", P + 20)
ENV = {**os.environ, "OUTPOST_ANTHROPIC_URL": "http://127.0.0.1:1", "OUTPOST_GITHUB_API": "http://127.0.0.1:1", "OUTPOST_NO_PYLIBS": "1", "OUTPOST_TEST_HF": "http://127.0.0.1:1"}
NODES = ("main", "helper", "spare")


class Fail(Exception):
    pass


def check(ok, msg):
    if not ok: raise Fail(msg)


def sha(b):
    return hashlib.sha256(b).hexdigest()


def url(at):
    return f"https://{at[0]}:{at[1]}"


class Client:
    def __init__(self, at, cookie="", token=""):
        self.at, self.cookie, self.token = at, cookie, token

    def raw(self, method, path, body=None, headers=None):
        data = json.dumps(body).encode() if isinstance(body, (dict, list)) else body
        h = {"Content-Type": "application/json", **(headers or {})}
        if self.cookie: h["Cookie"] = self.cookie
        if self.token: h["Authorization"] = "Bearer " + self.token
        c = http.client.HTTPSConnection(self.at[0], self.at[1], context=CTX, timeout=30)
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
            raise AssertionError(f"{method} {path}: {code} {b[:300]!r}")
        try:
            return json.loads(b or b"{}")
        except ValueError:
            return b

    def get(self, path):
        return self.ok("GET", path)

    def nodes(self):
        return {n["id"]: n for n in self.get("/api/state")["nodes"]}

    def online(self):
        return sorted(i for i, n in self.nodes().items() if n.get("online"))

    def notices(self):
        return self.get("/api/state").get("notices") or []


def until(what, fn, secs=60):
    end, last = time.time() + secs, None
    while time.time() < end:
        try:
            v = fn()
            if v: return v
        except (OSError, http.client.HTTPException, AssertionError, KeyError, IndexError, ValueError) as e:
            last = e
        time.sleep(0.1)
    raise Fail(f"timed out waiting for {what}" + (f" (last: {last})" if last else ""))


def never(what, fn, secs):
    end = time.time() + secs
    while time.time() < end:
        check(not fn(), what)
        time.sleep(0.3)


RUNNING = []


class Proc:
    def __init__(self, cmd, logpath, env=None):
        self.logpath, self.cmd = logpath, cmd
        with open(logpath, "ab") as log:
            self.p = subprocess.Popen(cmd, stdout=log, stderr=log, env=env or ENV, cwd=WORK, start_new_session=True)
        RUNNING.append(self)

    def stop(self, sig=signal.SIGTERM):
        if self.p.poll() is None:
            try: os.killpg(self.p.pid, sig)
            except ProcessLookupError: pass
            try: self.p.wait(20)
            except subprocess.TimeoutExpired:
                os.killpg(self.p.pid, signal.SIGKILL); self.p.wait()

    def text(self):
        return open(self.logpath, errors="replace").read()


def stop_all():
    for p in RUNNING[::-1]: p.stop()
    RUNNING.clear()


def controller(data, at, advertise=None, binary=None, wait=True):
    try: os.remove(data + "/starts.json")  # a third start within five minutes is safe mode
    except FileNotFoundError: pass
    cmd = [binary or A.binary, "controller", "--listen", f"{at[0]}:{at[1]}", "--advertise", advertise or url(at), "--data", data]
    if binary and A.runner: cmd = [A.runner] + cmd
    p = Proc(cmd, data + ".log")
    p.at = at
    if wait:
        def up():
            check(p.p.poll() is None, "the controller ended: " + p.text()[-1500:])
            return Client(at).raw("GET", "/healthz")[0] == 200
        until("the controller", up, 90 if binary else 30)
    return p


def node(case, name, join=None):
    data = f"{case}/{name}"
    cmd = [A.binary, "node", "--data", data] + (["--join", join] if join else [])
    return Proc(cmd, data + ".log", {**ENV, "OUTPOST_PEER_PORT": str(P + 31 + NODES.index(name) if name in NODES else P + 39)})


def outpost(*args, env=None):
    r = subprocess.run([A.binary, *args], capture_output=True, text=True, env={**ENV, **(env or {})}, cwd=WORK)
    return r.returncode, r.stdout + r.stderr


def node_cfg(case, name):
    return json.load(open(f"{case}/{name}/node.json"))


# ---- the cluster that moves ----
MP = {"Content-Type": "multipart/form-data; boundary=XX"}


def multipart(files):
    out = b""
    for n, b in files:
        out += f'--XX\r\nContent-Disposition: form-data; name="files"; filename="{n}"\r\n\r\n'.encode() + b + b"\r\n"
    return out + b"--XX--\r\n"


def seed():
    good = WORK + "/good"
    os.makedirs(good)
    data = good + "/ctl"
    shutil.copytree(E2E + "/fixtures/ctl-seed", data)
    rt, arc = data + "/runtime/linux-x64-cpu", "llama-b99999-bin-ubuntu-x64.tar.gz"
    pack = WORK + "/pack"; os.makedirs(pack)
    shutil.copy(E2E + "/fake_llama_server.py", pack + "/llama-server")
    with open(pack + "/ggml-rpc-server", "w") as f: f.write(RPC_STUB)
    for f in os.listdir(pack): os.chmod(f"{pack}/{f}", 0o755)
    with tarfile.open(f"{rt}/{arc}", "w:gz") as t: t.add(pack, "llama-fake")
    m = json.load(open(rt + "/runtime.json")); b = open(f"{rt}/{arc}", "rb").read()
    m["sha256"], m["bytes"] = sha(b), len(b); json.dump(m, open(rt + "/runtime.json", "w"))

    # For two hours after its first start a controller concludes nothing from which of its starts a node names
    # (where.json began without the starts before it). The drill's cluster is older than that.
    controller(data, OLD)
    stop_all()
    w = json.load(open(data + "/where.json"))
    w["blind_until"] = "2026-01-01T00:00:00Z"
    json.dump(w, open(data + "/where.json", "w"))
    controller(data, OLD)
    c = Client(OLD)
    c.ok("POST", "/api/setup", {"password": PW})
    c.ok("POST", "/api/settings", {"setup_wizard_done": True, "github_updates": False, "pooling_enabled": True})
    ids = {}
    for name in NODES:
        node(good, name, c.ok("POST", "/api/tokens", {})["token"])
        ids[name] = until("node " + name, lambda: [i for i in c.online() if i not in ids.values()])[0]
        c.ok("POST", f"/api/nodes/{ids[name]}/settings", {"name": name, "exec_enabled": name == "main"})
    c.ok("POST", f"/api/nodes/{ids['main']}/load", {"name": "tiny-test", "ctx": 4096, "gpu_layers": "all", "pool": [ids["helper"]]})
    until("the pool", lambda: pool_up(c, ids), 60)
    inv = c.ok("POST", "/api/users", {"name": "eve"})["invite"].split("/")[-1]
    Client(OLD).ok("POST", "/api/invite/" + inv, {"password": "pw of eve 1"})
    token = c.ok("POST", "/api/apitokens", {"name": "drill"})["token"]
    c.ok("POST", "/api/memory", {"text": "Likes moving house"})
    pid = c.ok("POST", "/api/projects", {"name": "project that moves"})["id"]
    c.ok("POST", f"/api/projects/{pid}/artifacts", multipart([("notes.txt", b"an artifact")]), MP)
    chat = c.ok("POST", "/api/chats", {"text": "hello before the move"})["id"]
    until("the answer", lambda: answered(c, chat, 2))
    time.sleep(2.5)  # saves that wait a moment
    with open(good + "/backup.opb", "wb") as f: f.write(c.ok("POST", "/api/backup", {"passphrase": PASS}))
    keep = {"cookie": c.cookie, "token": token, "ids": ids, "chat": chat, "project": pid, "fp": c.get("/api/tls")["fingerprint"]}
    keep["view"] = view(c, keep)
    stop_all()
    for f in os.listdir(good):
        if f.endswith(".log"): os.remove(f"{good}/{f}")
    return keep


def pool_up(c, ids):
    n = c.nodes()
    return (n[ids["helper"]].get("heartbeat") or {}).get("rpc_endpoint") and (n[ids["main"]].get("heartbeat") or {}).get("inference_ready")


def answered(c, chat, count):
    d = c.get("/api/chats/" + chat)
    return len(d["messages"]) >= count and not d.get("busy")


def view(c, keep):
    """What a person would miss after a move."""
    out = {"session": c.raw("GET", "/api/me")[0] == 200}
    out["eve signs in"] = Client(c.at).raw("POST", "/api/login", {"name": "eve", "password": "pw of eve 1"})[0] == 200
    out["token"] = Client(c.at, token=keep["token"]).raw("GET", "/api/state")[0] == 200
    out["pooling"] = c.get("/api/settings").get("pooling_enabled")
    out["nodes"] = {i: [n["name"], n.get("exec_enabled"), n.get("pool") or [], (n.get("load_prefs") or {}).get("name")] for i, n in c.nodes().items()}
    out["memory"] = sorted(m["text"] for m in c.get("/api/memory")["memories"] or [])
    out["projects"] = {p["id"]: [p["name"], c.raw("GET", f"/api/projects/{p['id']}/artifacts")[1].count(b"notes.txt")] for p in c.get("/api/projects")}
    d = c.get("/api/chats/" + keep["chat"])
    out["chat"] = [m.get("text") for m in d["messages"]][:2]
    out["fingerprint"] = c.get("/api/tls")["fingerprint"]
    return out


def same(c, keep, but=()):
    now, was = view(c, keep), keep["view"]
    for k in was:
        if k not in but:
            check(now[k] == was[k], f"{k} is not what it was: {json.dumps(was[k])[:300]} -> {json.dumps(now[k])[:300]}")


def works(c, keep, pool=True):
    """The cluster does its work: every node is back as itself, the pool is formed, a chat is answered."""
    until("the three nodes", lambda: c.online() == sorted(keep["ids"].values()), 60)
    if pool: until("the pool to form again", lambda: pool_up(c, keep["ids"]), 90)
    n = len(c.get("/api/chats/" + keep["chat"])["messages"])
    until("the chat to take a message", lambda: c.raw("POST", f"/api/chats/{keep['chat']}/messages", {"text": "hello after the move"})[0] == 200, 60)
    until("an answer after the move", lambda: answered(c, keep["chat"], n + 2), 90)


def fresh(name, nodes=NODES):
    """A copy of the kept folders for one case."""
    case = f"{WORK}/{name}"
    os.makedirs(case)
    for d in ("ctl",) + tuple(nodes):
        subprocess.run(["cp", "-a", f"{WORK}/good/{d}", f"{case}/{d}"], check=True)
    return case


def restore(case, dest, expect=0):
    code, out = outpost("install", "controller", "--restore", WORK + "/good/backup.opb", "--data", dest, "--no-service", env={"OUTPOST_BACKUP_PASSPHRASE": PASS})
    check(code == expect, f"restore ended with {code}: {out}")
    return out


# ---- the cases ----
def case_restore(keep):
    case = fresh("restore")
    shutil.rmtree(case + "/ctl")
    out = restore(case, case + "/ctl")
    check(url(OLD) in out and "--listen" in out, "the restore does not say which address the old controller had: " + out)
    for n in NODES: node(case, n)
    controller(case + "/ctl", OLD)
    c = Client(OLD, keep["cookie"])
    same(c, keep)
    # The model files are not in a backup, and the nodes still hold them: the pooled model loads from what the node has.
    works(c, keep)
    check(c.notices() == [], f"a restore on the same machine and address needs no notice: {c.notices()}")


def case_copy(keep):
    case = fresh("copy")
    for n in NODES: node(case, n)
    ctl = controller(case + "/ctl", OLD)
    c = Client(OLD, keep["cookie"])
    same(c, keep)
    works(c, keep)
    check(c.notices() == [], f"a copy on the same machine and address needs no notice: {c.notices()}")
    # The same folder started a second time, on another port, while the first runs.
    second = controller(case + "/ctl", NEW, wait=False)
    try: second.p.wait(40)
    except subprocess.TimeoutExpired: raise Fail("a second controller started on a data folder that is in use")
    check("already" in second.text() or "in use" in second.text() or "another" in second.text(), "the second controller does not say why it ended: " + second.text()[-400:])
    check(ctl.p.poll() is None and c.online() == sorted(keep["ids"].values()), "the first controller suffered from the second")
    if A.other:
        stop_all()
        for n in NODES: node(case, n)
        controller(case + "/ctl", OLD, binary=A.other)
        same(c, keep)
        works(c, keep, pool=False)
        check(any("another machine" in x for x in c.notices()), f"a controller built for another processor says nothing about the move: {c.notices()}")


def case_address(keep):
    case = fresh("address")
    procs = {n: node(case, n) for n in NODES}
    controller(case + "/ctl", NEW)
    c = Client(NEW, keep["cookie"])
    same(c, keep)
    note = [x for x in c.notices() if url(OLD) in x and url(NEW) in x and "repin --controller" in x]
    check(note, f"no notice about the changed address: {c.notices()}")
    never("a node reached a controller at an address nobody gave it", lambda: c.online(), 4)
    check("Nothing answers" in procs["main"].text(), "the node's log does not say that nothing answers at the old address")

    # A wrong address, and a controller that is not this node's: refused, and nothing changes.
    before = node_cfg(case, "spare")
    code, out = outpost("repin", "--controller", f"https://127.0.0.1:{P + 9}", "--data", case + "/spare")
    check(code != 0 and "nothing was changed" in out, f"repin to an address where nothing answers: {code} {out}")
    os.makedirs(case + "/stranger")
    controller(case + "/stranger", OTHER)
    code, out = outpost("repin", "--controller", url(OTHER), "--data", case + "/spare")
    check(code != 0 and "another certificate" in out and "nothing was changed" in out, f"repin to a controller with another certificate: {code} {out}")
    check(node_cfg(case, "spare") == before, "a refused repin changed node.json")

    # One node follows with repin while it runs, one with the Add node command again, one after a restart.
    code, out = outpost("repin", "--controller", url(NEW) + "/", "--data", case + "/main")
    check(code == 0, f"repin --controller: {out}")
    until("the running node to follow its new address", lambda: keep["ids"]["main"] in c.online(), 40)
    procs["helper"].stop()
    node(case, "helper", c.ok("POST", "/api/tokens", {})["token"])
    until("the node that joined again", lambda: keep["ids"]["helper"] in c.online(), 40)
    procs["spare"].stop()
    code, out = outpost("repin", "--controller", f"{NEW[0]}:{NEW[1]}", "--data", case + "/spare")
    check(code == 0, f"repin --controller without https://: {out}")
    node(case, "spare")
    works(c, keep)
    check(len(c.nodes()) == 3, f"joining again made a new node: {[n['name'] for n in c.nodes().values()]}")
    same(c, keep)
    check(node_cfg(case, "helper")["node_key"] == json.load(open(WORK + "/good/helper/node.json"))["node_key"], "the node that joined again has another key")

    # The notice is still there after a restart, and gone once dismissed.
    stop_ctl()
    controller(case + "/ctl", NEW)
    c.ok("POST", "/api/login", {"password": PW})
    check([x for x in c.notices() if url(OLD) in x], f"the notice about the address did not outlive a restart: {c.notices()}")
    c.ok("POST", "/api/recovered/dismiss", {})
    check(c.notices() == [], "the notice stayed after Dismiss")
    plain = Client(NEW); plain.ok("POST", "/api/login", {"name": "eve", "password": "pw of eve 1"})
    check("notices" not in plain.get("/api/state"), "a plain user is sent the notices")


def stop_ctl():
    for p in [p for p in RUNNING if "controller" in p.cmd]:
        p.stop(); RUNNING.remove(p)


def case_machine(keep):
    case = fresh("machine", nodes=())
    w = json.load(open(case + "/ctl/where.json"))
    w["host"], w["machine"] = "old-box", "0000000000000000"
    json.dump(w, open(case + "/ctl/where.json", "w"))
    controller(case + "/ctl", OLD)
    c = Client(OLD, keep["cookie"])
    notes = c.notices()
    check(any("old-box" in x and "uninstall controller" in x for x in notes), f"nothing says to stop the controller on the old machine: {notes}")
    check(any("by themselves" in x for x in notes), f"nothing says what the nodes do: {notes}")
    same(c, keep)
    # A where.json that is damaged or gone is not a reason to refuse the start, or to say anything.
    stop_all()
    with open(case + "/ctl/where.json", "w") as f: f.write("{")
    controller(case + "/ctl", OLD)
    check(c.notices() == [] and c.raw("GET", "/api/me")[0] == 200, f"a damaged where.json: {c.notices()}")


def case_older(keep):
    case = fresh("older")
    for n in NODES: node(case, n)
    controller(case + "/ctl", OLD)
    c = Client(OLD, keep["cookie"])
    works(c, keep)
    # Life goes on after the backup: a restart, a fourth node, a chat.
    stop_ctl()
    controller(case + "/ctl", OLD)
    until("the nodes after the restart", lambda: len(c.online()) == 3)
    late = node(case, "late", c.ok("POST", "/api/tokens", {})["token"])
    until("the fourth node", lambda: len(c.online()) == 4)
    late_cfg = node_cfg(case, "late")
    time.sleep(1)
    # The controller's disk dies; the backup from before all that is restored.
    stop_ctl()
    shutil.move(case + "/ctl", case + "/ctl-lost")
    restore(case, case + "/ctl")
    controller(case + "/ctl", OLD)
    until("the three nodes the backup knows", lambda: c.online() == sorted(keep["ids"].values()), 60)
    same(c, keep)
    until("the notice about a node the backup does not know", lambda: any("does not know" in x and "Add node" in x for x in c.notices()), 30)
    until("the notice that nodes knew another copy", lambda: any("another copy" in x for x in c.notices()), 30)
    check(node_cfg(case, "late") == late_cfg and os.path.isdir(case + "/late/models"), "the node the backup does not know lost its config")
    check("join it again" in late.text(), "the node's log does not say to join again: " + late.text()[-400:])
    late.stop()
    node(case, "late", c.ok("POST", "/api/tokens", {})["token"])
    until("the fourth node again", lambda: len(c.online()) == 4, 40)
    works_chat(c, keep)


def works_chat(c, keep):
    n = len(c.get("/api/chats/" + keep["chat"])["messages"])
    until("the chat to take a message", lambda: c.raw("POST", f"/api/chats/{keep['chat']}/messages", {"text": "hello again"})[0] == 200, 60)
    until("an answer", lambda: answered(c, keep["chat"], n + 2), 90)


def case_return(keep):
    case = fresh("return")
    for n in NODES: node(case, n)
    subprocess.run(["cp", "-a", case + "/ctl", case + "/moved"], check=True)
    new = controller(case + "/moved", NEW)
    c = Client(NEW, keep["cookie"])
    for n in NODES:
        code, out = outpost("repin", "--controller", url(NEW), "--data", f"{case}/{n}")
        check(code == 0, out)
    works(c, keep)
    # The old machine is switched on again.
    controller(case + "/ctl", OLD)
    old = Client(OLD, keep["cookie"])
    never("a node went back to the old controller by itself", lambda: old.online(), 12)
    check(c.online() == sorted(keep["ids"].values()), "the moved controller lost nodes when the old one came back")
    check(old.notices() == [], f"the old controller: {old.notices()}")
    # A node is pointed back at it (a DNS name that leads to the old machine again).
    code, out = outpost("repin", "--controller", url(OLD), "--data", case + "/spare")
    check(code == 0, out)
    until("the node at the old controller", lambda: keep["ids"]["spare"] in old.online(), 40)
    until("the old controller to say that it is the older copy", lambda: any("another copy" in x and "spare" in x for x in old.notices()), 20)
    check(os.path.exists(case + "/spare/node.json") and len(old.nodes()) == 3, "the old controller removed or doubled the node")
    check(new.p.poll() is None, "the moved controller ended")


def make_cert(d, name, days=None, seconds=None):
    """A certificate of a small authority of its own, as a person would bring one. Returns (cert chain, key) as text."""
    os.makedirs(d, exist_ok=True)
    def ssl_(*a):
        r = subprocess.run(["openssl", *a], capture_output=True, text=True, cwd=d)
        check(r.returncode == 0, "openssl: " + r.stderr[-400:])
    if not os.path.exists(d + "/ca.key"):
        ssl_("req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1", "-nodes", "-keyout", "ca.key", "-out", "ca.crt", "-days", "30", "-subj", "/CN=Move drill authority")
    ssl_("req", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1", "-nodes", "-keyout", name + ".key", "-out", name + ".csr", "-subj", "/CN=outpost.example.local")
    if seconds:
        end = time.strftime("%Y%m%d%H%M%SZ", time.gmtime(time.time() + seconds))
        with open(d + "/ca.cnf", "w") as f:
            f.write("[ca]\ndefault_ca=x\n[x]\nnew_certs_dir=.\ndatabase=index.txt\nserial=serial\ndefault_md=sha256\npolicy=p\nunique_subject=no\n[p]\ncommonName=supplied\n")
        open(d + "/index.txt", "a").close()
        if not os.path.exists(d + "/serial"): open(d + "/serial", "w").write("1000\n")
        ssl_("ca", "-batch", "-config", "ca.cnf", "-cert", "ca.crt", "-keyfile", "ca.key", "-in", name + ".csr", "-out", name + ".crt", "-enddate", end, "-notext")
    else:
        ssl_("x509", "-req", "-in", name + ".csr", "-CA", "ca.crt", "-CAkey", "ca.key", "-CAcreateserial", "-out", name + ".crt", "-days", str(days))
    return open(f"{d}/{name}.crt").read() + open(d + "/ca.crt").read(), open(f"{d}/{name}.key").read()


def case_cert(keep):
    case = fresh("cert")
    procs = {n: node(case, n) for n in NODES}
    controller(case + "/ctl", OLD)
    c = Client(OLD, keep["cookie"])
    works(c, keep)
    # One node is off while the certificate is replaced, and the controller restarts before it is back.
    procs["spare"].stop()
    until("the node to be gone", lambda: keep["ids"]["spare"] not in c.online())
    crt, key = make_cert(case + "/ca", "own", days=20)
    fp = c.ok("POST", "/api/tls", {"cert": crt, "key": key})["fingerprint"]
    check(fp != keep["fp"], "the certificate did not change")
    until("the connected nodes to save the new pin", lambda: all(node_cfg(case, n)["fingerprint"] == fp for n in ("main", "helper")), 30)
    check(any("expires on" in x and "in 1" in x for x in c.notices()), f"no notice for a certificate with 20 days left: {c.notices()}")
    stop_ctl()
    controller(case + "/ctl", OLD)
    until("the two nodes after the restart", lambda: len(c.online()) == 2, 40)
    node(case, "spare")
    until("the node that was off to get in with its old pin", lambda: keep["ids"]["spare"] in c.online(), 40)
    until("it to save the new pin", lambda: node_cfg(case, "spare")["fingerprint"] == fp, 30)
    c.ok("POST", "/api/login", {"password": PW})
    works(c, keep)

    # The disk dies and a backup from before the swap is restored: the nodes trust a certificate the controller no longer has.
    stop_ctl()
    shutil.move(case + "/ctl", case + "/ctl-lost")
    restore(case, case + "/ctl")
    controller(case + "/ctl", OLD)
    c.cookie = keep["cookie"]  # the sign-in the backup knows
    never("a node accepted a certificate it does not trust", lambda: c.online(), 5)
    main_log = [p for p in RUNNING if p.cmd[-1].endswith("/main")][0].text()
    check("fingerprint mismatch" in main_log, "the node's log does not name the certificate: " + main_log[-300:])
    # The owner still has the certificate: put in again, it is the one the nodes trust.
    check(c.ok("POST", "/api/tls", {"cert": crt, "key": key})["fingerprint"] == fp, "the certificate was not taken")
    works(c, keep)


def case_expiry(keep):
    case = fresh("expiry")
    procs = {n: node(case, n) for n in NODES}
    controller(case + "/ctl", OLD)
    c = Client(OLD, keep["cookie"])
    works(c, keep)
    crt, key = make_cert(case + "/ca", "short", seconds=25)
    t0 = time.time()
    fp = c.ok("POST", "/api/tls", {"cert": crt, "key": key})["fingerprint"]
    until("the nodes to save the new pin", lambda: all(node_cfg(case, n)["fingerprint"] == fp for n in NODES), 30)
    procs["spare"].stop()  # off while it ends
    time.sleep(max(0, 27 - (time.time() - t0)))
    until("the notice that the certificate expired", lambda: any("expired on" in x for x in c.notices()), 10)
    check(c.online() == sorted(keep["ids"][n] for n in ("main", "helper")), "a node dropped out when the certificate ended")
    check(c.raw("POST", "/api/tls", {"cert": crt, "key": key})[0] in (200, 400), "the expired certificate")
    # A restart with the expired certificate: the controller starts, the nodes return, a new node joins, a node follows a new address.
    stop_ctl()
    controller(case + "/ctl", OLD)
    until("the nodes after a restart with an expired certificate", lambda: len(c.online()) == 2, 40)
    node(case, "spare")
    until("the node that was off while the certificate ended", lambda: len(c.online()) == 3, 40)
    c.ok("POST", "/api/login", {"password": PW})
    node(case, "late", c.ok("POST", "/api/tokens", {})["token"])
    until("a new node to join under an expired certificate", lambda: len(c.online()) == 4, 40)
    code, out = outpost("repin", "--controller", url(OLD), "--data", case + "/main")
    check(code == 0, "repin under an expired certificate: " + out)
    code, out = outpost("doctor", "--data", case + "/main")
    check("matches the expected fingerprint" in out, "doctor under an expired certificate: " + out[-600:])
    works_chat(c, keep)
    # A new certificate ends the notice without a restart.
    crt, key = make_cert(case + "/ca", "long", days=200)
    c.ok("POST", "/api/tls", {"cert": crt, "key": key})
    check(not any("expire" in x for x in c.notices()), f"the notice stayed after a new certificate: {c.notices()}")
    until("the nodes under the new certificate", lambda: len(c.online()) == 4, 40)


def case_codes(keep):
    case = fresh("codes", nodes=("spare",))
    controller(case + "/ctl", OLD)
    c = Client(OLD, keep["cookie"])
    code = c.ok("POST", "/api/tokens", {})["token"]
    stop_ctl()
    controller(case + "/ctl", OLD)
    r, out = outpost("node", "--join", code, "--data", case + "/fresh")
    check(r != 0 and "create a new one" in out, f"a join code from before a restart: {r} {out[-300:]}")
    check(not os.path.exists(case + "/fresh/node.json"), "a refused join left a config")
    # A node of this controller is given a code of another one: it becomes a new node there, and that controller
    # learns nothing that would let it pass for the node here.
    os.makedirs(case + "/stranger")
    controller(case + "/stranger", OTHER)
    s = Client(OTHER)
    s.ok("POST", "/api/setup", {"password": PW})
    node(case, "spare", s.ok("POST", "/api/tokens", {})["token"])
    until("the node at the other controller", lambda: s.online(), 40)
    check(list(s.nodes()) != [keep["ids"]["spare"]], "the other controller gave the node the id it had")
    was = json.load(open(WORK + "/good/spare/node.json"))
    logs = open(case + "/stranger.log", errors="replace").read() + open(case + "/stranger/nodes.json").read()
    check(was["node_key"] not in logs, "the node's key for its old controller reached the other one")


CASES = [("restore", case_restore), ("copy", case_copy), ("address", case_address), ("machine", case_machine), ("older", case_older),
         ("return", case_return), ("cert", case_cert), ("expiry", case_expiry), ("codes", case_codes)]


def main():
    failed = []
    try:
        t0 = time.time()
        keep = seed()
        print(f"move drill: a cluster of {len(NODES)} nodes with a pool is filled and kept ({time.time() - t0:.0f} s)", flush=True)
        for name, fn in CASES:
            if A.only and A.only not in name: continue
            t0 = time.time()
            try:
                fn(keep)
                print(f"  ok    {name} ({time.time() - t0:.0f} s)", flush=True)
            except (Fail, AssertionError, OSError, http.client.HTTPException, KeyError) as e:
                if os.environ.get("MOVE_DRILL_HANG"):
                    for p in RUNNING: p.p.send_signal(signal.SIGQUIT)
                    time.sleep(1)
                failed.append(name)
                print(f"  FAIL  {name}: {type(e).__name__}: {e}", flush=True)
            finally:
                stop_all()
    finally:
        stop_all()
        if failed or A.keep: print("folders and logs kept in", WORK)
        else: shutil.rmtree(WORK, ignore_errors=True)
    if failed:
        print("move drill: FAILED:", ", ".join(failed)); sys.exit(1)
    print("move drill: ok")


main()
