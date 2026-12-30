"""Live tier, Projects: instructions, project files, the project chat answering and starting a task with its card and
result, rename, pin, duplicate and delete. Every project is deleted at the end (its chats and tasks go with it)."""
import time
from . import check, Skip
from .live_util import new_chat, send, need_live, need_exec, expect, text_of, has


def _project(x, label, **extra):
    from .projects import _clean_project
    pid = x.ok("POST", "/api/projects", {"name": f"{x.name} {label}", **extra})["id"]
    x.later(lambda: _clean_project(x, pid), "delete project " + label)
    return pid


def _listed(x, pid):
    return next((p for p in x.ok("GET", "/api/projects") if p.get("id") == pid), None)


def _wait_task(x, tid, minutes=30):
    """Approves the plan when asked and waits for the task to end. Returns the task."""
    approved = False
    end = time.time() + minutes * 60
    while time.time() < end:
        t = x.ok("GET", f"/api/tasks/{tid}")
        st = t.get("status")
        if st == "awaiting_approval" and not approved:
            code, res = x.call("POST", f"/api/tasks/{tid}/approve", {})
            if code == 403:
                raise Skip("the plan is held for a click and the lab token may not approve held plans: " + str(t.get("hold_reason"))[:100])
            assert code == 200, f"approve returned {code}: {str(res)[:120]}"
            approved = True
        elif st == "awaiting_answers":
            raise AssertionError(f"the planner asked questions about a small, clear task: {str(t.get('questions'))[:200]}")
        elif st in ("done", "failed", "cancelled", "interrupted"):
            return t
        time.sleep(10)
    x.call("POST", f"/api/tasks/{tid}/cancel", {})
    raise AssertionError(f"the task did not finish within {minutes} minutes")


def started_task(x, a, minutes=10):
    """The task that an answer of the project chat started, and its thread: the project chat gives every task a thread of
    its own, so the answer names the thread and the thread names the task. (None, None) when the answer started nothing."""
    if a.get("tasks"):
        return a["tasks"][0], None
    for th in a.get("threads") or []:
        end = time.time() + minutes * 60
        while True:
            c = x.ok("GET", f"/api/chats/{th}")
            for m in c.get("messages") or []:
                if m.get("tasks"):
                    return m["tasks"][0], th
            if time.time() > end or (not c.get("busy") and any(m.get("role") == "assistant" for m in c.get("messages") or [])):
                break  # a thread that only answered
            time.sleep(5)
    return None, None


@check("live.project-instructions", "live")
def project_instructions(x):
    """The project's instructions reach the project chat's answers."""
    need_live(x)
    # The rule and the question do not pull against each other: runs 9 to 12 asked to "answer briefly" and for a word at
    # the end of every answer, and the lab's model gave the number alone each time, whatever the prompt said.
    pid = _project(x, "instructions", instructions="In this project, begin every answer with the word ALBATROSS in capitals, then answer.")
    _, _, a = new_chat(x, "project instructions", "What is 6 times 7?", project_id=pid)
    expect(a, "42", "albatross", what="the answer (it must follow the project's instructions)")


