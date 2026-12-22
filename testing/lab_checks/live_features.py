"""Live tier, everything else: 3D models, past chats and memory, search, versions, commands, stash, projects and tasks,
web search, Internet for code, event triggers and chat caches."""
import json
import time
import uuid
from . import check, Skip
from .live_util import (new_chat, send, wait_answer, need_live, need_exec, expect, text_of, trail, has, set_setting, set_pref,
                        need_run, doc)


# ---- 3D models ----

def _cad_wait(x, cid, timeout=900):
    def test():
        m = x.ok("GET", f"/api/cad/{cid}")["model"]
        return m if m.get("status") in ("done", "failed", "stopped") else None
    m = x.wait("the 3D model", test, timeout, every=5)
    if m["status"] != "done":
        raise AssertionError(f"the 3D model {m['status']}: {m.get('error') or (m.get('log') or [''])[-1]}"[:300])
    return m


def _need_openscad(x):
    cad = x.ok("GET", "/api/cad")
    if not cad.get("render_nodes"):
        raise Skip("no node can render 3D models (OpenSCAD): " + (cad.get("note") or "")[:120])


def _stl(x, cid):
    code, _, body = x.raw("GET", f"/api/cad/{cid}/model.stl")
    assert code == 200 and len(body) > 84, f"model.stl: {code}, {len(body)} bytes"
    return body


@check("live.cad-make", "live")
def cad_make(x):
    need_live(x)
    _need_openscad(x)
    code, res = x.call("POST", "/api/cad", {"prompt": f"{x.name}: a 40 mm cube with a 10 mm round hole straight through the middle, top to bottom"})
    if code == 409:
        raise Skip(str((res or {}).get("error"))[:160])
    assert code == 201, f"POST /api/cad returned {code}: {str(res)[:200]}"
    cid = res["model"]["id"]
    x.later(lambda: x.call("DELETE", f"/api/cad/{cid}"), "delete 3D model")
    m = _cad_wait(x, cid)
    sz = m.get("size") or [0, 0, 0]
    assert all(36 <= v <= 44 for v in sz), f"the model is {sz} mm, want about 40 x 40 x 40"
    assert (m.get("tris") or 0) > 12, f"only {m.get('tris')} triangles: no hole?"
    x.state["live_cad"] = (cid, _stl(x, cid), m.get("version"))


@check("live.cad-edit", "live")
def cad_edit(x):
    if "live_cad" not in x.state:
        raise Skip("live.cad-make did not make a model")
    cid, first, ver = x.state["live_cad"]
    x.ok("POST", f"/api/cad/{cid}/ask", {"text": "Make the hole 20 mm wide instead. Keep the cube 40 mm."}, want=202)
    time.sleep(3)
    m = _cad_wait(x, cid)
    assert m.get("version") != ver, "the model's version did not change"
    second = _stl(x, cid)
    assert second != first, "the STL did not change"
    sz = m.get("size") or [0, 0, 0]
    assert all(36 <= v <= 44 for v in sz), f"the outer size changed to {sz} mm"


# ---- past chats, memory, search ----

def _code():
    return uuid.uuid4().hex[:4].upper() + "-QUILL"


@check("live.recall-chats", "live")
def recall_chats(x):
    need_live(x)
    set_pref(x, "chat_recall", True)
    set_setting(x, "chat_cluster_tools", True)
    code = _code()
    new_chat(x, "recall source", f"Please note for later: my storage unit number is {code}. Just reply: noted.")
    _, _, a = new_chat(x, "recall ask", "Look through my past chats: what is my storage unit number?")
    assert "past chat" in trail(a).lower() or "search" in trail(a).lower(), f"no past-chat search under the answer (trail: {trail(a)[:200]})"
    expect(a, code.lower())


@check("live.recall-memory", "live")
def recall_memory(x):
    need_live(x)
    set_setting(x, "memory_on", True)
    r = x.ok("POST", "/api/memory", {"text": f"{x.name}: the owner's favourite tea is lapsang souchong"})
    mid = r.get("id") or (r.get("memory") or {}).get("id")
    x.later(lambda: x.call("DELETE", f"/api/memory/{mid}"), "delete memory")
    try:
        _, _, a = new_chat(x, "memory", "What is my favourite tea? Answer in a few words.")
    finally:
        # Gone before the next check: a memory left until the end of the stage rode along in every later chat of
        # the admin (and not of the plain account), so the two were not tested alike.
        x.call("DELETE", f"/api/memory/{mid}")
    expect(a, "lapsang")


