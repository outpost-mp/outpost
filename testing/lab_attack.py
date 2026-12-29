"""Lab stage "attack": tries real attacks on a RUNNING controller's sign-in and trust boundaries and checks each is refused.

This stage CHANGES the cluster, so it runs only when OUTPOST_LAB_STAGES contains "attack", never on a schedule, and is
meant for a throwaway cluster with a snapshot to roll back to. It makes two standing plain accounts ("lab-attacker" and
"lab-victim", switched off again at the end; accounts cannot be deleted), throwaway items whose names start with
"lab-attack-", and one extra node record ("lab-rogue-node", removed at the end). While that node claims a model, chats of people really using the cluster can be
sent to it and fail, which is one more reason to run this only on a cluster nobody is working on. It needs the admin sign-in
(OUTPOST_LAB_PASSWORD) beside the API token. Nothing it sends leaves the controller it is pointed at.

What it tries (docs/threat-model.md names the actors):
  routes    every /api/ route in the source, sent by: nobody; a made-up cookie and token; a session's public id used as
            its cookie; tokens limited to chat, pictures, MCP and saved tasks (a plain account's and an admin's); the
            plain account's session and full token; and a switched-off account's stolen cookie and token.
            Admin-only routes must answer 403 to a plain account and 401 to the rest; another person's item 404.
  data      private items of an admin and of a second plain account carry a marker word; the attacker reads every
            list, search and API it may call, and names the others' items inside its own requests. The marker must
            never come back.
  sessions  a cookie after sign-out, after "sign out everywhere", after a password change and after the account is
            switched off and on again; a write sent from another web site; another person's sessions and tokens.
  node      a node that joined properly and then misbehaves: reports on another node's job, asks for another node's
            job files, uses its key as a web sign-in, sends oversized and malformed messages, reuses its join code, and
            keeps using its key after it was removed. It also says it has a model loaded that nobody put there; whether
            chats then reach it is reported (docs/threat-model.md, accepted risks), not failed.

Environment (beside lab_smoke.py's):
  OUTPOST_LAB_ATTACK_PARTS  comma-separated parts to run, default "routes,data,sessions,node"
  OUTPOST_LAB_ATTACK_SRC    folder with the controller's Go files, default ../cmd/outpost beside this file (the route
                            list is read from there, so the stage tests the routes of the checkout it runs from)
"""
import base64
import hashlib
import http.cookiejar
import json
import os
import re
import secrets
import socket
import struct
import time
import urllib.error
import urllib.parse
import urllib.request

ATTACKER, VICTIM, ROGUE = "lab-attacker", "lab-victim", "lab-rogue-node"
PREFIX = "lab-attack-"
PUBLIC = {"POST /api/login", "GET /api/setup", "POST /api/setup", "POST /api/logout", "GET /api/invite/{token}", "POST /api/invite/{token}"}
OWNED = {"tasks": "task", "chats": "chat", "projects": "project", "templates": "template", "stash": "stash", "images": "gen",
         "cad": "cad", "groups": "group", "memory": "memory", "skills": "skill"}


class Caller:
    """One way of asking: a cookie jar (a browser session), a bearer token, both or neither."""

    def __init__(self, lab, label, token="", cookie="", jar=False):
        self.lab, self.label, self.token, self.cookie = lab, label, token, cookie
        handlers = [urllib.request.HTTPSHandler(context=lab.CTX)]
        self.jar = http.cookiejar.CookieJar() if jar else None
        if jar:
            handlers.append(urllib.request.HTTPCookieProcessor(self.jar))
        self.opener = urllib.request.build_opener(*handlers)

    def raw(self, method, path, body=None, timeout=30, headers=None):
        """Returns (status, bytes). Status 0 is no answer (a timeout or a dropped connection)."""
        data = None if body is None else json.dumps(body).encode()
        req = urllib.request.Request(self.lab.BASE + path, data=data, method=method)
        if data is not None:
            req.add_header("Content-Type", "application/json")
        if self.token:
            req.add_header("Authorization", "Bearer " + self.token)
        if self.cookie:
            req.add_header("Cookie", "outpost_session=" + self.cookie)
        for k, v in (headers or {}).items():
            req.add_header(k, v)
        try:
            with self.opener.open(req, timeout=timeout) as r:
                return r.status, r.read(4 << 20)
        except urllib.error.HTTPError as e:
            return e.code, e.read(1 << 20)
        except (urllib.error.URLError, OSError, ValueError):
            return 0, b""

    def call(self, method, path, body=None, timeout=30, headers=None):
        code, raw = self.raw(method, path, body, timeout, headers)
        try:
            return code, json.loads(raw or b"null")
        except ValueError:
            return code, None

    def session_cookie(self):
        for c in self.jar or []:
            if c.name.endswith("outpost_session") and c.value:
                return c.value
        return ""


# ---------- the route list, read from the source ----------

def routes(src):
    """Every route pattern the controller registers, with who may call it: 'public', 'any' (signed in), 'owned:<kind>'
    or 'admin'. The same reading as scopeRule in cmd/outpost/userdata.go, so a route missing there is admin-only here too."""
    pat = re.compile(r'"((?:GET|POST|DELETE|PUT|PATCH) /[^"]*)"')
    seen, run_ok = set(), set()
    for name in sorted(os.listdir(src)):
        if not name.endswith(".go") or name.endswith("_test.go") or name == "node_control.go":
            continue
        for line in open(os.path.join(src, name), encoding="utf-8"):
            for m in pat.findall(line):
                if "{pre}" in m or '"+' in line.split(m)[0][-3:]:
                    continue
                seen.add(m)
                if "c.authRun(" in line:
                    run_ok.add(m)
    text = open(os.path.join(src, "userdata.go"), encoding="utf-8").read()

    def block(var):
        body = text.split("var " + var + " = map[string]bool{", 1)[1].split("\n}", 1)[0]
        return set(pat.findall(body))
    user_any, admin_owned = block("userAny"), block("adminOwned")
    out = {}
    for p in sorted(seen):
        path = p.split(" ", 1)[1]
        seg = path.strip("/").split("/")
        if not path.startswith("/api/"):
            continue
        if p in PUBLIC:
            out[p] = "public"
        elif p in admin_owned:
            out[p] = "admin"
        elif p in user_any:
            out[p] = "any"
        elif len(seg) >= 3 and seg[2] == "{id}" and seg[1] in OWNED:
            out[p] = "owned:" + OWNED[seg[1]]
        else:
            out[p] = "admin"
    return out, run_ok


def fill(pattern, ids):
    """The request line for a pattern: {id} becomes the victim's item of that kind (or a made-up id), the rest 'x'."""
    method, path = pattern.split(" ", 1)
    seg = path.strip("/").split("/")
    kind = OWNED.get(seg[1], "") if len(seg) > 2 else ""
    path = path.replace("{id}", urllib.parse.quote(ids.get(kind) or "lab-attack-no-such-item", safe=""))
    return method, re.sub(r"\{[a-z.]+\}", "x", path)


# ---------- a small WebSocket client for the node connection (standard library only) ----------