@check("live.project-chat-task", "live")
def project_chat_task(x):
    """The project chat starts a task when asked to change the project's files; the answer names the task's
    thread, the task writes the file into the project, and the result can be read back."""
    need_live(x)
    need_exec(x)
    pid = _project(x, "chat task")
    x.ok("POST", f"/api/projects/{pid}/file", {"path": "README.md", "content": "# Greeter\nA tiny greeting library.\n"})
    cid, ch, a = new_chat(x, "project chat task",
                          "Start a task: add a file greet.py with a function greet(name) that returns 'Hello, ' + name + '!', "
                          "and a test file test_greet.py using unittest that checks greet('Ada') == 'Hello, Ada!'.", project_id=pid)
    tid, th = started_task(x, a)
    if not tid and not a.get("threads"):  # the model may answer with a plan first; ask once more, plainly
        _, a = send(x, cid, "Yes, start that task now.")
        tid, th = started_task(x, a)
    assert tid, f"the project chat started no task (threads: {len(a.get('threads') or [])}); it wrote: {text_of(a)[:200]!r} (model {a.get('model')})"
    x.lab.say("info", f"  task {tid[-8:]} started from the project chat (model {a.get('model')})")
    t = _wait_task(x, tid)
    assert t.get("status") == "done", f"the task {t.get('status')}: {str(t.get('error'))[:200]}"
    x.lab.say("info", f"  task done, tests {t.get('test_status') or 'none'}, {len(t.get('subtasks') or [])} subtask(s)")
    code, _, src = x.raw("GET", f"/api/projects/{pid}/file?path=greet.py")
    assert code == 200 and b"def greet" in src, f"greet.py is not in the project ({code}): {src[:160]!r}"
    assert b"Hello" in src, f"greet.py does not build the greeting: {src[:200]!r}"
    if t.get("test_status") == "failing":
        raise AssertionError(f"the task finished with failing tests (test command {t.get('test_command')!r}): {str(t.get('test_output'))[-400:]!r}")
    # The task is listed with the project, and the project chat still leads to it.
    tasks = [k for k in (x.ok("GET", "/api/tasks") or []) if k.get("id") == tid]
    assert tasks and tasks[0].get("project_id") == pid, f"the task is not filed under the project: {tasks[:1]}"
    msgs = x.ok("GET", f"/api/chats/{cid}").get("messages") or []
    assert any(tid in (m.get("tasks") or []) or (th and th in (m.get("threads") or [])) for m in msgs), "the project chat lost the task's line"


@check("live.project-lifecycle", "live")
def project_lifecycle(x):
    """Rename, pin and unpin, duplicate (files and instructions come along), and delete (files and chats go)."""
    need_live(x)
    pid = _project(x, "lifecycle", instructions="Answer in one short sentence.")
    x.ok("POST", f"/api/projects/{pid}/file", {"path": "data/colours.txt", "content": "The team colour is teal.\n"})
    x.ok("POST", f"/api/projects/{pid}", {"name": f"{x.name} lifecycle renamed"})
    x.ok("POST", f"/api/projects/{pid}", {"pinned": True})
    p = _listed(x, pid)
    assert p and p.get("name", "").endswith("renamed") and p.get("pinned"), f"rename or pin did not stick: {p}"
    x.ok("POST", f"/api/projects/{pid}", {"pinned": False})
    assert not (_listed(x, pid) or {}).get("pinned"), "unpin did not stick"

    dup = x.ok("POST", f"/api/projects/{pid}/duplicate", {})
    did = dup.get("id")
    assert did and did != pid, f"duplicate returned {dup}"
    from .projects import _clean_project
    x.later(lambda: _clean_project(x, did), "delete copy")
    d = _listed(x, did)
    assert d and "copy" in d.get("name", "").lower(), f"the copy is not listed as a copy: {d}"
    assert d.get("instructions") == "Answer in one short sentence.", f"the copy lost the instructions: {d.get('instructions')!r}"
    code, _, body = x.raw("GET", f"/api/projects/{did}/file?path=data/colours.txt")
    assert code == 200 and b"teal" in body, f"the copy lacks the project's files ({code})"
    # The copy is a project of its own: its chat reads its files.
    _, _, a = new_chat(x, "project copy", "What is the team colour in data/colours.txt? One word.", project_id=did)
    expect(a, "teal")

    # Delete the copy: it leaves the list, its files and its chats go with it.
    cid = x.ok("GET", f"/api/chats?project={did}")
    chats = [c.get("id") for c in (cid or []) if c.get("id")]
    assert chats, "the copy's chat is not listed under the project, so its deletion cannot be checked"
    _clean_project(x, did)
    assert _listed(x, did) is None, "the deleted project is still listed"
    code, _, _ = x.raw("GET", f"/api/projects/{did}/file?path=data/colours.txt")
    assert code == 404, f"the deleted project's file still answers {code}"
    for c in chats:
        code, _ = x.call("GET", f"/api/chats/{c}")
        assert code == 404, f"chat {c[-8:]} of the deleted project still answers {code}"
    # The original is untouched.
    code, _, body = x.raw("GET", f"/api/projects/{pid}/file?path=data/colours.txt")
    assert code == 200 and b"teal" in body, "deleting the copy touched the original"
