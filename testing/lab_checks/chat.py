"""Write tier, chats: a throwaway chat through its whole life (rows 25, 33, 40, 44, 45, 60), groups, memory, prefs."""
import time
from . import check, Skip


def _chat_done(x, cid, timeout=240):
    def test():
        ch = x.ok("GET", f"/api/chats/{cid}")
        return ch if not ch.get("busy") and len(ch.get("messages") or []) >= 2 else None
    ch = x.wait("the chat's answer", test, timeout)
    last = ch["messages"][-1]
    assert last.get("role") == "assistant" and not last.get("error"), f"the answer failed: {last.get('error') or last.get('role')}"
    return ch


def _new_chat(x, text="Reply with the single word: ok"):
    cid = x.ok("POST", "/api/chats", {"text": text, "node": "auto"})["id"]
    x.later(lambda: x.call("DELETE", f"/api/chats/{cid}"), "delete chat " + cid)
    return cid


@check("chat.lifecycle", "write")
def lifecycle(x):
    x.need_model()
    cid = _new_chat(x, f"{x.name}: reply with the single word: ok")
    ch = _chat_done(x, cid)
    last = ch["messages"][-1]
    assert last.get("role") == "assistant", last.get("role")
    if not (last.get("text") or last.get("content") or "").strip():
        x.lab.say("warn", "the chat's answer text is empty (a reasoning model out of tokens?)")
    # follow-up, reaction, rename, instructions, branch
    x.ok("POST", f"/api/chats/{cid}/messages", {"text": "And now say: done"})
    ch = _chat_done(x, cid)
    mid = [m for m in ch["messages"] if m.get("role") == "assistant"][-1]["id"]
    x.ok("POST", f"/api/chats/{cid}/react", {"msg_id": mid, "react": "👍"})
    assert [m for m in x.ok("GET", f"/api/chats/{cid}")["messages"] if m["id"] == mid][0].get("react") == "👍"
    x.ok("POST", f"/api/chats/{cid}/meta", {"title": x.name + " renamed"})
    x.ok("POST", f"/api/chats/{cid}/instructions", {"instructions": "Be brief."})
    assert x.ok("GET", f"/api/chats/{cid}")["title"].endswith("renamed")


@check("chat.archive", "write")
def archive(x):
    x.need_model()  # a chat cannot be made without one: it starts with a message
    cid = _new_chat(x)
    _chat_done(x, cid)
    x.ok("POST", f"/api/chats/{cid}/meta", {"archived": True})
    assert x.ok("GET", f"/api/chats/{cid}").get("archived") is True
    x.ok("POST", f"/api/chats/{cid}/meta", {"archived": False})
    assert not x.ok("GET", f"/api/chats/{cid}").get("archived")
    r = x.ok("POST", "/api/chats/archive-older", {"days": 3650})  # nothing is that old
    assert not r.get("archived"), f"archive-older touched {r}"


@check("chat.groups", "write")
def groups(x):
    g = x.ok("POST", "/api/groups", {"name": x.name + " group", "color": "blue"})
    gid = g.get("id") or (g.get("group") or {}).get("id")
    assert gid, g
    x.later(lambda: x.call("DELETE", f"/api/groups/{gid}"), "delete group")
    assert any(i.get("id") == gid for i in x.ok("GET", "/api/groups"))


@check("chat.memory", "write")
def memory(x):
    r = x.ok("POST", "/api/memory", {"text": f"{x.name} remembers nothing important"})
    mid = r.get("id") or (r.get("memory") or {}).get("id")
    assert mid, r
    x.later(lambda: x.call("DELETE", f"/api/memory/{mid}"), "delete memory")
    mems = x.ok("GET", "/api/memory")["memories"]
    assert any(m.get("id") == mid for m in mems)
    x.ok("POST", f"/api/memory/{mid}", {"text": f"{x.name} edited"})


@check("chat.prefs", "write")
def prefs(x):
    old = x.ok("GET", "/api/me")["prefs"]
    x.later(lambda: x.call("POST", "/api/me/prefs", {"chat_instructions": old.get("chat_instructions", "")}), "restore prefs")
    x.ok("POST", "/api/me/prefs", {"chat_instructions": x.name + " instructions"})
    assert x.ok("GET", "/api/me")["prefs"]["chat_instructions"].startswith(x.name)


@check("chat.task-in-chat", "write")
def task_in_chat(x):
    """Row 25/40: a project chat answers a request for a file. It does not wait for the task's plan or file."""
    x.need_model()
    p = x.ok("POST", "/api/projects", {"name": x.name + " task project"})["id"]
    x.later(lambda: x.call("DELETE", f"/api/projects/{p}"), "delete project")
    cid = x.ok("POST", "/api/chats", {"text": "Make a file hello.txt containing hello", "node": "auto", "project_id": p})["id"]
    x.later(lambda: x.call("DELETE", f"/api/chats/{cid}"), "delete chat")
    _chat_done(x, cid)
    x.lab.say("info", "task-in-chat: the project conversation answered (a full task run is left to the update/cluster tier)")


@check("chat.doc-url", "write")
def doc_url(x):
    """Row 62: Add from link. Needs OUTPOST_LAB_DOC_URL, a public page the controller may fetch (it refuses private addresses)."""
    import os
    url = os.environ.get("OUTPOST_LAB_DOC_URL", "")
    if not url:
        raise Skip("set OUTPOST_LAB_DOC_URL to a public page")
    r = x.ok("POST", "/api/chats/doc-url", {"url": url})
    assert r.get("name") or r.get("title") or r.get("text"), r
