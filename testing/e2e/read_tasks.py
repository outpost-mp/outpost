# The faults found by reading the task page, the task form, the plan card, saved tasks and groups (docs/roadmap/web-read-tasks.md):
# a file edit that landed in another task or was lost, a schedule that moved, a typed cap that went back, images and text that
# went with the wrong message, answers that came late. Two stopped tasks are made here (no model is needed); what needs a plan,
# a question or a slow answer is stubbed in the page. Removes what it made. Names on the command line run just those checks.
import asyncio, base64, json, os, re, sys
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
PNG = base64.b64decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==")
API = """async ([m, p, b]) => { const r = await fetch(p, {method: m, headers: {'Content-Type': 'application/json'}, body: b ? JSON.stringify(b) : undefined});
  const t = await r.text(); if (!r.ok) throw new Error(m + ' ' + p + ': ' + r.status + ' ' + t); try { return JSON.parse(t); } catch (e) { return t; } }"""
A = B = ""

async def api(pg, method, path, body=None): return await pg.evaluate(API, [method, path, body])
async def until(pg, expr, ms=6000):
    for _ in range(ms // 50):
        if await pg.evaluate(expr): return
        await pg.wait_for_timeout(50)
    raise AssertionError("timed out: " + expr)
async def show(pg, tid):
    if not await pg.evaluate("(id) => curTask() === id && !!taskDetail && taskDetail.id === id", tid):
        await pg.evaluate("(id) => { location.hash = '#/tasks/' + id + '/full'; }", tid)
    await until(pg, f"curTask() === '{tid}' && !!taskDetail && taskDetail.id === '{tid}' && taskRounds.length > 0 && $('thread').children.length > 0")
async def new_task(pg, name):
    t = (await api(pg, "POST", "/api/tasks", {"prompt": f"read_tasks {name}", "planner": "auto"}))["id"]
    await api(pg, "POST", f"/api/tasks/{t}/cancel")
    for _ in range(100):
        if (await api(pg, "GET", f"/api/tasks/{t}"))["status"] == "cancelled": break
        await pg.wait_for_timeout(100)
    await api(pg, "POST", f"/api/tasks/{t}/file", {"path": "README.md", "content": f"readme of {name}\n"})
    return t
async def ask(pg, yes):
    await until(pg, "!!$('modal-ask') && !$('modal-ask').classList.contains('hidden')", 2000)
    await pg.click("#ask-yes" if yes else "#ask-no")
async def redraw(pg): await pg.evaluate("pollTask()")

def held():
    """A route that keeps the request waiting until go() lets it through (or gives the answer it was made with)."""
    gate, seen = asyncio.Event(), asyncio.Event()
    async def h(rt):
        h.body = rt.request.post_data
        seen.set(); await gate.wait()
        try: await (rt.fulfill(json=h.answer) if h.answer is not None else rt.continue_())
        except Exception: pass  # the page has gone on
    h.answer, h.go, h.seen, h.body = None, gate.set, lambda: asyncio.wait_for(seen.wait(), 5), None
    return h

async def stub_task(pg, tid, **change):
    """The task as the controller has it, with some of it changed."""
    real = await api(pg, "GET", f"/api/tasks/{tid}")
    doc = {**real, **change}
    async def h(rt): await rt.fulfill(json=doc)
    pat = re.compile(rf"/api/tasks/{tid}$")
    await pg.route(pat, h)
    async def off(): await pg.unroute(pat); await redraw(pg)
    await show(pg, tid); await redraw(pg)
    return doc, off

async def open_file(pg, path, edit=True):
    await pg.evaluate("(p) => { viewFile(p); }", path)
    await until(pg, f"fbPath === '{path}' && !$('fb-edit').classList.contains('hidden')")
    if edit: await pg.click("#fb-edit")
async def drop_edit(pg):
    await pg.evaluate("() => { if (!$('fb-editor').classList.contains('hidden')) fbEditing(false); closeModal('modal-files'); }")

# ---------- the file editor ----------
async def edit_other_task(pg):
    await show(pg, A); await open_file(pg, "README.md")
    await pg.fill("#fb-editor", "TEXT OF TASK A"); await pg.keyboard.press("Escape")
    await until(pg, "$('modal-files').classList.contains('hidden')")
    await pg.evaluate("(id) => { location.hash = '#/tasks/' + id + '/full'; }", B)
    await until(pg, "!$('modal-leave').classList.contains('hidden')", 2000)  # asked before the edit is left behind
    assert "README.md" in await pg.inner_text("#leave-what")
    await pg.click("#leave-stay"); assert await pg.evaluate("curTask()") == A
    await pg.evaluate("taskAction('task-files', null)")
    assert await pg.input_value("#fb-editor") == "TEXT OF TASK A" and await pg.is_visible("#fb-editor"), "the edit was lost by staying"
    await pg.keyboard.press("Escape")
    await pg.evaluate("(id) => { location.hash = '#/tasks/' + id + '/full'; }", B)
    await until(pg, "!$('modal-leave').classList.contains('hidden')", 2000); await pg.click("#leave-discard")
    await until(pg, f"curTask() === '{B}'"); await show(pg, B)
    await pg.evaluate("taskAction('task-files', null)")
    assert not await pg.is_visible("#fb-editor") and not await pg.is_visible("#fb-save"), "task A's editor is open in task B"
    await pg.evaluate("closeModal('modal-files')")

async def view_other_task(pg):
    # Only looked at: the pane of the next task does not hold it, with its Edit button.
    await show(pg, A); await open_file(pg, "README.md", edit=False); await pg.evaluate("closeModal('modal-files')")
    await show(pg, B); await pg.evaluate("taskAction('task-files', null)")
    # The list opens with a file of its own task: its links, its Edit button and its text belong to B.
    await until(pg, "fbPath === 'README.md' && !$('fb-edit').classList.contains('hidden')")
    assert await pg.evaluate("fbTask") == B and f"/api/tasks/{B}/" in await pg.get_attribute("#fb-dl", "href"), "the pane holds the other task's file"
    await pg.evaluate("closeModal('modal-files')")

async def edit_guard_save(pg):
    await show(pg, A); await open_file(pg, "other.txt"); await pg.fill("#fb-editor", "saved on leaving\n"); await pg.keyboard.press("Escape")
    await pg.evaluate("(id) => { location.hash = '#/tasks/' + id + '/full'; }", B)
    await until(pg, "!$('modal-leave').classList.contains('hidden')", 2000); await pg.click("#leave-save")
    await until(pg, f"curTask() === '{B}'"); await show(pg, B)
    assert await api(pg, "GET", f"/api/tasks/{A}/file?path=other.txt") == "saved on leaving\n"
    # A task deleted with an edit open: there is nothing to save to, so nothing is asked.
    c = await new_task(pg, "C"); await show(pg, c); await open_file(pg, "README.md"); await pg.fill("#fb-editor", "x"); await pg.keyboard.press("Escape")
    await pg.evaluate("(id) => { deleteTask(id); }", c); await ask(pg, True); await until(pg, "page === 'chat'")
    assert not await pg.is_visible("#modal-leave")

async def edit_other_file(pg):
    await show(pg, A); await open_file(pg, "README.md"); await pg.fill("#fb-editor", "MY LONG EDIT")
    await pg.click("#tv-files a[data-path='other.txt']"); await ask(pg, False)
    assert await pg.input_value("#fb-editor") == "MY LONG EDIT" and await pg.is_visible("#fb-editor")
    await pg.click("#tv-files a[data-path='other.txt']"); await ask(pg, True)
    await until(pg, "fbPath === 'other.txt' && !$('fb-edit').classList.contains('hidden')")
    # nothing typed: no question
    await pg.click("#fb-edit"); await pg.click("#tv-files a[data-path='README.md']")
    await until(pg, "fbPath === 'README.md' && !$('fb-edit').classList.contains('hidden')", 2000)
    await pg.evaluate("closeModal('modal-files')")

async def edit_line_ends(pg):
    await show(pg, A); await open_file(pg, "run.bat")
    posts = []
    on = lambda r: posts.append(r.url) if r.method == "POST" and r.url.endswith("/file") else None
    pg.on("request", on)
    await pg.click("#fb-save"); await until(pg, "$('fb-editor').classList.contains('hidden')")
    assert not posts, "Save without a change saved the file"
    await pg.click("#fb-edit"); await pg.focus("#fb-editor"); await pg.keyboard.press("Control+Home"); await pg.keyboard.type("X"); await pg.click("#fb-save")
    await until(pg, "$('fb-editor').classList.contains('hidden') && !$('fb-edit').classList.contains('hidden')")
    pg.remove_listener("request", on); await pg.evaluate("closeModal('modal-files')")
    got = await api(pg, "GET", f"/api/tasks/{A}/file?path=run.bat")
    assert got == "Xone\r\ntwo\r\nthree\r\n", repr(got)

async def edit_slow_save(pg):
    # What is typed while a save is on its way stays in the box.
    await show(pg, A); await open_file(pg, "other.txt"); await pg.fill("#fb-editor", "first")
    h = held(); h.answer = {"ok": True, "round": 2}
    pat = re.compile(rf"/api/tasks/{A}/file$"); await pg.route(pat, h)
    await pg.click("#fb-save"); await h.seen(); await pg.fill("#fb-editor", "first and second"); h.go()
    await until(pg, "/Saved as your edit/.test($('toast').textContent)"); await pg.wait_for_timeout(300)
    v = await pg.input_value("#fb-editor"), await pg.is_visible("#fb-editor")
    await pg.unroute(pat)
    assert v == ("first and second", True), v

# ---------- schedules, caps ----------
async def schedule_time(pg):
    t = await api(pg, "POST", "/api/templates", {"name": "read_tasks daily", "request": {"prompt": "x", "planner": "auto"}, "schedule": {"every": "daily", "at": "07:30"}})
    try:
        await pg.evaluate("refresh()"); await until(pg, f"(state.templates || []).some((t) => t.id === '{t['id']}')")
        await pg.evaluate("(id) => openSched(id)", t["id"])
        assert await pg.input_value("#sched-at") == "07:30", await pg.input_value("#sched-at")
        assert "07:30" in await pg.inner_text("#sched-preview")
        await pg.click("#sched-go"); await until(pg, "$('modal-sched').classList.contains('hidden')")
        got = [x for x in await api(pg, "GET", "/api/templates") if x["id"] == t["id"]][0]["schedule"]
        assert got["at"] == "07:30", got
    finally:
        await pg.evaluate("closeModal('modal-sched')"); await api(pg, "DELETE", f"/api/templates/{t['id']}")

PLAN = {"id": "m_plan", "role": "planner", "kind": "plan", "round": 9, "text": "", "time": "2026-01-01T00:00:00Z",
        "plan": {"title": "A plan", "summary": "s", "subtasks": [{"id": "s1", "title": "One", "files": ["a.py"], "instructions": "do"}]}}
async def cap_kept(pg):
    doc, off = await stub_task(pg, A, status="awaiting_approval", planner="claude", after_plan="same", planner_label="Claude", cap_usd=2, cost_usd=0.01, round=9, messages=[PLAN])
    sent = held(); sent.answer = {"ok": True}; sent.go()
    await pg.route("**/approve", sent); await pg.route("**/model-plan", lambda rt: rt.fulfill(json={}))
    try:
        await pg.click("[data-act=task-adjust]"); await pg.fill("#ta-cap", "0.5")
        doc["messages"] = [{**PLAN, "text": "Drawn again"}]; await redraw(pg); await until(pg, "/Drawn again/.test($('thread').textContent)")
        assert await pg.input_value("#ta-cap") == "0.5", await pg.input_value("#ta-cap")
        await pg.click("[data-act=task-adjust]"); await until(pg, "!$('ta-cap')")
        assert "Up to $0.50" in await pg.inner_text("#thread"), await pg.inner_text("#thread")
        await pg.click("[data-act=task-approve]"); await sent.seen()
        assert json.loads(sent.body)["cap_usd"] == 0.5, sent.body
        # a plan with another cap starts from its own
        doc["cap_usd"] = 3; await redraw(pg); await until(pg, "/Up to \\$3/.test($('thread').textContent)")
        # the pause card
        doc.update(status="paused_cap", messages=[], cost_usd=3); await redraw(pg); await until(pg, "!!$('ta-newcap')")
        assert await pg.input_value("#ta-newcap") == "6.00"
        await pg.fill("#ta-newcap", "4"); doc["cost_usd"] = 3.01; await redraw(pg); await until(pg, "/3\\.01/.test($('thread').textContent)")
        assert await pg.input_value("#ta-newcap") == "4", await pg.input_value("#ta-newcap")
    finally:
        await pg.unroute("**/approve"); await pg.unroute("**/model-plan"); await off()

# ---------- changes, activity, share: late answers ----------
async def changes_added(pg):
    await show(pg, A)
    first, later = await pg.evaluate("[taskRounds[0].round, 77]")
    f = [{"path": "new.txt", "status": "added", "before": "", "after": "hello\n"}]
    async def h(rt): await rt.fulfill(json={"round": 1, "files": f, "undoable": True, "rewindable": False})
    await pg.route("**/changes?*", h)
    try:
        await pg.evaluate("(n) => showChanges(n)", first)
        assert not await pg.is_visible("#modal-changes") and "this run created the files" in await pg.inner_text("#toast"), "a first run"
        await pg.evaluate("(n) => showChanges(n)", later)
        assert await pg.is_visible("#ch-undo"), "a later request that only added files cannot be undone"
    finally:
        await pg.evaluate("closeModal('modal-changes')"); await pg.unroute("**/changes?*")

async def changes_late(pg):
    await show(pg, A); h = held()
    h.answer = {"round": 1, "files": [{"path": "x.txt", "status": "modified", "before": "a", "after": "b"}], "undoable": True, "rewindable": False}
    await pg.route("**/changes?*", h)
    try:
        await pg.evaluate("() => { window._p = showChanges(2); }"); await h.seen(); await show(pg, B); h.go(); await pg.evaluate("window._p")
        assert not await pg.is_visible("#modal-changes"), "task A's changes opened over task B"
    finally:
        await pg.evaluate("closeModal('modal-changes')"); await pg.unroute("**/changes?*")

async def share_late(pg):
    a, b = held(), held()
    a.answer = [{"id": "sh_a", "created": "2026-01-01T00:00:00Z", "views": 41}]; b.answer = []; b.go()
    await pg.route(f"**/api/tasks/{A}/shares", a); await pg.route(f"**/api/tasks/{B}/shares", b)
    try:
        await pg.evaluate("(id) => openShareDialog(id)", A); await a.seen(); await pg.evaluate("closeModal('modal-share')")
        await pg.evaluate("(id) => openShareDialog(id)", B); await until(pg, "$('share-list').textContent === 'None yet.'")
        async with pg.expect_response(f"**/api/tasks/{A}/shares"): a.go()
        await pg.wait_for_timeout(150)
        assert await pg.inner_text("#share-list") == "None yet.", "task A's links are in task B's dialog"
        await pg.evaluate("closeModal('modal-share')")
        await pg.unroute(f"**/api/tasks/{A}/shares"); a = held(); a.answer = {"path": "/s/of-a"}; await pg.route(f"**/api/tasks/{A}/shares", a)
        await pg.evaluate("(id) => { shareTask = id; }", A)
        async with pg.expect_response(f"**/api/tasks/{A}/shares"):
            await pg.evaluate("$('share-make').click()"); await a.seen(); await pg.evaluate("(id) => openShareDialog(id)", B); a.go()
        await pg.wait_for_timeout(150)
        assert await pg.evaluate("$('share-url').value") == "", "task A's new link is in task B's dialog"
    finally:
        await pg.evaluate("closeModal('modal-share')"); await pg.unroute(f"**/api/tasks/{A}/shares"); await pg.unroute(f"**/api/tasks/{B}/shares")

async def models_late(pg):
    await show(pg, A); a, b = held(), held(); a.answer = {"swaps": [{"node": "n1", "model": "model-for-a"}]}; b.answer = {}; b.go()
    await pg.route(f"**/api/tasks/{A}/model-plan", a); await pg.route(f"**/api/tasks/{B}/model-plan", b)
    try:
        await pg.evaluate("(id) => { pickModels.task = ''; pickModelsBlock({ id }); }", A); await a.seen()
        await pg.evaluate("(id) => { pickModelsBlock({ id }); }", B); await until(pg, "!!pickModels.data")
        async with pg.expect_response(f"**/api/tasks/{A}/model-plan"): a.go()
        await pg.wait_for_timeout(150)
        assert not await pg.evaluate("(pickModels.data.swaps || []).length"), "task A's models are proposed for task B"
    finally: await pg.unroute(f"**/api/tasks/{A}/model-plan"); await pg.unroute(f"**/api/tasks/{B}/model-plan")

async def activity_scroll(pg):
    ev = [{"time": "2026-01-01T00:00:00Z", "level": "info", "text": f"line {i}"} for i in range(200)]
    doc, off = await stub_task(pg, A, events=ev)
    try:
        await until(pg, "taskDetail.events.length === 200")
        await pg.evaluate("taskAction('task-activity', null)")
        at_end = "$('tv-events').scrollHeight - $('tv-events').scrollTop - $('tv-events').clientHeight < 3"
        assert await pg.evaluate(at_end), "it does not open at the end"
        doc["events"] = ev + [{**ev[0], "text": "line 200"}]; await redraw(pg); await until(pg, "taskDetail.events.length === 201"); await pg.wait_for_timeout(50)
        assert await pg.evaluate(at_end), "it does not follow new lines"
        await pg.evaluate("$('tv-events').scrollTop = 100")
        doc["events"] = ev; await redraw(pg); await until(pg, "taskDetail.events.length === 200"); await pg.wait_for_timeout(50)
        top = await pg.evaluate("$('tv-events').scrollTop"); assert top == 100, f"jumped to {top} while being read"
    finally: await pg.evaluate("closeModal('modal-activity')"); await off()

# ---------- messages, answers, attachments ----------
async def images_per_task(pg):
    n = "tmImg.payload().length"
    await show(pg, A); await pg.set_input_files("#tm-file", files=[{"name": "a.png", "mimeType": "image/png", "buffer": PNG}]); await until(pg, n + " === 1")
    await show(pg, B); assert await pg.evaluate(n) == 0, "task A's image is in task B's box"
    await show(pg, A); assert await pg.evaluate(n) == 1, "the image was lost by looking at another task"
    # Sent from A and answered while B is open: gone from A.
    h = held(); h.answer = {"ok": True}; await pg.route("**/messages", h)
    await pg.fill("#tm-text", "with an image"); await pg.click("#tm-send"); await h.seen(); await show(pg, B); h.go(); await until(pg, "!tmSending")
    await pg.unroute("**/messages"); await show(pg, A)
    assert await pg.evaluate("[tmImg.payload().length, $('tm-text').value]") == [0, ""]

async def typed_while_sending(pg):
    await show(pg, A); h = held(); h.answer = {"ok": True}; await pg.route("**/messages", h)
    await pg.fill("#tm-text", "first note"); await pg.click("#tm-send"); await h.seen()
    await pg.focus("#tm-text"); await pg.keyboard.press("End"); await pg.keyboard.type(" and a second thought"); h.go(); await until(pg, "!tmSending")
    await pg.unroute("**/messages")
    assert await pg.input_value("#tm-text") == "and a second thought", await pg.input_value("#tm-text")
    assert await pg.evaluate("Drafts.get('task:' + curTask())") == "and a second thought"
    await pg.click("#tm-draft button") if await pg.is_visible("#tm-draft button") else await pg.fill("#tm-text", "")
    await pg.evaluate("Drafts.clear('task:' + curTask())")

async def own_answer(pg):
    q = {"id": "m_q", "role": "planner", "kind": "questions", "round": 9, "time": "2026-01-01T00:00:00Z", "text": "", "questions": [
        {"id": "q1", "question": "Which language", "options": ["Python", "Go"], "recommended": ["Python"]},
        {"id": "q2", "question": "Which extras", "options": ["Docs", "Tests"], "recommended": ["Docs"], "multi": True}]}
    _, off = await stub_task(pg, A, status="awaiting_answers", round=9, messages=[q])
    h = held(); h.answer = {"ok": True}; h.go(); await pg.route("**/answers", h)
    try:
        await until(pg, "document.querySelectorAll('#thread .opt-other').length === 2")
        await pg.fill("fieldset[data-q=q1] .opt-other", "Rust"); await pg.fill("fieldset[data-q=q2] .opt-other", "Logs")
        await pg.click("[data-act=task-answer]"); await h.seen()
        assert json.loads(h.body)["answers"] == {"q1": ["Rust"], "q2": ["Docs", "Logs"]}, h.body
    finally: await pg.unroute("**/answers"); await off()

async def attachments_while_starting(pg):
    await pg.evaluate("location.hash = '#/chat'"); await until(pg, "page === 'chat'"); await pg.evaluate("chatImg.clear()")
    names = "chatImg.docs().map((d) => d.name).join()"
    add = lambda n: pg.set_input_files("#chat-file", files=[{"name": n, "mimeType": "text/plain", "buffer": b"hello"}])
    h = held(); h.answer = {"task": "t", "chat": "c"}; await pg.route("**/api/stubbed", h)
    await add("sent.txt"); await until(pg, names + " === 'sent.txt'")
    await pg.evaluate("() => { window._p = taskPost('/api/stubbed', { prompt: 'x' }); }"); await h.seen()
    await add("later.txt"); await until(pg, names + " === 'sent.txt,later.txt'"); h.go(); await pg.evaluate("window._p")
    left = await pg.evaluate(names); await pg.evaluate("chatImg.clear()"); await pg.unroute("**/api/stubbed")
    assert left == "later.txt", left

# ---------- groups ----------
async def group_ime(pg):
    enter = "(id) => $(id).dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', isComposing: true, bubbles: true, cancelable: true }))"
    made = []
    try:
        await pg.evaluate("startNewGroup()"); await pg.fill("#group-new", "read_tasks half"); await pg.evaluate(enter, "group-new"); await pg.wait_for_timeout(300)
        assert await pg.evaluate("!!$('group-new')"), "the Enter that picks a word created the group"
        await pg.keyboard.press("Enter"); await until(pg, "groups.some((g) => g.name === 'read_tasks half')")
        gid = await pg.evaluate("groups.find((g) => g.name === 'read_tasks half').id"); made.append(gid)
        await until(pg, "!$('group-new')")
        await pg.evaluate("(id) => startRenameGroup(id)", gid); await pg.fill("#group-rename", "read_tasks other"); await pg.evaluate(enter, "group-rename"); await pg.wait_for_timeout(200)
        assert await pg.evaluate("!!$('group-rename')"), "the Enter that picks a word renamed the group"
        await pg.keyboard.press("Escape")
    finally:
        for g in await api(pg, "GET", "/api/groups"):
            if g["name"].startswith("read_tasks"): await api(pg, "DELETE", f"/api/groups/{g['id']}")

async def no_project(pg):
    c = await api(pg, "POST", "/api/chats", {"text": "read_tasks chat", "node": "auto"})
    try:
        await pg.evaluate("refresh()"); await until(pg, f"!!document.querySelector('.side-chat[data-chat=\"{c['id']}\"]')")
        n = len(pg.errs)
        await pg.evaluate("(id) => { window._projects = projects; projects = []; openChatMenu(id, 40, 40); }", c["id"])
        await pg.focus("#group-ctx [data-gctx=project]"); await pg.keyboard.press("Enter")
        await until(pg, "/No other projects/.test($('group-sub').textContent)")
        assert len(pg.errs) == n, pg.errs.pop()
        assert await pg.evaluate("$('group-ctx').contains(document.activeElement)")
        await pg.keyboard.press("Escape"); await until(pg, "$('group-ctx').classList.contains('hidden') && $('group-sub').classList.contains('hidden')")
    finally:
        await pg.evaluate("() => { closeGroupCtx(false); if (window._projects) projects = window._projects; }")
        await api(pg, "DELETE", f"/api/chats/{c['id']}")

CHECKS = [edit_other_task, view_other_task, edit_guard_save, edit_other_file, edit_line_ends, edit_slow_save, schedule_time, cap_kept, changes_added, changes_late,
          share_late, models_late, activity_scroll, images_per_task, typed_while_sending, own_answer, attachments_while_starting, group_ime, no_project]

async def main():
    global A, B
    bad, want = [], sys.argv[1:]
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None, args=["--no-sandbox"])
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1360, "height": 860})
        pg = await ctx.new_page(); pg.errs = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else pg.errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("#login-form button[type=submit]")
        await pg.wait_for_selector("#chat-text"); await until(pg, "!!state")
        ids = []
        try:
            for n in "AB":
                ids.append(await new_task(pg, n))
            A, B = ids
            await api(pg, "POST", f"/api/tasks/{A}/file", {"path": "other.txt", "content": "other\n"})
            await api(pg, "POST", f"/api/tasks/{A}/file", {"path": "run.bat", "content": "one\r\ntwo\r\nthree\r\n"})
            for c in CHECKS:
                if want and c.__name__ not in want: continue
                try: await asyncio.wait_for(c(pg), 25)
                except Exception as e:
                    bad.append(c.__name__); print(f"FAILED {c.__name__}: {(str(e) or repr(e)).splitlines()[0]}")
                    # the next check starts on a clean page
                    pg.once("dialog", lambda d: asyncio.ensure_future(d.accept())); await pg.reload(); await pg.wait_for_selector("#side"); await until(pg, "!!state")
                else: await drop_edit(pg)
        finally:
            for t in ids: await api(pg, "DELETE", f"/api/tasks/{t}")
        if pg.errs: bad.append("page errors"); print("FAILED: errors in the page:", pg.errs)
        await b.close()
    if bad: print("read_tasks: FAILED", ", ".join(bad)); sys.exit(1)
    print("read_tasks: ok")

asyncio.run(main())
