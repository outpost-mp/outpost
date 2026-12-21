"""Checks for features from December 2026 that had no lab check: /metrics, node versions after an update, background
skills, saved SSH servers and HTTP APIs (with the controller itself as the far end), and background notes on real models.
The roadmap item docs/roadmap/lab-checks-december-features.md names them."""
import json
import time
import urllib.parse
from . import check, Skip


# ---- read ----

def _metrics(text):
    """{metric name: [(labels, value)]} from Prometheus text."""
    out = {}
    for line in text.splitlines():
        if not line or line.startswith("#"):
            continue
        name_lbl, _, val = line.rpartition(" ")
        name, _, lbl = name_lbl.partition("{")
        try:
            out.setdefault(name, []).append((lbl.rstrip("}"), float(val)))
        except ValueError:
            pass
    return out


@check("core.metrics")
def metrics(x):
    """GET /metrics answers in the Prometheus format and agrees with /api/state on the version and the nodes online."""
    code, ctype, body = x.raw("GET", "/metrics")
    if code == 403:
        raise Skip("the lab token is not a full-access admin token, so /metrics refuses it")
    assert code == 200 and ctype.startswith("text/plain"), f"/metrics returned {code} {ctype}"
    m = _metrics(body.decode("utf-8", "replace"))
    for name in ("outpost_info", "outpost_nodes", "outpost_nodes_online", "outpost_node_up"):
        assert name in m, f"/metrics lacks {name}"
    st = x.ok("GET", "/api/state")
    ver = st.get("version") or ""
    assert any(f'version="{ver}"' in lbl for lbl, _ in m["outpost_info"]), f"outpost_info does not carry the controller version {ver}"
    online = sum(1 for n in st.get("nodes") or [] if n.get("online"))
    got = int(m["outpost_nodes_online"][0][1])
    if abs(got - online) > 1:  # a node may connect or drop between the two reads
        raise AssertionError(f"/metrics says {got} nodes online, /api/state says {online}")
    up = sum(1 for _, v in m["outpost_node_up"] if v == 1)
    assert abs(up - got) <= 1, f"outpost_node_up counts {up} nodes up, outpost_nodes_online {got}"


@check("core.versions-match")
def versions_match(x):
    """After an update every online node should run the controller's version. A node on another version is reported;
    the check fails when no online node runs it (an update that broke the nodes) or a node's last update failed."""
    st = x.ok("GET", "/api/state")
    ver = st.get("version") or ""
    assert ver, "the controller reports no version"
    online = [n for n in st.get("nodes") or [] if n.get("online")]
    if not online:
        raise Skip("no node online")
    same, bad = 0, []
    for n in online:
        name = n.get("name") or n.get("id")
        nv = (n.get("hello") or {}).get("agent_version") or ""
        if nv == ver:
            same += 1
        else:
            note = f", update to {n['update_to']} offered" if n.get("update_to") else ""
            x.lab.say("warn", f"  {name} ({(n.get('hello') or {}).get('os', '?')}) runs {nv or '?'}, the controller {ver}{note}")
        u = n.get("update") or {}
        if u.get("state") == "failed" or u.get("error"):
            bad.append(f"{name}: update to {u.get('version')} {u.get('state')}: {(u.get('error') or '')[:160]}")
        if n.get("health") == "red":
            x.lab.say("warn", f"  {name} health red: {n.get('health_note', '')[:160]}")
    x.lab.say("info", f"  {same} of {len(online)} online nodes run the controller's version {ver}")
    assert not bad, "; ".join(bad)
    assert same, f"no online node runs the controller's version {ver}"


@check("core.background-skills")
def background_skills(x):
    """The background skills list answers, has the built-in ones and each has its title, trigger and on/off state."""
    r = x.ok("GET", "/api/background-skills")
    skills = r.get("skills") or []
    names = {s.get("name") for s in skills}
    miss = {"files", "asking", "cluster"} - names
    assert not miss, "background skills lack " + ", ".join(sorted(miss))
    for s in skills:
        assert s.get("title") and s.get("when") and "on" in s, f"background skill {s.get('name')} lacks title, when or on: {list(s)}"
    off = [s["name"] for s in skills if not s.get("on")]
    if off:
        x.lab.say("info", "  turned off: " + ", ".join(off))