@check("live.search", "live")
def search(x):
    need_live(x)
    code = _code()
    cid, _, _ = new_chat(x, "search", f"The ferry ticket reference is {code}. Reply with: ok.")
    hits = x.ok("GET", f"/api/search?q={code}")
    assert any(h.get("id") == cid for h in hits), f"search for {code} did not find the chat: {hits[:3]}"


# ---- other chat features ----

@check("live.versions", "live")
def versions(x):
    need_live(x)
    cid, ch, a = new_chat(x, "versions", "Name one fruit. One word.")
    x.ok("POST", f"/api/chats/{cid}/regenerate", {"msg_id": a["id"]})
    ch, a2 = wait_answer(x, cid, 0)
    assert (a2.get("alts") or []) or a2.get("ver"), "regenerate made no second version"
    user = ch["messages"][0]
    x.ok("POST", f"/api/chats/{cid}/edit", {"msg_id": user["id"], "text": "Name one vegetable. One word."})
    ch, a3 = wait_answer(x, cid, 0)
    assert ch["messages"][0]["text"].startswith("Name one vegetable"), "the edit did not replace the question"
    b = x.ok("POST", f"/api/chats/{cid}/branch", {"msg_id": a3["id"]})["id"]
    x.later(lambda: x.call("DELETE", f"/api/chats/{b}"), "delete branch")
    x.call("POST", f"/api/chats/{b}/meta", {"title": f"{x.name} branch"})
    assert len(x.ok("GET", f"/api/chats/{b}").get("messages") or []) >= 2, "the branch has no messages"


@check("live.commands", "live")
def commands(x):
    cid = x.ok("POST", "/api/chats", {"text": "/status", "command": True, "node": "auto"})["id"]
    x.later(lambda: x.call("DELETE", f"/api/chats/{cid}"), "delete command chat")
    x.call("POST", f"/api/chats/{cid}/meta", {"title": f"{x.name} commands"})
    x.ok("POST", f"/api/chats/{cid}/command", {"text": "/models"})
    msgs = x.ok("GET", f"/api/chats/{cid}")["messages"]
    res = [m for m in msgs if m.get("cmd")]
    assert len(res) >= 2 and all(text_of(m) for m in res), f"commands gave {[(m.get('cmd'), text_of(m)[:40]) for m in res]}"


@check("live.stash", "live")
def stash(x):
    """Needs a sign-in (stashes are session-only routes) and an embedding model on a node."""
    need_live(x)
    if not x.ok("GET", "/api/stash").get("embed_ready"):
        raise Skip("no embedding model is set up for stashes")
    s = x.admin("POST", "/api/stash", {"name": f"{x.name} stash", "description": "lab test"})
    sid = s["id"]
    x.later(lambda: x.admin("DELETE", f"/api/stash/{sid}"), "delete stash")
    text = "Warehouse rules.\nForklifts must be charged in bay 9.\nThe night shift supervisor is Odalys Brenner.\n" * 3
    code, raw = x.admin_raw("POST", f"/api/stash/{sid}/resources?name=rules.txt", data=text.encode(), ctype="text/plain")
    assert code in (200, 201), f"adding the document returned {code}: {raw[:200]!r}"

    def ready():
        v = x.admin("GET", f"/api/stash/{sid}")["stash"]
        st = (v.get("status") or "").lower()
        if v.get("failed"):
            raise AssertionError(f"the stash could not index the document ({st})")
        return v if v.get("passages") and st == "ready" else None
    x.wait("the stash index", ready, 300, every=5)
    _, _, a = new_chat(x, "stash", "Who is the night shift supervisor? Answer in a few words.", stashes=[sid])
    expect(a, "odalys")


def _project(x, label):
    from .projects import _clean_project
    pid = x.ok("POST", "/api/projects", {"name": f"{x.name} {label}"})["id"]
    x.later(lambda: _clean_project(x, pid), "delete project " + label)
    return pid