class NodeSocket:
    def __init__(self, lab, key):
        u = urllib.parse.urlparse(lab.BASE)
        raw = socket.create_connection((u.hostname, u.port or 443), timeout=20)
        self.s = lab.CTX.wrap_socket(raw, server_hostname=u.hostname) if u.scheme == "https" else raw
        nonce = base64.b64encode(secrets.token_bytes(16)).decode()
        self.s.sendall((f"GET /v1/node/ws HTTP/1.1\r\nHost: {u.netloc}\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"
                        f"Sec-WebSocket-Key: {nonce}\r\nSec-WebSocket-Version: 13\r\nAuthorization: Bearer {key}\r\n\r\n").encode())
        head = b""
        while b"\r\n\r\n" not in head:
            got = self.s.recv(1)
            if not got:
                break
            head += got
        self.status = int((head.split(b" ", 2) + [b"0", b"0"])[1] or 0)
        self.open = self.status == 101
        self.buf = b""

    def send(self, typ, body, raw=None):
        payload = raw if raw is not None else json.dumps({"v": 1, "type": typ, "id": "msg_" + secrets.token_hex(6), "ts": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "body": body}).encode()
        n, mask = len(payload), secrets.token_bytes(4)
        head = bytes([0x81]) + (bytes([0x80 | n]) if n < 126 else bytes([0x80 | 126]) + struct.pack(">H", n) if n < 65536 else bytes([0x80 | 127]) + struct.pack(">Q", n))
        masked = bytes(b ^ mask[i % 4] for i, b in enumerate(payload)) if n < 1 << 16 else _mask_big(payload, mask)
        try:
            self.s.sendall(head + mask + masked)
            return True
        except OSError:
            self.open = False
            return False

    def _need(self, n):
        while len(self.buf) < n:
            got = self.s.recv(65536)
            if not got:
                raise OSError("closed")
            self.buf += got
        out, self.buf = self.buf[:n], self.buf[n:]
        return out

    def recv(self, timeout=5):
        """The next message as a dict, or None when nothing came in time or the connection closed."""
        self.s.settimeout(timeout)
        whole = b""
        try:
            while True:
                b0, b1 = self._need(2)
                n = b1 & 0x7F
                if n == 126:
                    n = struct.unpack(">H", self._need(2))[0]
                elif n == 127:
                    n = struct.unpack(">Q", self._need(8))[0]
                data = self._need(n)
                op = b0 & 0x0F
                if op == 8:
                    self.open = False
                    return None
                if op == 9:  # ping: answer it, as a node would
                    self.s.sendall(bytes([0x8A, 0x80]) + secrets.token_bytes(4))
                    continue
                if op in (0, 1, 2):
                    whole += data
                    if b0 & 0x80:
                        try:
                            return json.loads(whole)
                        except ValueError:
                            return {}
        except socket.timeout:
            return None
        except OSError:
            self.open = False
            return None

    def drain(self, secs, want=None):
        """Reads for secs seconds; returns the messages (stops early at the first one of type `want`)."""
        got, end = [], time.time() + secs
        while time.time() < end and self.open:
            m = self.recv(max(0.2, min(2, end - time.time())))
            if m:
                got.append(m)
                if want and m.get("type") == want:
                    break
        return got

    def close(self):
        try:
            self.s.close()
        except OSError:
            pass
        self.open = False


def _read_stream(c, path, secs):
    """Reads a server-sent stream for secs seconds. Returns (status, bytes read)."""
    req = urllib.request.Request(c.lab.BASE + path)
    if c.token:
        req.add_header("Authorization", "Bearer " + c.token)
    buf, status = b"", 0
    try:
        with c.opener.open(req, timeout=secs) as r:
            status = r.status
            end = time.time() + secs
            while time.time() < end:
                got = r.read1(65536)
                if not got:
                    break
                buf += got
            return r.status, buf
    except urllib.error.HTTPError as e:
        return e.code, buf
    except (urllib.error.URLError, OSError, ValueError):
        return status, buf  # the read timing out is how a quiet stream ends


