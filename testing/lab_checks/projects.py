"""Write tier, projects and saved tasks (rows 11, 21, 31, 35, 43, 53, 59)."""
import io
import zipfile
from . import check, Skip


def _project(x, suffix=""):
    pid = x.ok("POST", "/api/projects", {"name": f"{x.name} project{suffix}", "instructions": "lab test project"})["id"]
    x.later(lambda: x.call("DELETE", f"/api/projects/{pid}"), "delete project " + pid)
    return pid


@check("project.files", "write")
def files(x):
    pid = _project(x)
    x.ok("POST", f"/api/projects/{pid}/file", {"path": "src/hello.txt", "content": "hello from the lab\n"})
    code, ctype, body = x.raw("GET", f"/api/projects/{pid}/file?path=src/hello.txt")
    assert code == 200 and b"hello from the lab" in body, f"{code}"
    code, ctype, body = x.raw("GET", f"/api/projects/{pid}/download")
    assert code == 200 and zipfile.ZipFile(io.BytesIO(body)).namelist(), "the download is not a zip with files"
    ov = x.ok("GET", f"/api/projects/{pid}/overview")
    assert ov, ov
    dup = x.ok("POST", f"/api/projects/{pid}/duplicate", {})
    did = dup.get("id")
    if did:
        x.later(lambda: x.call("DELETE", f"/api/projects/{did}"), "delete copy")


@check("project.artifacts", "write")
def artifacts(x):
    pid = _project(x)
    r = x.ok("GET", f"/api/projects/{pid}/artifacts")
    assert not r.get("files") and r.get("bytes") == 0, f"a new project has no artifacts: {r}"


@check("project.instructions", "write")
def instructions(x):
    pid = _project(x)
    x.ok("POST", f"/api/projects/{pid}", {"name": x.name + " renamed", "instructions": "Always say lab."})
    got = [p for p in x.ok("GET", "/api/projects") if p.get("id") == pid][0]
    assert got.get("instructions") == "Always say lab." and got["name"].endswith("renamed"), got


@check("project.conversation", "write")
def conversation(x):
    x.need_model()
    pid = _project(x)
    x.ok("POST", f"/api/projects/{pid}/file", {"path": "notes.txt", "content": "The lab password word is pelican.\n"})
    cid = x.ok("POST", "/api/chats", {"text": "What does notes.txt say?", "node": "auto", "project_id": pid})["id"]
    x.later(lambda: x.call("DELETE", f"/api/chats/{cid}"), "delete chat")
    c = x.wait("the project conversation's answer",
           lambda: (lambda c: c if not c.get("busy") and len(c.get("messages") or []) >= 2 else None)(x.ok("GET", f"/api/chats/{cid}")), 240,
           state=lambda: x.chat_state(cid))
    last = c["messages"][-1]
    assert last.get("role") == "assistant" and not last.get("error"), f"the answer failed: {last.get('error') or last.get('role')}"
    if "pelican" not in (last.get("text") or "").lower():  # a small model may miss it: reported, as answers are in this tier
        x.lab.say("warn", f"  the answer does not name the word in notes.txt: {(last.get('text') or '')[:120]!r}")


@check("task.saved-and-chains", "write")
def saved_and_chains(x):
    def mk(name, **kw):
        t = x.ok("POST", "/api/templates", {"name": name, "request": {"prompt": "lab test, never run"}, **kw})
        x.later(lambda: x.call("DELETE", f"/api/templates/{t['id']}"), "delete saved task")
        return t
    a = mk(x.name + " A")
    b = mk(x.name + " B", then=a["id"], then_when="always")
    assert b.get("then") == a["id"]
    code, res = x.call("POST", f"/api/templates/{a['id']}", {"then": b["id"]})
    assert code == 400, f"a chain loop was accepted ({code}: {str(res)[:120]})"
    assert x.ok("GET", f"/api/templates/{a['id']}/status")["status"] == "never_run"


def _clean_project(x, pid):
    """Delete a project even while its tasks run: cancel the active ones, wait, then delete (the controller answers 409 until they stop)."""
    import time
    for _ in range(30):
        code, res = x.call("DELETE", f"/api/projects/{pid}")
        if code in (200, 404):
            return
        if code != 409:
            raise AssertionError(f"delete project {pid}: {code} {str(res)[:120]}")
        for t in (x.call("GET", "/api/tasks")[1] or []):
            if t.get("project_id") == pid and t.get("status") not in ("done", "failed", "cancelled", "interrupted", "awaiting_answers", "awaiting_approval", "paused_cap"):
                x.call("POST", f"/api/tasks/{t['id']}/cancel", {})
        time.sleep(3)
    raise AssertionError(f"project {pid} still has running tasks after 90 s")