def _multipart(fields, files):
    b = "----labtest" + uuid.uuid4().hex
    out = b""
    for k, v in fields.items():
        out += f"--{b}\r\nContent-Disposition: form-data; name=\"{k}\"\r\n\r\n{v}\r\n".encode()
    for k, name, data in files:
        out += f"--{b}\r\nContent-Disposition: form-data; name=\"{k}\"; filename=\"{name}\"\r\nContent-Type: application/octet-stream\r\n\r\n".encode() + data + b"\r\n"
    return out + f"--{b}--\r\n".encode(), "multipart/form-data; boundary=" + b


@check("live.project-files", "live")
def project_files(x):
    need_live(x)
    pid = _project(x, "files")
    x.ok("POST", f"/api/projects/{pid}/file", {"path": "docs/notes.txt", "content": "The release codename is MARMOT.\n"})
    body, ctype = _multipart({}, [("files", "prices.csv", b"plan,price\nbasic,9\npro,29\n")])
    code, _, raw = x.raw("POST", f"/api/projects/{pid}/artifacts", data=body, ctype=ctype)
    assert code in (200, 201), f"artifact upload returned {code}: {raw[:200]!r}"
    _, _, a = new_chat(x, "project files", "What is the release codename in docs/notes.txt? Reply with the codename only.", project_id=pid)
    expect(a, "marmot")
    _, _, a = new_chat(x, "project artifacts", "What does the pro plan cost according to prices.csv in the Artifacts? Reply with the number only.",
                       project_id=pid)
    expect(a, "29")


@check("live.task-fix", "live")
def task_fix(x):
    """A task in a project with a failing test: plan, approve, nodes write, the controller runs the tests."""
    need_live(x)
    need_exec(x)
    pid = _project(x, "task")
    x.ok("POST", f"/api/projects/{pid}/file", {"path": "calc.py", "content": "def add(a, b):\n    return a - b\n"})
    x.ok("POST", f"/api/projects/{pid}/file", {"path": "test_calc.py", "content":
          "import unittest\nfrom calc import add\n\nclass T(unittest.TestCase):\n    def test_add(self):\n        self.assertEqual(add(2, 3), 5)\n\n"
          "if __name__ == '__main__':\n    unittest.main()\n"})
    payload = json.dumps({"prompt": f"{x.name}: fix add() in calc.py so test_calc.py passes. Change nothing else.", "project": pid, "planner": "auto"})
    body, ctype = _multipart({"payload": payload}, [])
    code, _, raw = x.raw("POST", "/api/tasks", data=body, ctype=ctype, timeout=120)
    assert code in (200, 201), f"POST /api/tasks returned {code}: {raw[:200]!r}"
    tid = json.loads(raw)["id"]
    approved = False
    end = time.time() + 1800
    while time.time() < end:
        t = x.ok("GET", f"/api/tasks/{tid}")
        st = t.get("status")
        if st == "awaiting_approval" and not approved:
            c2, r2 = x.call("POST", f"/api/tasks/{tid}/approve", {})
            if c2 == 403:
                raise Skip("the plan is held for a click and the lab token may not approve held plans: " + str(t.get("hold_reason"))[:100])
            assert c2 == 200, f"approve returned {c2}: {str(r2)[:120]}"
            approved = True
        elif st == "awaiting_answers":
            raise AssertionError("the planner asked questions about a one-line fix")
        elif st == "done":
            assert t.get("test_status") != "failing", "the task finished with failing tests"
            code, _, src = x.raw("GET", f"/api/projects/{pid}/file?path=calc.py")
            ts = t.get("test_status")
            assert ts == "passed" or b"a + b" in src, f"tests {ts or 'not run'} and the project's calc.py was not fixed: {src[:120]!r}"
            if ts != "passed":
                x.lab.say("warn", f"  the task's tests were {ts or 'not run'} (is an exec node with Python online?)")
            x.lab.say("info", f"  task done, tests {t.get('test_status') or 'none'}")
            return
        elif st in ("failed", "cancelled", "interrupted"):
            raise AssertionError(f"the task {st}: {t.get('error', '')[:200]}")
        time.sleep(10)
    x.call("POST", f"/api/tasks/{tid}/cancel", {})
    raise AssertionError("the task did not finish within 30 minutes")