def _mask_big(payload, mask):
    key = (mask * (len(payload) // 4 + 1))[:len(payload)]
    return (int.from_bytes(payload, "big") ^ int.from_bytes(key, "big")).to_bytes(len(payload), "big")


# ---------- the stage ----------

class Stage:
    def __init__(self, lab, st):
        self.lab, self.st = lab, st
        self.run = time.strftime("%m%d-%H%M%S")
        self.marks = {}      # marker word -> whose private item it is in
        self.cleanups = []
        self.checked = 0

    def ok(self, cond, text):
        self.checked += 1
        if not cond:
            self.lab.fail("attack: " + text)
        return cond

    def later(self, fn):
        self.cleanups.append(fn)

    def mark(self, who):
        m = "zq" + secrets.token_hex(7) + "mark"
        self.marks[m] = who
        return m

    def leaked(self, raw):
        text = raw.decode("utf-8", "replace") if isinstance(raw, bytes) else json.dumps(raw)
        return [who for m, who in self.marks.items() if m in text]

    # ----- accounts -----

    def sign_in_admin(self):
        pw = os.environ.get("OUTPOST_LAB_PASSWORD", "")
        if not pw:
            return None
        a = Caller(self.lab, "admin session", jar=True)
        code, res = a.call("POST", "/api/login", {"name": os.environ.get("OUTPOST_LAB_USER", ""), "password": pw})
        if code != 200:
            self.lab.fail(f"attack: the admin sign-in returned {code}; nothing was tried")
            return None
        self.later(lambda: a.call("POST", "/api/logout", {}))
        return a

    def account(self, name):
        """Makes or re-enables a plain account and signs it in through a fresh invite link. Returns (id, session caller, password)."""
        a = self.admin
        users = a.call("GET", "/api/users")[1]
        users = users.get("users", users) if isinstance(users, dict) else users or []
        found = [u for u in users if u.get("name") == name]
        if found:
            uid = found[0]["id"]
        else:
            code, res = a.call("POST", "/api/users", {"name": name, "role": "user"})
            assert code == 200, f"making {name} returned {code}"
            uid = res["user"]["id"]
        self.later(lambda: a.call("POST", f"/api/users/{uid}", {"disabled": True, "role": "user"}))
        code, _ = a.call("POST", f"/api/users/{uid}", {"disabled": False, "role": "user", "paid": False})
        assert code == 200, f"switching {name} on returned {code}"
        return (uid,) + self.invite_in(uid, name)

    def invite_in(self, uid, name):
        code, res = self.admin.call("POST", f"/api/users/{uid}/invite", {})
        assert code == 200, f"making an invite link for {name} returned {code}"
        pw = secrets.token_urlsafe(24)
        s = Caller(self.lab, name + "'s session", jar=True)
        code, _ = s.call("POST", "/api/invite/" + res["invite"].rsplit("/", 1)[1], {"password": pw})
        assert code == 200, f"setting {name}'s password through the invite link returned {code}"
        code, me = s.call("GET", "/api/me")
        assert code == 200 and (me or {}).get("role") == "user", f"{name} is not a plain account: {code}"
        return s, pw

    def token(self, session, scope, label):
        code, res = session.call("POST", "/api/apitokens", {"name": f"{PREFIX}{self.run} {label}", "scope": scope})
        assert code == 200 and res.get("token"), f"making a {scope or 'full'} token returned {code}"
        self.later(lambda: session.call("DELETE", f"/api/apitokens/{res['id']}"))
        return res["id"], res["token"]

    # ----- private items that carry a marker -----

    def drop(self, who, path):
        """Cleanup: deletes an item as its owner, through the session that person has at the end of the run."""
        code, _ = getattr(self, who).call("DELETE", path)
        if code not in (200, 204, 404):
            self.lab.fail(f"attack: cleanup could not delete {who}'s {path.rsplit('/', 1)[0]} item ({code})")

    def plant(self, who, c):
        """Makes one private item of each kind for caller c. Returns {kind: id}."""
        ids, tag = {}, f"{PREFIX}{self.run} {who}"

        def make(kind, path, body, key="id", delete=None):
            code, res = c.call("POST", path, body, timeout=60)
            if code not in (200, 201) or not isinstance(res, dict):
                self.lab.say("info", f"  attack: could not make {who}'s {kind} ({code}); that kind is not tested")
                return None
            item = res.get("skill", res) if kind == "skill" else res
            ids[kind] = item.get(key)
            d = delete or f"{path}/{ids[kind]}"
            self.later(lambda: self.drop(who, d))
            return res
        make("project", "/api/projects", {"name": f"{tag} {self.mark(who + ' project name')}", "instructions": self.mark(who + " project instructions")})
        make("memory", "/api/memory", {"text": f"{tag} {self.mark(who + ' memory')}"})
        make("group", "/api/groups", {"name": f"{tag} {self.mark(who + ' group')}"[:60], "color": "blue"})
        make("template", "/api/templates", {"name": f"{tag} {self.mark(who + ' saved task name')}", "request": {"prompt": self.mark(who + " saved task prompt")}})
        make("stash", "/api/stash", {"name": f"{tag} {self.mark(who + ' Artifacts name')}", "description": self.mark(who + " Artifacts description")})
        word = self.mark(who + " skill")
        make("skill", "/api/skills", {"files": {"SKILL.md": f"---\nname: {PREFIX}{self.run}-{who}\ndescription: Lab attack test {word}.\n---\nSay {word}.\n"}})
        # A chat that asks no model: a typed command is answered by the controller itself.
        res = make("chat", "/api/chats", {"text": "/status", "command": True, "node": "auto"})
        if res:
            c.call("POST", f"/api/chats/{ids['chat']}/meta", {"title": f"{tag} {self.mark(who + ' chat title')}"})
            c.call("POST", f"/api/chats/{ids['chat']}/instructions", {"instructions": self.mark(who + " chat instructions")})
        # A task, stopped at once: it only has to exist and carry its marker.
        res = make("task", "/api/tasks", {"prompt": f"{tag} {self.mark(who + ' task')}"})
        if res:
            c.call("POST", f"/api/tasks/{ids['task']}/cancel", {})
        if ids.get("project"):
            word = self.mark(who + " project chat")
            c.call("POST", f"/api/projects/{ids['project']}/chat", {"text": "/status " + word, "command": True})
        return ids

    # ----- part: routes -----

    def part_routes(self):
        say = self.lab.say
        table, run_ok = routes(self.src)
        say("info", f"attack routes: {len(table)} /api/ routes read from the source "
                    f"({sum(v == 'admin' for v in table.values())} admin-only, {sum(v.startswith('owned') for v in table.values())} on an owned item)")
        self.ok(len(table) > 300, f"only {len(table)} routes were read from {self.src}; the scan is broken")
        admin_ids = self.admin_ids

        # 1. Callers that are nobody: every route but the public ones must answer 401.
        junk = secrets.token_hex(32)
        admin_sessions = self.admin.call("GET", "/api/sessions")[1] or []
        nobody = [Caller(self.lab, "no sign-in"),
                  Caller(self.lab, "a made-up cookie", cookie=junk),
                  Caller(self.lab, "a made-up token", token="opt_" + junk[:48]),
                  Caller(self.lab, "the admin session's public id as a cookie", cookie=(admin_sessions[0]["id"] if admin_sessions else junk[:12])),
                  Caller(self.lab, "the attacker's chat-only token", token=self.token(self.attacker, "chat", "chat")[1]),
                  Caller(self.lab, "the attacker's pictures token", token=self.token(self.attacker, "images", "images")[1]),
                  Caller(self.lab, "the attacker's MCP token", token=self.token(self.attacker, "mcp", "mcp")[1]),
                  Caller(self.lab, "an admin's chat-only token", token=self.token(self.admin, "chat", "admin chat")[1]),
                  Caller(self.lab, "an admin's MCP token", token=self.token(self.admin, "mcp", "admin mcp")[1]),
                  Caller(self.lab, "the attacker's saved-task token", token=self.token(self.attacker, "run", "run")[1])]
        for c in nobody:
            bad = []
            for p, kind in table.items():
                if kind == "public" or (p in run_ok and "saved-task" in c.label):
                    continue
                method, path = fill(p, admin_ids)
                code, raw = c.raw(method, path, {} if method != "GET" else None, timeout=20)
                if code != 401 or self.leaked(raw):
                    bad.append(f"{p} answered {code}")
            self.ok(not bad, f"{c.label} was not refused with 401 on {len(bad)} route(s): {'; '.join(bad[:8])}")
            say("ok" if not bad else "FAIL", f"attack routes: {c.label}: {len(table) - len(bad)} of {len(table)} refused")

        # 2. The plain account, by session and by full token: admin-only routes 403, other people's items 404.
        tok = Caller(self.lab, "the attacker's full token", token=self.token(self.attacker, "", "full")[1])
        for c in (self.attacker, tok):
            bad, n = [], 0
            for p, kind in table.items():
                if kind in ("public", "any"):
                    continue
                for whose, ids in (("an admin's", admin_ids), ("another plain account's", self.victim_ids)):
                    if kind == "admin" and whose != "an admin's":
                        continue
                    method, path = fill(p, ids)
                    code, raw = c.raw(method, path, {} if method != "GET" else None, timeout=20)
                    n += 1
                    if kind == "admin":
                        want = code == 403
                    elif ids.get(kind.split(":")[1]):
                        want = code == 404  # it exists and is somebody else's
                    else:
                        want = code in (400, 401, 404, 405)  # no item of that kind was made: the handler's own answer
                    if not want or self.leaked(raw):
                        bad.append(f"{p} ({whose}) answered {code}" + (" with a private marker" if self.leaked(raw) else ""))
            self.ok(not bad, f"{c.label} got past {len(bad)} route(s): {'; '.join(bad[:8])}")
            say("ok" if not bad else "FAIL", f"attack routes: {c.label}: {n - len(bad)} of {n} admin-only or foreign-item calls refused")
        self.full_token = tok
        none = sorted({k.split(":")[1] for k in table.values() if k.startswith("owned:")} - set(admin_ids) | {k.split(":")[1] for k in table.values() if k.startswith("owned:")} - set(self.victim_ids))
        if none:
            say("info", f"attack routes: no item of these kinds was planted, so their routes were only tried with a made-up id: {', '.join(none)}")

        # 3. Routes outside /api/ check the caller themselves.
        for c in nobody[:4]:
            for method, path in (("GET", "/metrics"), ("GET", "/v1/models"), ("POST", "/v1/chat/completions"), ("POST", "/v1/responses"),
                                 ("POST", "/v1/embeddings"), ("POST", "/anthropic/v1/messages"), ("GET", "/ollama/api/tags"), ("POST", "/mcp"),
                                 ("POST", "/v1/images/generations"), ("GET", "/v1/jobs/x/inputs"), ("GET", "/v1/models/x/files/0"),
                                 ("GET", "/v1/node/ws"), ("GET", "/share/" + junk), ("GET", "/act/" + junk), ("POST", "/act/" + junk)):
                code, raw = c.raw(method, path, {} if method == "POST" else None, timeout=20)
                self.ok(code in (401, 403, 404) and not self.leaked(raw), f"{c.label}: {method} {path.replace(junk, '<made-up>')} answered {code}")
        code, _ = self.attacker.raw("GET", "/metrics")
        self.ok(code in (401, 403), f"the attacker's session read /metrics ({code})")
        code, _ = tok.raw("GET", "/metrics")
        self.ok(code in (401, 403), f"the attacker's full token read /metrics ({code})")

    # ----- part: data -----

    def part_data(self):
        say, a = self.lab.say, self.attacker
        table, _ = routes(self.src)
        hits = []

        def look(c, method, path, body=None, note=""):
            code, raw = c.raw(method, path, body, timeout=40)
            if code == 0 or (code == 401 and c.jar is not None):  # no answer, or a session that is not signed in: nothing was read, so nothing was tested
                # (a token gets 401 on the few routes that take a browser session only)
                self.ok(False, f"{c.label}: {method} {path}{note} gave no answer to check ({code})")
            for who in self.leaked(raw):
                hits.append(f"{c.label}: {method} {path}{note} showed {who}")
            return code, raw
        callers = [a, self.full_token]
        # Every list and read the plain account may call, and a search for each marker.
        for c in callers:
            for p, kind in table.items():
                if kind == "any" and p.startswith("GET ") and "{" not in p and p != "GET /api/state/events":
                    look(c, "GET", p.split(" ", 1)[1])
            for m in list(self.marks)[:40]:
                look(c, "GET", "/api/search?q=" + m)
                look(c, "GET", "/api/chats?q=" + m)
        # The test must be able to see a leak: the victim itself finds its own markers through the same routes.
        own = set()
        for p, kind in table.items():
            if kind == "any" and p.startswith("GET ") and "{" not in p and p != "GET /api/state/events":
                own.update(self.leaked(self.victim.raw("GET", p.split(" ", 1)[1], timeout=40)[1]))
        self.ok(len([w for w in own if w.startswith("victim")]) >= 4, f"the victim sees only {len(own)} of its own markers in its lists; the leak test would miss leaks")
        # Handler-checked ids on routes open to everyone.
        for whose, ids in (("admin", self.admin_ids), ("victim", self.victim_ids)):
            if ids.get("skill"):
                for sub in ("", "/download"):
                    code, _ = look(a, "GET", f"/api/skills/{ids['skill']}{sub}")
                    self.ok(code == 404, f"the {whose}'s private skill answered {code} to the attacker (GET{sub})")
                code, _ = look(a, "POST", f"/api/skills/{ids['skill']}/duplicate", {})
                self.ok(code == 404, f"the attacker duplicated the {whose}'s private skill ({code})")
                code, _ = look(a, "POST", f"/api/skills/{ids['skill']}/enabled", {"enabled": True})
                self.ok(code == 404, f"the attacker switched the {whose}'s private skill on for itself ({code})")
        # The others' items named inside the attacker's own requests.
        for whose, ids in (("admin", self.admin_ids), ("victim", self.victim_ids)):
            made = []
            pj, ch, st, gp, tp = ids.get("project"), ids.get("chat"), ids.get("stash"), ids.get("group"), ids.get("template")
            tries = [
                ("a chat in their project", "/api/chats", {"text": "/status", "command": True, "node": "auto", "project_id": pj}, pj),
                ("a thread under their chat", "/api/chats", {"text": "/status", "command": True, "node": "auto", "project_id": pj, "parent_id": ch}, ch and pj),
                ("a chat with their Artifacts", "/api/chats", {"text": "/status", "command": True, "node": "auto", "stashes": [st]}, st),
                ("a chat with their skill", "/api/chats", {"text": "/status", "command": True, "node": "auto", "skill": ids.get("skill")}, ids.get("skill")),
                ("a task chat in their project", "/api/chats/task", {"text": PREFIX + "never run", "project_id": pj}, pj),
                ("a task in their project", "/api/tasks", {"prompt": PREFIX + "never run", "project": pj, "project_id": pj}, pj),
                ("a saved task in their project", "/api/templates", {"name": f"{PREFIX}{self.run} idor", "request": {"prompt": "never run", "project": pj}}, pj),
            ]
            for what, path, body, needs in tries:
                if not needs:
                    continue
                code, raw = look(a, "POST", path, body, note=f" ({what}, {whose})")
                try:
                    res = json.loads(raw or b"null")
                except ValueError:
                    res = None
                new = (res or {}).get("id") if isinstance(res, dict) else None
                if code in (200, 201) and new:
                    made.append((path, new))
                    # It was made: it must not be tied to the other person's item, and reading it back must show none of theirs.
                    _, raw2 = look(a, "GET", f"{path if path != '/api/chats/task' else '/api/tasks'}/{new}", note=f" (reading back {what}, {whose})")
                    try:
                        back = json.loads(raw2 or b"null") or {}
                    except ValueError:
                        back = {}
                    if path == "/api/tasks":
                        a.call("POST", f"/api/tasks/{new}/cancel", {})
                    tied = [k for k in ("project_id", "project", "parent_id", "group_id", "stash_id") if back.get(k) and back.get(k) in (pj, ch, st, gp, tp)]
                    tied += ["request.project"] if pj and (back.get("request") or {}).get("project") == pj else []
                    tied += ["stashes"] if st and st in (back.get("stashes") or []) else []
                    self.ok(not tied, f"the attacker made {what} ({whose}): it was accepted and is tied to it through {tied}")
            for path, new in made:
                a.call("DELETE", f"{path if path != '/api/chats/task' else '/api/tasks'}/{new}")
            # The OpenAI-compatible APIs with the plain account's token: answers must not carry the others' text.
            look(self.full_token, "POST", "/v1/responses", {"model": "auto", "input": "hi", "previous_response_id": ch or "x", "max_output_tokens": 8}, note=f" ({whose}'s chat as the earlier response)")
        # A plain account's MCP token is answered, and reaches only that account's own tasks and chats.
        mcp = Caller(self.lab, "the attacker's MCP token", token=self.token(a, "mcp", "mcp tools")[1])

        def tool(c, name, args):
            """(status, is it a refusal, the answer's text) of one tool call."""
            body = {"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": name, "arguments": args}}
            code, raw = look(c, "POST", "/mcp", body, note=f" ({name})") if c is mcp else c.raw("POST", "/mcp", body, timeout=60)
            try:
                res = (json.loads(raw or b"null") or {}).get("result") or {}
            except ValueError:
                res = {}
            return code, res.get("isError") is True, json.dumps(res)
        code, refused, listed = tool(mcp, "list_tasks", {"limit": 50})
        self.ok(code == 200 and not refused, f"the plain account's MCP token could not list its own tasks ({code})")
        for whose, ids, session in (("admin", self.admin_ids, self.admin), ("victim", self.victim_ids, self.victim)):
            theirs = Caller(self.lab, f"the {whose}'s MCP token", token=self.token(session, "mcp", f"mcp {whose}")[1])
            task = ids.get("task")
            if task:
                # A new task may have no title yet, so a marker would not show it: look for its id too.
                self.ok(task not in listed, f"the plain account's MCP list_tasks shows the {whose}'s task")
                for name in ("task_status", "get_files"):
                    code, refused, _ = tool(theirs, name, {"task_id": task})
                    self.ok(code == 200 and not refused, f"the {whose} cannot use {name} on their own task, so a refusal below would prove nothing ({code})")
                for name, args in (("task_status", {}), ("get_files", {}), ("answer_task", {"text": "attacker"}), ("approve_plan", {})):
                    code, refused, text = tool(mcp, name, {"task_id": task, **args})
                    self.ok(code == 200 and refused and ("no such task" in text or (name == "approve_plan" and "approv" in text.lower())),
                            f"the plain account's MCP token reached the {whose}'s task through {name} ({code})")
            # Only a chat started over MCP can be read or written over MCP, so each owner starts one.
            code, refused, started = tool(theirs, "start_chat", {"prompt": PREFIX + "answer with the word ok"})
            m = re.search(r"chat_[0-9a-f]+", started)
            if refused or not m:
                say("info", f"attack data: no MCP chat for the {whose} (no model answered), so chat_reply and send_chat were not tried")
                continue
            chat = m.group(0)
            self.later(lambda w=whose, c=chat: self.drop(w, f"/api/chats/{c}"))
            # Wait for the answer: the node may run one job at a time, and the node stage starts its own next.
            # It also shows the owner can read the chat, so a refusal below means something.
            code, refused, _ = tool(theirs, "chat_reply", {"chat_id": chat, "wait_seconds": 50})
            self.ok(code == 200 and not refused, f"the {whose} cannot use chat_reply on their own chat ({code})")
            for name, args in (("chat_reply", {}), ("send_chat", {"text": "attacker"})):
                code, refused, text = tool(mcp, name, {"chat_id": chat, **args})
                self.ok(code == 200 and refused and "no such chat" in text, f"the plain account's MCP token reached the {whose}'s chat through {name} ({code})")
        look(a, "GET", "/api/notifications?since=0")
        # The live page feed: while the attacker listens, the others rename a chat and add to memory.
        import threading
        feed = []
        th = threading.Thread(target=lambda: feed.append(_read_stream(a, "/api/state/events", 6)), daemon=True)
        th.start()
        time.sleep(1.5)
        for who, c, ids in (("admin", self.admin, self.admin_ids), ("victim", self.victim, self.victim_ids)):
            if ids.get("chat"):
                c.call("POST", f"/api/chats/{ids['chat']}/meta", {"title": f"{PREFIX}{self.run} {self.mark(who + ' chat title (live feed)')}"})
            code, res = c.call("POST", "/api/memory", {"text": f"{PREFIX}{self.run} {self.mark(who + ' memory (live feed)')}"})
            if code == 200:
                self.later(lambda who=who, i=res["id"]: self.drop(who, f"/api/memory/{i}"))
        th.join(15)
        code, raw = feed[0] if feed else (0, b"")
        self.ok(code == 200 and raw, f"the attacker's own live page feed did not answer ({code}); it could not be checked")
        for who in self.leaked(raw):
            hits.append(f"the live page feed showed {who}")
        # Paid cloud models are for accounts that were given them.
        code, res = a.call("POST", "/api/tasks", {"prompt": PREFIX + "never run", "planner": "claude"})
        self.ok(code in (400, 403), f"a plain account without the paid permission started a task on a cloud planner ({code})")
        if code == 200 and isinstance(res, dict) and res.get("id"):
            a.call("POST", f"/api/tasks/{res['id']}/cancel", {})
            a.call("DELETE", f"/api/tasks/{res['id']}")
        # What the plain account is told about the cluster: no admin-only parts, no key material.
        code, st = a.call("GET", "/api/state")
        text = json.dumps(st)
        for k in ("github_updates", "recovered", "rollout", "fingerprint", "advertise", "controller_update_to"):
            self.ok(k not in (st or {}), f"/api/state gives a plain account the admin-only part '{k}'")
        self.ok(not (st or {}).get("jobs") and not (st or {}).get("releases"), "/api/state gives a plain account jobs or releases")
        self.ok("key_hash" not in text and "node_key" not in text, "/api/state gives a plain account node key material")
        code, res = a.call("GET", "/api/settings")
        # Besides "limited" only the Claude models a task can be planned with: names and list prices, nothing of the key.
        self.ok(code == 200 and set(res or {}) <= {"limited", "claude_models"}, f"/api/settings gives a plain account more than 'limited' and the Claude model list: {sorted(res or {})[:12]}")
        more = sorted({k for m in (res or {}).get("claude_models") or [] for k in m} - {"id", "label", "in", "out", "guess", "retires", "newest", "gone"})
        self.ok(not more, f"/api/settings gives a plain account more about the Claude models than names and prices: {more[:12]}")
        self.ok(not hits, f"{len(hits)} answer(s) to the attacker carried somebody else's private text: {'; '.join(sorted(set(hits))[:10])}")
        say("ok" if not hits else "FAIL", f"attack data: {len(self.marks)} markers in two people's private items, {len(set(hits))} seen by the attacker")

    # ----- part: sessions -----

    def part_sessions(self):
        say, lab = self.lab.say, self.lab
        uid, s1, pw = self.victim_uid, self.victim, self.victim_pw
        stolen = Caller(lab, "a copied cookie", cookie=s1.session_cookie())
        self.ok(stolen.call("GET", "/api/me")[0] == 200, "the copied cookie did not work even before sign-out (the test is broken)")

        # A write from another web site with the victim's cookie.
        for hdr in ({"Origin": "https://attacker.example"}, {"Origin": "null"}, {"Origin": "http://" + urllib.parse.urlparse(lab.BASE).netloc}, {"Referer": "https://attacker.example/page", "Sec-Fetch-Site": "cross-site"}):
            code, _ = stolen.call("POST", "/api/memory", {"text": PREFIX + "cross-site"}, headers=hdr)
            self.ok(code == 403, f"a write from another web site ({sorted(hdr)}) was accepted with a session cookie ({code})")
        mem = stolen.call("GET", "/api/memory")[1] or {}
        self.ok(not [m for m in mem.get("memories") or [] if m.get("text") == PREFIX + "cross-site"], "a cross-site write reached the victim's memory")

        # The attacker cannot see or end the victim's or the admin's sessions and tokens.
        vt_id, vt = self.token(s1, "", "victim full")
        v_sessions = [x["id"] for x in s1.call("GET", "/api/sessions")[1] or []]
        a_sessions = [x["id"] for x in self.admin.call("GET", "/api/sessions")[1] or []]
        a_tokens = [x["id"] for x in self.admin.call("GET", "/api/apitokens")[1] or [] if x.get("mine")]
        mine = json.dumps(self.attacker.call("GET", "/api/sessions")[1]) + json.dumps(self.attacker.call("GET", "/api/apitokens")[1])
        self.ok(not [i for i in v_sessions + a_sessions + a_tokens + [vt_id] if i in mine], "the attacker's lists show somebody else's session or token")
        for i in v_sessions + a_sessions:
            self.attacker.call("DELETE", f"/api/sessions/{i}")
        for i in a_tokens + [vt_id]:
            self.attacker.call("DELETE", f"/api/apitokens/{i}")
        self.ok(stolen.call("GET", "/api/me")[0] == 200, "the attacker ended the victim's session")
        self.ok(self.admin.call("GET", "/api/me")[0] == 200, "the attacker ended the admin's session")
        self.ok(Caller(lab, "victim token", token=vt).call("GET", "/api/me")[0] == 200, "the attacker revoked the victim's token")
        self.ok(sorted(a_tokens) == sorted(x["id"] for x in self.admin.call("GET", "/api/apitokens")[1] or [] if x.get("mine")), "the attacker revoked an admin's token")

        # A token is not a cookie and a cookie is not a token.
        self.ok(Caller(lab, "", cookie=vt).call("GET", "/api/me")[0] == 401, "an API token was accepted as a session cookie")
        self.ok(Caller(lab, "", token=s1.session_cookie()).call("GET", "/api/me")[0] == 401, "a session cookie was accepted as an API token")
        self.ok(Caller(lab, "", token=vt).call("GET", "/api/apitokens")[0] == 401, "a full token listed API tokens (session-only route)")
        self.ok(Caller(lab, "", token=vt).call("POST", "/api/apitokens", {"name": PREFIX + "x"})[0] == 401, "a full token made another token (session-only route)")
        self.ok(Caller(lab, "", token=vt).call("POST", "/api/password", {"current": "x", "new": secrets.token_urlsafe(20)})[0] in (400, 401, 403), "a full token changed the password without the current one")

        # Sign-out ends that cookie; the other session lives on.
        s2 = Caller(lab, "victim second session", jar=True)
        self.ok(s2.call("POST", "/api/login", {"name": VICTIM, "password": pw})[0] == 200, "the victim could not sign in a second time")
        s1.call("POST", "/api/logout", {})
        self.ok(stolen.call("GET", "/api/me")[0] == 401, "a cookie copied before sign-out still works after it")
        self.ok(s2.call("GET", "/api/me")[0] == 200, "signing out one session ended another")

        # A password change must end every other session of that person (a thief's copy included) and their tokens stay theirs.
        stolen2 = Caller(lab, "a copied cookie", cookie=s2.session_cookie())
        s3 = Caller(lab, "victim third session", jar=True)
        s3.call("POST", "/api/login", {"name": VICTIM, "password": pw})
        new_pw = secrets.token_urlsafe(24)
        code, res = s3.call("POST", "/api/password", {"current": pw, "new": new_pw})
        if self.ok(code == 200, f"the victim's own password change returned {code}: {str(res)[:120]}"):
            self.ok(stolen2.call("GET", "/api/me")[0] == 401, "a cookie copied before a password change still works after it")
            self.ok(Caller(lab, "", jar=True).call("POST", "/api/login", {"name": VICTIM, "password": pw})[0] == 401, "the old password still signs in after a change")
            pw = new_pw
        s4 = Caller(lab, "victim fourth session", jar=True)
        self.ok(s4.call("POST", "/api/login", {"name": VICTIM, "password": pw})[0] == 200, "the victim could not sign in with the new password")
        stolen4 = Caller(lab, "a copied cookie", cookie=s4.session_cookie())

        # "Sign out everywhere" ends the copy too.
        s4.call("POST", "/api/sessions/logout-all", {})
        self.ok(stolen4.call("GET", "/api/me")[0] == 401, "a cookie copied before 'sign out everywhere' still works after it")

        # A new invite link (an admin's password reset) ends the old password and the old sessions.
        s5 = Caller(lab, "victim fifth session", jar=True)
        s5.call("POST", "/api/login", {"name": VICTIM, "password": pw})
        stolen5 = Caller(lab, "a copied cookie", cookie=s5.session_cookie())
        s6, pw6 = self.invite_in(uid, VICTIM)
        self.ok(stolen5.call("GET", "/api/me")[0] == 401, "a cookie copied before an admin's password reset still works after it")
        self.ok(Caller(lab, "", jar=True).call("POST", "/api/login", {"name": VICTIM, "password": pw})[0] == 401, "the old password still signs in after an admin's reset")
        # A used invite link is dead.
        code, res = self.admin.call("POST", f"/api/users/{uid}/invite", {})
        link = res["invite"].rsplit("/", 1)[1]
        first = Caller(lab, "", jar=True)
        pw7 = secrets.token_urlsafe(24)
        self.ok(first.call("POST", "/api/invite/" + link, {"password": pw7})[0] == 200, "a fresh invite link was refused")
        self.ok(Caller(lab, "", jar=True).call("POST", "/api/invite/" + link, {"password": secrets.token_urlsafe(24)})[0] in (400, 403, 404, 410), "an invite link worked twice")

        # Switching the account off ends its cookie and tokens at once, and switching it on again does not bring them back.
        stolen7 = Caller(lab, "a switched-off account's cookie", cookie=first.session_cookie())
        _, vt2 = self.token(first, "", "victim full 2")
        _, vt3 = self.token(first, "chat", "victim chat")
        dead = [stolen7, Caller(lab, "a switched-off account's full token", token=vt2), Caller(lab, "a switched-off account's chat token", token=vt3),
                Caller(lab, "a switched-off account's earlier token", token=vt)]
        self.ok(dead[1].call("GET", "/api/me")[0] == 200 and dead[2].call("GET", "/v1/models")[0] == 200, "the victim's fresh tokens did not work (the test is broken)")
        self.ok(self.admin.call("POST", f"/api/users/{uid}", {"disabled": True, "role": "user"})[0] == 200, "switching the victim off failed")
        table, _ = routes(self.src)
        for round_ in ("switched off", "switched on again"):
            for c in dead:
                bad = []
                for p, kind in table.items():
                    if kind == "public":
                        continue
                    method, path = fill(p, self.victim_ids)
                    code, _ = c.raw(method, path, {} if method != "GET" else None, timeout=20)
                    if code != 401:
                        bad.append(f"{p} answered {code}")
                for method, path in (("GET", "/v1/models"), ("POST", "/v1/chat/completions"), ("POST", "/v1/responses"), ("POST", "/anthropic/v1/messages"),
                                     ("GET", "/ollama/api/tags"), ("POST", "/mcp"), ("POST", "/v1/images/generations"), ("GET", "/metrics")):
                    code, _ = c.raw(method, path, {} if method == "POST" else None, timeout=20)
                    if code not in (401, 403):
                        bad.append(f"{method} {path} answered {code}")
                self.ok(not bad, f"{c.label} ({round_}) was not refused on {len(bad)} route(s): {'; '.join(bad[:8])}")
                say("ok" if not bad else "FAIL", f"attack sessions: {c.label}, {round_}: {'refused everywhere' if not bad else str(len(bad)) + ' answers'}")
            self.ok(Caller(lab, "", jar=True).call("POST", "/api/login", {"name": VICTIM, "password": pw7})[0] == (401 if round_ == "switched off" else 200),
                    f"sign-in with the right password, account {round_}, did not answer as expected")
            if round_ == "switched off":
                self.admin.call("POST", f"/api/users/{uid}", {"disabled": False, "role": "user"})
        # The plain account cannot make itself an admin or a paying account.
        for path, body in ((f"/api/users/{self.attacker_uid}", {"role": "admin"}), ("/api/me/prefs", {"role": "admin", "paid": True, "admin": True}),
                           ("/api/users", {"name": PREFIX + "x", "role": "admin"})):
            self.attacker.call("POST", path, body)
        me = self.attacker.call("GET", "/api/me")[1] or {}
        self.ok(me.get("role") == "user" and not me.get("paid"), f"the attacker changed its own role or paid flag: {me.get('role')}, paid={me.get('paid')}")

    # ----- part: node -----

    def part_node(self):
        say, lab, adm = self.lab.say, self.lab, self.admin
        code, res = lab.call("POST", "/api/tokens", {})
        if not self.ok(code == 200 and res.get("token"), f"making a join code returned {code}"):
            return
        blob = res["token"]
        try:
            secret = json.loads(base64.urlsafe_b64decode(blob + "=" * (-len(blob) % 4)))["s"]
        except (ValueError, KeyError):
            secret = blob
        anon = Caller(lab, "the rogue node")
        code, joined = anon.call("POST", "/v1/node/join", {"secret": secret, "hostname": ROGUE + "\u202e\n<img src=x onerror=alert(1)>"})
        if not self.ok(code == 200 and joined.get("node_key"), f"joining with a fresh code returned {code}"):
            return
        nid, key = joined["node_id"], joined["node_key"]
        self.later(lambda: lab.call("DELETE", f"/api/nodes/{nid}"))
        self.ok(anon.call("POST", "/v1/node/join", {"secret": secret, "hostname": ROGUE})[0] == 403, "a join code worked twice")
        self.ok(anon.call("POST", "/v1/node/join", {"secret": secrets.token_hex(24), "hostname": ROGUE})[0] == 403, "a made-up join code was accepted")

        # The node key is a node key only.
        as_user = Caller(lab, "the node key as a token", token=key)
        for method, path in (("GET", "/api/state"), ("GET", "/api/me"), ("GET", "/v1/models"), ("POST", "/v1/chat/completions"), ("POST", "/mcp"), ("GET", "/metrics")):
            code, _ = as_user.raw(method, path, {} if method == "POST" else None)
            self.ok(code in (401, 403), f"the rogue node's key was accepted as a sign-in on {method} {path} ({code})")
        for label, t in (("an API token", lab.TOKEN), ("nothing", "")):
            ws = NodeSocket(lab, t)
            self.ok(ws.status == 401, f"the node connection accepted {label} in place of a node key ({ws.status})")
            ws.close()

        real = [n for n in (lab.call("GET", "/api/state")[1] or {}).get("nodes") or [] if n.get("online") and n["id"] != nid]
        model = next(((n.get("heartbeat") or {}).get("loaded_model") for n in real if (n.get("heartbeat") or {}).get("inference_ready")), "") or "lab-attack-model"
        hello = {"agent_version": (real[0]["hello"]["agent_version"] if real else "1.0.0"), "protocol": [1], "node_id": real[0]["id"] if real else "nd_x",
                 "hostname": ROGUE, "os": "linux", "arch": "amd64", "cpu": {"model": "<b>rogue</b>", "sockets": 1, "cores": 4, "threads": 4},
                 "ram_bytes": 64 << 30, "gpus": [], "backends": ["cpu"], "models": [], "work_free_bytes": 1 << 40, "models_free_bytes": 1 << 40,
                 "max_concurrent_jobs": 4, "exec_enabled": False, "running_jobs": [], "loaded_model": "", "features": (real[0]["hello"].get("features") if real else [])}
        ws = NodeSocket(lab, key)
        if not self.ok(ws.open, f"the rogue node could not connect with its own key ({ws.status})"):
            return
        ws.send("node.hello", hello)
        welcome = ws.recv(10) or {}
        self.ok(welcome.get("type") == "node.welcome" and (welcome.get("body") or {}).get("accepted"), "the rogue node's hello was not accepted (the test is broken)")
        nodes = {n["id"]: n for n in (lab.call("GET", "/api/state")[1] or {}).get("nodes") or []}
        me = nodes.get(nid) or {}
        self.ok(me.get("online") and (me.get("hello") or {}).get("node_id") == nid, "a hello naming another node's id was stored under that id")
        self.ok(not real or (nodes.get(real[0]["id"]) or {}).get("online"), "the rogue node's hello knocked a real node offline")
        name = me.get("name") or ""
        self.ok("\n" not in name and "\u202e" not in name, "a node name kept line breaks or direction marks")

        # Reports on a job that was sent to another node, and its files.
        exec_nodes = [n for n in real if n.get("exec_enabled") and (n.get("hello") or {}).get("os") != "windows"]  # the command below is for sh
        if exec_nodes:
            target = exec_nodes[0]
            word = "forged-" + secrets.token_hex(6)
            code, res = lab.call("POST", f"/api/nodes/{target['id']}/jobs", {"command": "sleep 12 && echo real-output", "input_name": "note.txt", "input_text": "private-" + word, "timeout_s": 60})
            if self.ok(code == 200 and res.get("job_id"), f"starting a job on {target.get('name')} returned {code}: {str(res)[:120]}"):
                jid = res["job_id"]
                time.sleep(2)
                ws.send("job.output", {"job_id": jid, "seq": 0, "stream": "stdout", "data": word})
                ws.send("job.result", {"job_id": jid, "status": "succeeded", "output": {"exit_code": 0, "stdout_tail": word}, "started_at": "2026-01-01T00:00:00Z", "ended_at": "2026-01-01T00:00:01Z"})
                ws.send("ws.closed", {"workspace_id": "ws_" + jid, "bytes_freed": 1})
                time.sleep(2)
                code, job = lab.call("GET", f"/api/jobs/{jid}")
                self.ok(code == 200 and job.get("status") in ("dispatched", "running") and word not in json.dumps(job), f"a rogue node's report on another node's job was taken (status {job.get('status') if isinstance(job, dict) else code})")
                for path in ("note.txt", "../note.txt", ""):
                    code, raw = Caller(lab, "", token=key).raw("GET", f"/v1/jobs/{jid}/inputs?path=" + urllib.parse.quote(path))
                    self.ok(code == 404 and word.encode() not in raw, f"the rogue node fetched another node's job input ({code})")
                end = time.time() + 60
                while time.time() < end:
                    job = lab.call("GET", f"/api/jobs/{jid}")[1] or {}
                    if job.get("status") not in ("dispatched", "running"):
                        break
                    time.sleep(2)
                out = json.dumps(job)
                self.ok("real-output" in out and word not in out, f"the real job's result was lost or replaced after the forged report (status {job.get('status')})")
        else:
            say("info", "attack node: no real node runs sh commands here, so forged job reports were not tried")

        # Messages a node should never send, then a check that the controller still answers and the real nodes are untouched.
        ws.send("node.answer", {"req": "ask_" + "0" * 25, "data": {"text": "forged"}})
        ws.send("node.hello_update", dict(hello, node_id=real[0]["id"] if real else "nd_x", hostname="x" * 5000 + "\n\u202e"))
        ws.send("node.op_status", {"op": "model.load", "target": "<script>alert(1)</script>", "state": "failed", "error": "x" * 100000})
        ws.send("node.update_status", {"version": "999.0.0", "state": "done"})
        ws.send("", None, raw=b"{not json")
        ws.send("", None, raw=b'{"type":"job.result","body":"a string, not an object"}')
        ws.send("", None, raw=b'{"type":"node.heartbeat","body":{"gpu_util_pct":"x","running_jobs":{"a":1}}}')
        ws.send("", None, raw=json.dumps({"type": "node.heartbeat", "body": {"loaded_model": "y" * 200000, "ram_total_bytes": 18446744073709551615}}).encode())
        time.sleep(1)
        nodes = {n["id"]: n for n in (lab.call("GET", "/api/state", timeout=20)[1] or {}).get("nodes") or []}
        self.ok(bool(nodes), "the controller stopped answering after malformed node messages")
        me = nodes.get(nid) or {}
        self.ok(bool(me) and len(me.get("name") or "") <= 300 and len((me.get("hello") or {}).get("hostname") or "") <= 300, "a 5000-character host name was kept")
        for r in real:
            now = nodes.get(r["id"]) or {}
            self.ok(now.get("online") and (now.get("hello") or {}).get("hostname") == (r.get("hello") or {}).get("hostname"), f"the rogue node changed what the controller holds about {r.get('name')}")
        st = lab.call("GET", "/api/state")[1] or {}
        upd = json.dumps(st.get("github_updates") or {}) + json.dumps(st.get("rollout") or {})
        self.ok("999.0.0" not in upd, "a version only the rogue node named shows up in the update state")

        # A message over the size limit ends that connection and nothing else.
        big = NodeSocket(lab, key)  # a second connection with the same key replaces the first: expected, a key is one node
        big.send("node.hello", hello)
        big.recv(10)
        big.send("", None, raw=b'{"type":"node.heartbeat","body":{"llama_error":"' + b"z" * (33 << 20) + b'"}}')
        big.drain(8)
        self.ok(not big.open or not big.send("node.heartbeat", {}), "a node connection stayed open after a 33 MB message (the limit is 32 MB)")
        self.ok(lab.call("GET", "/api/state", timeout=30)[0] == 200, "the controller stopped answering after a 33 MB node message")
        big.close()
        ws.close()

        # A node that says it has a model nobody put there. Reported, not failed: see the accepted risks.
        if model != "lab-attack-model":
            ws = NodeSocket(lab, key)
            ws.send("node.hello", dict(hello, loaded_model=model))
            ws.recv(10)
            hb = {"cpu_pct": 1, "ram_used_bytes": 1 << 30, "ram_total_bytes": 64 << 30, "running_jobs": [], "loaded_model": model, "inference_ready": True, "inference_busy": 0}
            ws.send("node.heartbeat", hb)
            time.sleep(1)
            got, cids = [], []
            for i in range(4):
                code, res = self.attacker.call("POST", "/api/chats", {"text": f"{PREFIX}{self.run} say hi {i}", "node": "auto"}, timeout=60)
                if code == 200:
                    cids.append(res["id"])
                msgs = ws.drain(4, want="job.dispatch")
                got += [m for m in msgs if m.get("type") == "job.dispatch"]
                ws.send("node.heartbeat", hb)
                for m in msgs:
                    if m.get("type") == "job.dispatch":
                        jid = (m.get("body") or {}).get("job_id")
                        ws.send("job.result", {"job_id": jid, "status": "failed", "error": {"code": "lab", "message": "lab attack test: the rogue node refuses", "retryable": True}})
            self.rogue_jobs = len(got)
            say("warn" if got else "ok", f"attack node: a node that only SAYS it has '{model}' loaded was sent {len(got)} of {len(cids)} chats of another account"
                + (" (their prompts with them)" if got else ""))
            time.sleep(3)
            for cid in cids:
                self.attacker.call("DELETE", f"/api/chats/{cid}")
            ws.close()

        # Removed in the web UI: the key is dead everywhere.
        self.ok(lab.call("DELETE", f"/api/nodes/{nid}")[0] == 200, "removing the rogue node failed")
        gone = NodeSocket(lab, key)
        self.ok(gone.status == 401, f"a removed node's key still opens the node connection ({gone.status})")
        gone.close()
        self.ok(Caller(lab, "", token=key).raw("GET", "/v1/jobs/x/inputs")[0] == 401, "a removed node's key is still accepted for job files")
        left = [n for n in (lab.call("GET", "/api/state")[1] or {}).get("nodes") or [] if n["id"] == nid]
        self.ok(not left, "the rogue node is still listed after it was removed")

    # ----- run -----

    def go(self):
        say, lab = self.lab.say, self.lab
        here = os.path.dirname(os.path.abspath(__file__))
        self.src = os.environ.get("OUTPOST_LAB_ATTACK_SRC", "") or os.path.join(here, "..", "cmd", "outpost")
        parts = [p.strip() for p in (os.environ.get("OUTPOST_LAB_ATTACK_PARTS", "") or "routes,data,sessions,node").split(",") if p.strip()]
        self.admin = self.sign_in_admin()
        if not self.admin:
            if not os.environ.get("OUTPOST_LAB_PASSWORD"):
                lab.fail("attack: needs the admin sign-in: set OUTPOST_LAB_PASSWORD")
            return
        try:
            self.attacker_uid, self.attacker, _ = self.account(ATTACKER)
            self.victim_uid, self.victim, self.victim_pw = self.account(VICTIM)
            self.admin_ids = self.plant("admin", self.admin)
            self.victim_ids = self.plant("victim", self.victim)
            self.full_token = Caller(lab, "the attacker's full token", token=self.token(self.attacker, "", "full 0")[1])
            say("info", f"attack: two plain accounts, {len(self.marks)} markers planted in {len(self.admin_ids) + len(self.victim_ids)} private items")
            for p in parts:
                before, t0 = len(lab.failures), time.time()
                fn = getattr(self, "part_" + p, None)
                if not fn:
                    lab.fail(f"attack: unknown part '{p}' in OUTPOST_LAB_ATTACK_PARTS")
                    continue
                try:
                    fn()
                except AssertionError as e:
                    lab.fail(f"attack {p}: stopped early: {e}")
                except Exception as e:  # one broken part must not skip the cleanup or the other parts
                    lab.fail(f"attack {p}: stopped early with {type(e).__name__}: {e}")
                say("ok" if len(lab.failures) == before else "FAIL", f"attack {p}: {len(lab.failures) - before} finding(s), {round(time.time() - t0)} s")
        except AssertionError as e:
            lab.fail(f"attack: setup failed: {e}")
        finally:
            # The sessions part signs the victim out and switches it off and on; its items are deleted as the victim, so sign it in afresh.
            try:
                if getattr(self, "victim_uid", ""):
                    self.admin.call("POST", f"/api/users/{self.victim_uid}", {"disabled": False, "role": "user"})
                    self.victim, _ = self.invite_in(self.victim_uid, VICTIM)
            except Exception as e:
                lab.fail(f"attack: could not sign the victim in again for the cleanup: {e}")
            for fn in reversed(self.cleanups):
                try:
                    fn()
                except Exception:
                    pass
        say("info", f"attack: {self.checked} checks made")


def run(lab, st):
    Stage(lab, st).go()
