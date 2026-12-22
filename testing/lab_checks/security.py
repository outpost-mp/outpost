"""Security checks for the 2026-12 review fixes (docs/roadmap/lab-security-checks.md).
llama-needs-key runs one read-only probe command on a node and exec-nodes-report only reads, so both are safe on the nightly schedule (read tier);
open-exec-switch flips one setting and puts it back (write tier)."""
from . import check, Skip

PROBE = '''import re, sys, urllib.request, urllib.error
ports = set()
for f in ("/proc/net/tcp",):
    try:
        for line in open(f).read().splitlines()[1:]:
            p = line.split()
            if p[3] == "0A" and p[1].startswith("0100007F:"):
                ports.add(int(p[1].split(":")[1], 16))
    except OSError:
        pass
print("listeners", len(ports))
for port in sorted(ports):
    req = urllib.request.Request("http://127.0.0.1:%d/v1/chat/completions" % port, data=b'{"messages":[{"role":"user","content":"hi"}],"max_tokens":1}', headers={"Content-Type": "application/json"})
    try:
        code = urllib.request.urlopen(req, timeout=5).status
    except urllib.error.HTTPError as e:
        code = e.code
    except Exception:
        code = 0
    print("port", port, code)
'''


def _exec_nodes(x):
    return [n for n in x.online() if n.get("exec_enabled")]


@check("security.llama-needs-key")
def llama_needs_key(x):
    """A process on the node itself cannot use llama-server without the key (row 71)."""
    tested, notes = 0, []
    for n in _exec_nodes(x):
        hb = n.get("heartbeat") or {}
        if not (hb.get("loaded_model") and hb.get("inference_ready")):
            continue
        body = {"command": "python3 probe.py", "input_name": "probe.py", "input_text": PROBE, "timeout_s": 60}

        def start():
            code, res = x.call("POST", f"/api/nodes/{n['id']}/jobs", body)
            if code == 409 and "busy" in str(res):
                return None  # at its job limit: try again shortly
            assert code == 200, f"starting the probe returned {code}: {str(res)[:150]}"
            return res
        try:
            jid = x.wait("a free job slot on " + (n.get("name") or n["id"]), start, 90, 5)["job_id"]
        except AssertionError:
            notes.append(f"{n.get('name')} stayed busy")
            continue

        def done():
            j = x.ok("GET", f"/api/jobs/{jid}")
            return j if j.get("status") not in ("dispatched", "running") else None
        job = x.wait("probe job on " + (n.get("name") or n["id"]), done, 90, 2)
        out = (job.get("exec_output") or {}).get("stdout_tail", "")
        if "listeners" not in out:
            notes.append(f"python3 is not available on {n.get('name')}: {((job.get('exec_output') or {}).get('stderr_tail') or '')[:80]}")
            continue
        lines = [l.split() for l in out.splitlines() if l.startswith("port ")]
        bad = [l for l in lines if l[-1] == "200"]
        assert not bad, f"{n.get('name')}: a loopback service answered a chat call with no key: {bad}"
        # Only a refusal proves the model server was reached: in a sandbox without network every port reads 0.
        if any(l[-1] in ("401", "403") for l in lines):
            tested += 1
        else:
            notes.append(f"{n.get('name')}: the probe reached no model server (its sandbox may have no network): {out.strip()[:120]!r}")
    for note in notes:
        x.lab.say("info", "  " + note)
    if not tested:
        raise Skip("; ".join(notes) or "no exec node has a loaded model")


SOCKETS = '''import os, socket
seen = []
for p in ("/run/dbus/system_bus_socket", "/run/user/%d/bus" % os.getuid(), "/run/systemd/private", "/run/docker.sock"):
    s = socket.socket(socket.AF_UNIX)
    s.settimeout(5)
    try:
        s.connect(p)
        seen.append(p)
    except OSError:
        pass
print("reached", " ".join(seen) or "nothing")
try:
    print("dns", socket.getaddrinfo("github.com", 443)[0][4][0])
except OSError as e:
    print("dns failed:", e)
'''


def _probe(x, n, script):
    """Runs a small Python script as a command on a node and returns its output."""
    body = {"command": "python3 probe.py", "input_name": "probe.py", "input_text": script, "timeout_s": 60}

    def start():
        code, res = x.call("POST", f"/api/nodes/{n['id']}/jobs", body)
        if code == 409 and "busy" in str(res):
            return None  # at its job limit: try again shortly
        assert code == 200, f"starting the probe returned {code}: {str(res)[:150]}"
        return res
    jid = x.wait("a free job slot on " + (n.get("name") or n["id"]), start, 90, 5)["job_id"]

    def done():
        j = x.ok("GET", f"/api/jobs/{jid}")
        return j if j.get("status") not in ("dispatched", "running") else None
    out = x.wait("probe job on " + (n.get("name") or n["id"]), done, 90, 2).get("exec_output") or {}
    return out.get("stdout_tail") or "", out.get("stderr_tail") or ""


@check("security.sandbox-local-sockets")
def sandbox_local_sockets(x):
    """A sandboxed command cannot connect to the node's D-Bus or Docker sockets, and can still look up names."""
    tested, notes = 0, []
    for n in _exec_nodes(x):
        name, h = n.get("name") or n["id"], n.get("hello") or {}
        if h.get("os") != "linux" or h.get("sandbox") in ("", "off", None):
            continue
        if "sockets" not in (h.get("sandbox_layers") or []):
            notes.append(f"{name}: local sockets are not hidden here (layers: {', '.join(h.get('sandbox_layers') or [])})")
            continue
        out, err = _probe(x, n, SOCKETS)
        if "reached" not in out:
            notes.append(f"{name}: the probe did not run: {err[:120]}")
            continue
        assert "reached nothing" in out, f"{name}: a sandboxed command reached a local service: {out.strip()[:200]!r}"
        if "dns failed" in out:
            notes.append(f"{name}: names could not be looked up in the sandbox (expected only with strict, Local-only mode or no internet): {out.strip()[-120:]!r}")
        tested += 1
    for note in notes:
        x.lab.say("warn", "  " + note)
    if not tested:
        raise Skip("; ".join(notes) or "no online Linux node with a sandbox has exec enabled")