@check("live.web-search", "live")
def web_search(x):
    """Chat web search with the built-in local search (no API key). Needs internet from the controller; Local-only mode skips it."""
    need_live(x)
    st = x.ok("GET", "/api/settings")
    if st.get("local_only"):
        raise Skip("Local-only mode is on")
    set_setting(x, "chat_web_search", True)
    set_setting(x, "chat_search_with", "local")
    _, _, a = new_chat(x, "web search", "Search the web: what is the current stable version of the Go programming language? Give the version and the page you read.")
    t = trail(a).lower()
    assert "search" in t or "http" in text_of(a), f"the answer shows no web search (trail: {t[:200]}; answer: {text_of(a)[:200]!r})"
    # The answer must hold a Go version number (1.2x or later), not only the word "go".
    import re
    assert re.search(r"(?<![\d.])1\.[2-9]\d(\.\d+)?(?![\d])", text_of(a)), f"the answer names no Go version: {text_of(a)[:200]!r} (trail: {t[:200]})"


@check("live.code-network", "live")
def code_network(x):
    """Phoning home set to Per chat: code run in a chat cannot reach the internet until the chat's Internet for code is on."""
    need_live(x)
    need_exec(x)
    if (x.ok("GET", "/api/settings").get("own_net") or "chat") != "chat":
        raise Skip("Phoning home is not set to Per chat")
    probe = ("Use run_code to run exactly this Python and tell me what it printed:\n"
             "import urllib.request\ntry:\n    print('NET', urllib.request.urlopen('https://example.com', timeout=10).status)\n"
             "except Exception as e:\n    print('NONET', type(e).__name__)\n")
    cid, _, a = new_chat(x, "code network", probe, run_code=True)
    runs = need_run(a)
    out = " ".join(r.get("stdout", "") for r in runs)
    assert "NONET" in out and "NET 200" not in out, f"closed: the code reached the internet ({out[:120]!r})"
    x.ok("POST", f"/api/chats/{cid}/netopen", {"open": True})
    _, a = send(x, cid, "Run the same code again now.")
    out = " ".join(r.get("stdout", "") for r in need_run(a))
    if "NONET" in out:
        x.lab.say("warn", "  open: the code still had no internet (the exec node may have no route out, or its sandbox is strict)")
    else:
        assert "NET 200" in out, f"open: unexpected output {out[:120]!r}"


@check("live.trigger-upload", "live")
def trigger_upload(x):
    """A saved task with Start when "a file is uploaded to this project's Artifacts" starts when a CSV is uploaded. The run is cancelled at once."""
    from .live_util import hold_models
    hold_models(x)  # the triggered run plans on a node: it must not load a model either
    pid = _project(x, "trigger")
    t = x.ok("POST", "/api/templates", {"name": f"{x.name} trigger", "request": {"prompt": "Write summary.txt saying hello.", "project": pid, "planner": "auto"},
                                        "triggers": [{"event": "artifact_added", "project": pid, "match": "*.csv"}]})
    x.later(lambda: x.call("DELETE", f"/api/templates/{t['id']}"), "delete saved task")
    body, ctype = _multipart({}, [("files", "notes.txt", b"not a csv\n")])
    x.raw("POST", f"/api/projects/{pid}/artifacts", data=body, ctype=ctype)
    time.sleep(45)  # longer than triggerDebounce (30 s, triggers.go): before that even a wrong match has not started yet
    assert x.ok("GET", f"/api/templates/{t['id']}/status")["status"] == "never_run", "a .txt upload started a task meant for *.csv"
    body, ctype = _multipart({}, [("files", "data.csv", b"a,b\n1,2\n")])
    code, _, raw = x.raw("POST", f"/api/projects/{pid}/artifacts", data=body, ctype=ctype)
    assert code in (200, 201), f"upload returned {code}"
    st = x.wait("the triggered run", lambda: (lambda s: s if s.get("status") != "never_run" else None)(x.ok("GET", f"/api/templates/{t['id']}/status")), 120, every=5)
    tid = st.get("task") or st.get("last_task") or ((st.get("runs") or [{}])[0].get("task"))
    if tid:
        x.call("POST", f"/api/tasks/{tid}/cancel", {})