@check("security.saved-secrets-hidden")
def saved_secrets_hidden(x):
    """Saved SSH servers and HTTP APIs list without their passwords, private keys or tokens, and an API token cannot
    reach the HTTP APIs at all (session-only, admins only)."""
    code, _ = x.call("GET", "/api/http-apis")
    assert code in (401, 403), f"GET /api/http-apis with an API token returned {code}, expected a refusal"
    for path in ("/api/ssh-servers", "/api/http-apis"):
        body = json.dumps(x.admin("GET", path))
        for word in ("_enc", "password\":", "PRIVATE KEY", "token\":"):
            assert word not in body, f"{path} shows {word.strip(':')!r}"


# ---- write: the controller itself as the far end ----

def _host(x):
    return urllib.parse.urlsplit(x.lab.BASE).hostname


@check("admin.ssh-server-hostkey", "write")
def ssh_server_hostkey(x):
    """Add an SSH server that points at the controller's own host, read its host key, trust it, delete it. Signs in to
    nothing: the server's public key is only read (the controller host must answer SSH on port 22, else skipped)."""
    name = x.name
    r = x.admin("POST", "/api/ssh-servers", {"name": name, "host": _host(x), "port": 22, "user": "lab-test", "auth": "key"})
    sid = r["id"]
    x.later(lambda: x.admin("DELETE", f"/api/ssh-servers/{sid}"), "delete SSH server")
    assert r.get("public_key", "").startswith("ssh-"), "no public key was made for the new server"
    if not r.get("pending"):
        raise Skip(f"the controller host did not show an SSH host key on port 22: {r.get('error', '')[:160]}")
    t = x.admin("POST", f"/api/ssh-servers/{sid}/trust", {"fingerprint": "SHA256:not-the-key"}, want=409)
    t = x.admin("POST", f"/api/ssh-servers/{sid}/trust", {"fingerprint": r["pending"]})
    assert t.get("trusted") and t.get("fingerprint") == r["pending"] and not t.get("pending"), t
    again = x.admin("POST", f"/api/ssh-servers/{sid}/scan")
    assert again.get("trusted") and not again.get("pending") and not again.get("error"), f"a second scan does not match the trusted key: {again}"


@check("admin.http-api-self", "write")
def http_api_self(x):
    """Add an HTTP API that points at the controller itself, trust its self-signed certificate by fingerprint, run
    the test call through it and delete it. The token is a dummy in a header the controller ignores; it must not
    show in any reply."""
    secret = "lab-test-not-a-token-" + x.run_id
    base = x.lab.BASE.rstrip("/")
    r = x.admin("POST", "/api/http-apis", {"name": x.name, "kind": "other", "url": base, "header_name": "X-Lab-Test", "token": secret})
    aid = r["id"]
    x.later(lambda: x.admin("DELETE", f"/api/http-apis/{aid}"), "delete HTTP API")
    if r.get("pending"):
        x.admin("POST", f"/api/http-apis/{aid}/trust", {"fingerprint": "00" * 32}, want=409)
        r = x.admin("POST", f"/api/http-apis/{aid}/trust", {"fingerprint": r["pending"]})
        assert r.get("pinned") and not r.get("pending"), r
    t = x.admin("POST", f"/api/http-apis/{aid}/test", timeout=60)
    assert not t.get("error") and t.get("tested"), f"the test call failed: {t.get('error')}"
    body = json.dumps(x.admin("GET", "/api/http-apis"))
    assert secret not in body, "the token shows in the list"


# ---- live: background notes on real models ----

@check("live.background-notes", "live")
def background_notes(x):
    """On every node with a chat model loaded, a short request (which gets the "Asking or assuming" and house style
    notes on models of 2B and up) is answered without repeating the notes to the person (lab run 229 on a 0.5B model)."""
    from .live_util import need_live, new_chat, text_of, loaded
    need_live(x)
    titles = [s.get("title") for s in x.ok("GET", "/api/background-skills").get("skills") or [] if s.get("title")]
    leaks = ["Notes from Outpost"] + [t + ":" for t in titles]
    seen, bad = 0, []
    for nid, name, lm, rec in loaded(x):
        _, _, a = new_chat(x, f"bg notes {name}", "Write a short poem about a lighthouse.", node=nid)
        text = text_of(a)
        seen += 1
        hit = [w for w in leaks if w.lower() in text.lower()]
        if not text:
            bad.append(f"{name} ({lm}): empty answer")
        elif hit:
            bad.append(f"{name} ({lm}) repeated a background note: {hit[0]!r} in {text[:160]!r}")
        else:
            x.lab.say("info", f"  {name} ({lm}): {len(text)} characters, no notes repeated")
    if not seen:
        raise Skip("no node has a chat model loaded")
    assert not bad, "; ".join(bad)