@check("security.open-exec-switch", "write")
def open_exec_switch(x):
    """The per-node 'everyone's commands' switch saves and reads back, then is put back (row 70)."""
    nodes = _exec_nodes(x)
    if not nodes:
        raise Skip("no online node has exec enabled")
    n = nodes[0]
    was = bool(n.get("open_exec"))
    try:
        x.ok("POST", f"/api/nodes/{n['id']}/settings", {"open_exec": not was})
        now = [m for m in x.ok("GET", "/api/state").get("nodes") or [] if m["id"] == n["id"]][0]
    finally:  # at once, not at the end of the stage: until then the node would take commands from every account
        x.ok("POST", f"/api/nodes/{n['id']}/settings", {"open_exec": was})
    assert bool(now.get("open_exec")) == (not was), now.get("open_exec")


@check("security.exec-nodes-report")
def exec_nodes_report(x):
    """Every exec node reports its sandbox. Nodes with no file sandbox (Windows, macOS) are admin-only unless opened (rows 70, 71)."""
    nodes = _exec_nodes(x)
    if not nodes:
        raise Skip("no online node has exec enabled")
    for n in nodes:
        h = n.get("hello") or {}
        name = n.get("name") or n["id"]
        if not h.get("sandbox"):
            x.lab.say("warn", f"{name}: runs an older Outpost that does not report its sandbox")
            continue
        confined = any(l.startswith("landlock") for l in (h.get("sandbox_layers") or []))
        if confined:
            continue
        state = "opened to everyone's commands" if n.get("open_exec") else "admin-only"
        x.lab.say("info", f"{name}: no file sandbox here ({h.get('sandbox')}), so plain users' commands are {state}")


def _plain_session(x):
    """Sign in as lab-test-user with a fresh random password (an invite link sets it), disabled again at the end.
    Returns a function (method, path) -> (status, json). Needs the admin sign-in (OUTPOST_LAB_PASSWORD)."""
    import json, secrets, urllib.request, urllib.error, http.cookiejar
    from .admin import USER
    code, raw = x.admin_raw("POST", "/api/users", {"name": USER, "role": "user"})
    if code == 409:  # left from an earlier run
        users = x.admin("GET", "/api/users")
        users = users.get("users", users) if isinstance(users, dict) else users
        uid = [u for u in users if u.get("name") == USER][0]["id"]
    else:
        assert code == 200, f"creating the test user returned {code}"
        uid = json.loads(raw)["user"]["id"]
    x.later(lambda: x.admin("POST", f"/api/users/{uid}", {"disabled": True, "role": "user"}), "disable the test user")
    x.admin("POST", f"/api/users/{uid}", {"disabled": False, "role": "user", "paid": False})
    inv = x.admin("POST", f"/api/users/{uid}/invite", {})["invite"]
    pw = secrets.token_urlsafe(18)
    opener = urllib.request.build_opener(urllib.request.HTTPSHandler(context=x.lab.CTX), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

    def call(method, path, body=None):
        req = urllib.request.Request(x.lab.BASE + path, data=None if body is None else json.dumps(body).encode(), method=method, headers={"Content-Type": "application/json"})
        try:
            with opener.open(req, timeout=60) as r:
                return r.status, json.loads(r.read() or b"null")
        except urllib.error.HTTPError as e:
            try:
                return e.code, json.loads(e.read() or b"null")
            except ValueError:
                return e.code, None
    code, res = call("POST", "/api/invite/" + inv.rsplit("/", 1)[1], {"password": pw})
    assert code == 200, f"accepting the invite returned {code}: {res}"
    code, res = call("GET", "/api/me")  # accepting the invite already signed this session in
    assert code == 200 and res.get("role") == "user", f"the test user session is not a plain account: {code} {res}"
    return call


@check("security.plain-user-render-nodes", "account")
def plain_user_render_nodes(x):
    """A plain account is offered only the 3D render nodes that confine files or were opened by an admin (rows 70, 73)."""
    admin_names = set(x.admin("GET", "/api/cad").get("render_nodes") or [])
    if not admin_names:
        raise Skip("no online exec node has OpenSCAD (install it from the Nodes page to test this)")
    call = _plain_session(x)
    code, res = call("GET", "/api/cad")
    assert code == 200, f"/api/cad as the test user returned {code}"
    plain_names = set(res.get("render_nodes") or [])
    seen = 0
    for n in x.ok("GET", "/api/state").get("nodes") or []:
        name = n.get("name") or n.get("id")
        if name not in admin_names:
            continue
        h = n.get("hello") or {}
        confined = h.get("sandbox") not in ("", "off", None) and any(l.startswith("landlock") for l in (h.get("sandbox_layers") or []))
        want = confined or bool(n.get("open_exec"))
        assert (name in plain_names) == want, f"{name}: plain user {'sees' if name in plain_names else 'does not see'} it, expected {'to' if want else 'not to'} (confined={confined}, open_exec={bool(n.get('open_exec'))})"
        seen += 1
    assert seen, "no OpenSCAD node could be matched to the node list"