@check("live.kv-cache", "live")
def kv_cache(x):
    """A follow-up reuses the chat's prompt cache; after another chat used the node, the encrypted cache should come back (report only)."""
    need_live(x)
    mode = x.ok("GET", "/api/settings").get("kv_cache")
    # Web search is switched off for this check (and put back at the end of the stage): for a small model the search
    # results ride on one question only and are left out next turn, by design, so its follow-up always reads again
    # from that question on (node01's 0.5B model reused under half in every run), which is not what is measured here.
    set_setting(x, "chat_web_search", False)
    bad = []
    long = "Here is a list to keep in mind:\n" + "".join(f"{i}. item number {i} is a {['red', 'green', 'blue'][i % 3]} box\n" for i in range(1, 300))
    def who(m):
        return f"node {m.get('node')}, model {m.get('model')}, {m.get('cached_tokens') or 0}/{m.get('prompt_tokens') or 0} cached"
    # Chat caches are kept only on Linux nodes and not for models loaded with a vision projector (kvNew in
    # node_kvcache.go), so the chat is pinned to such a node; without one the check only reports.
    from .live_util import loaded
    st = {n.get("id"): n for n in (x.ok("GET", "/api/state").get("nodes") or [])}
    def hello(nid):
        return (st.get(nid) or {}).get("hello") or {}
    able = [nid for nid, _, _, rec in loaded(x) if hello(nid).get("os") == "linux" and not rec.get("vision")]
    # Since PR 604 a node says it can keep chat caches with the "kv.offload" feature; prefer those nodes.
    able = [nid for nid in able if "kv.offload" in (hello(nid).get("features") or [])] or able
    if not able:
        x.lab.say("info", "  no loaded Linux node without a vision model: chat caches cannot come back on any node, the check only reports")
    # The first such node is checked; a second one (a GPU node, where a cache is kept only when re-reading the chat
    # would take at least 4 times as long as saving it) is run too and only reported.
    for i, nid in enumerate(able[:2] or [None]):
        pin = {"node": nid} if nid else {}
        tag = f"[{i + 1}] " if len(able) > 1 else ""
        t0 = time.time()
        cid, _, a = new_chat(x, "kv cache", long + "\nHow many items are in the list? Reply with the number only.", **pin)
        x.lab.say("info", f"  {tag}first message: {who(a)}, {time.time() - t0:.1f} s from send to answer (chat {cid[-8:]})")
        _, b = send(x, cid, "Which colour is item 7? One word.")
        x.lab.say("info", f"  {tag}follow-up: {who(b)}")
        if i == 0:
            assert (b.get("cached_tokens") or 0) > 0 or not b.get("prompt_tokens"), "the follow-up reused nothing from the prompt cache"
        # Nothing else used the node between the two messages, so the follow-up should read again only the first
        # answer and the new question. Reading half the chat again means the text in front of an earlier message
        # changed between turns (run 16: 1,019 of 9,180 reused; run 17: 4,428 of 9,067; before that about 8,935 of 8,950).
        bp, bc = b.get("prompt_tokens") or 0, b.get("cached_tokens") or 0
        if bp and bc * 2 < bp:  # noted, and the other node is still run
            bad.append(f"the follow-up read {bp - bc} of {bp} prompt tokens again on node {b.get('node')}: the start of the chat changed between turns")
        _, _, o = new_chat(x, "kv other", "Write two sentences about lighthouses.", **pin)
        x.lab.say("info", f"  {tag}other chat: {who(o)}")
        _, c = send(x, cid, "Which colour is item 8? One word.")
        got, of = c.get("cached_tokens") or 0, c.get("prompt_tokens") or 0
        # With web search on, a small model's search results ride on the question for one answer only, so the next
        # prompt shares its start only up to that question. The fair measure is how much had to be read again: about
        # the last answer plus the new question (roughly 4 characters a token), not the whole chat.
        expect_new = (len(text_of(b)) + len("Which colour is item 8? One word.")) // 4 + 64
        read = of - got
        x.lab.say("info", f"  {tag}after another chat (chat caches: {mode}): {who(c)}; read again {read} tokens, last answer and question about {expect_new}")
        if i == 0 and mode != "off" and able and of and read > max(3 * expect_new + 500, of // 2):
            x.lab.say("warn", "  the chat's cache did not come back after another chat used the node (most of the chat was read again)")
    assert not bad, "; ".join(bad)