@check("project.thread-routing", "write")
def thread_routing(x):
    """A review request in the project chat starts a thread, not a task; a follow-up goes to that thread (probe of 2026-12-05)."""
    x.need_real_model()
    pid = x.ok("POST", "/api/projects", {"name": f"{x.name} routing"})["id"]
    x.later(lambda: _clean_project(x, pid), "delete project " + pid)
    # Something to review: in an empty project the model fairly answers that there are no files.
    x.ok("POST", f"/api/projects/{pid}/file", {"path": "parser.py", "content": "def parse(text):\n    \"\"\"Split 'key=value' lines into a dict; raises ValueError on a line without '='.\"\"\"\n    out = {}\n    for line in text.splitlines():\n        if not line.strip():\n            continue\n        key, sep, value = line.partition('=')\n        if not sep:\n            raise ValueError('bad line: ' + line)\n        out[key.strip()] = value.strip()\n    return out\n"})

    # The follow-up asks about this file: without it a model may rightly answer that there is none.
    x.ok("POST", f"/api/projects/{pid}/file", {"path": "LICENSE", "content": "MIT License\n\nCopyright (c) 2026 Example\n\nPermission is hereby granted, free of charge, to any person obtaining a copy of this software, to deal in the software without restriction.\n"})

    def idle(cid, n):
        return x.wait("the project chat's answer", lambda: (lambda c: c if not c.get("busy") and len(c.get("messages") or []) >= n else None)(x.ok("GET", f"/api/chats/{cid}")), 300,
                      state=lambda: x.chat_state(cid))

    main = x.ok("POST", "/api/chats", {"project_id": pid, "node": "auto",
                                       "text": "Please review the whole parser module and write up how it handles errors, with examples."})["id"]
    x.later(lambda: x.call("DELETE", f"/api/chats/{main}"), "delete project chat")
    ans = idle(main, 2)["messages"][1]
    assert (ans.get("text") or "").strip() or ans.get("threads"), "the answer is empty"
    assert ans.get("text", "").strip() != "Started:", "bare 'Started:' answer"
    assert not ans.get("tasks"), f"a review request started a task: {ans.get('tasks')}"
    assert ans.get("threads"), f"no thread was started; the model wrote: {(ans.get('text') or '')[:200]}"
    assert "[start" not in (ans.get("text") or ""), "a raw block is shown in the answer"
    th = ans["threads"][0]
    x.ok("POST", f"/api/chats/{main}/messages", {"text": "Tell the review thread to also check the LICENSE file."})
    c = idle(main, 4)
    threads = [t for t in x.ok("GET", f"/api/chats?project={pid}") if t.get("parent_id") == main]
    assert len(threads) == 1, f"the follow-up made {len(threads)} threads, want 1"
    told = c["messages"][3]
    said = f"{told.get('error') or ''} {told.get('note') or ''} {(told.get('text') or '')[:200]}".strip()
    assert th in (told.get("sent_to") or []), f"the follow-up was not sent to the thread: {said}"
    assert "[to thread" not in (told.get("text") or ""), "a raw block is shown in the answer"

    # The review request itself is the first message from the project chat, so the follow-up is the second. It waits
    # until the thread has finished its review.
    def followed():
        t = x.ok("GET", f"/api/chats/{th}")
        return t if len([m for m in t.get("messages") or [] if m.get("from") == "project chat" and m.get("role") == "user"]) >= 2 else None

    t = x.wait("the follow-up to arrive in the thread", followed, 390, state=lambda: x.chat_state(th))  # Outpost itself gives up after 6 minutes
    sent = [m for m in t["messages"] if m.get("from") == "project chat" and m.get("role") == "user"][1]
    assert "license" in (sent.get("text") or "").lower(), f"the thread got another message than the follow-up: {(sent.get('text') or '')[:200]}"
    started = [i for m in t["messages"] for i in m.get("tasks") or []]
    assert not started, f"the review thread started a task nobody asked for: {started}"
