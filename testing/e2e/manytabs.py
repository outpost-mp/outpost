# One chat, project, task and settings page open in several places at once: two tabs and a phone of one person, a second
# person on a shared project, and the command line client. Both sides send, queue, edit, rename, delete, approve and save
# in the same moment; one tab loses its connection, sleeps, or gets its answers late. Nothing may be lost, doubled or
# shown in one place only. Every check runs, and the failures are listed at the end. About 3 minutes, in two lanes.
# ONLY="queue delete" runs the checks whose names contain one of these words.
import asyncio, json, os, re, time
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.path.abspath(os.environ.get("OUTPOST_E2E_DIR", ".")) + "/"
U = "https://127.0.0.1:18460"
ONLY = os.environ.get("ONLY", "").split()
RUN = "%05d" % (time.time() % 100000)
CALL = """async ([m, u, b]) => { const r = await fetch(u, {method: m, headers: {'Content-Type': 'application/json'}, body: b === null ? undefined : JSON.stringify(b)});
  return {code: r.status, body: await r.json().catch(() => ({}))}; }"""
CHECKS, FAILED, ERRORS, W = [], [], [], {}

def check(f): CHECKS.append(f); return f
def need(ok, what):
    if not ok: raise AssertionError(what)
async def call(pg, method, path, body=None, ok=True):
    r = await pg.evaluate(CALL, [method, path, body])
    if ok: need(r["code"] == 200, f"{method} {path}: {r}")
    return r["body"] if ok else r
async def until(what, fn, secs=20):
    end, v = time.time() + secs, None
    while time.time() < end:
        v = await fn()
        if v: return v
        await asyncio.sleep(0.15)
    raise AssertionError(f"waited {secs} s: {what}")
async def shows(pg, what, js, secs=20, arg=None):
    await until(what, lambda: pg.evaluate(js, arg), secs)
async def tab(ctx, hash_="#/chat"):
    pg = await ctx.new_page()
    pg.on("pageerror", lambda e: None if console_noise(str(e)) else ERRORS.append(str(e)))
    pg.on("dialog", lambda d: asyncio.ensure_future(d.accept()))
    await pg.goto(U + "/" + hash_)
    await pg.wait_for_function("() => typeof state !== 'undefined' && state && me && me.id !== undefined || (typeof state !== 'undefined' && state)")
    return pg
async def go(pg, hash_):
    await pg.evaluate("(h) => { location.hash = h; }", hash_)
async def chat(pg, text="hello there"):
    return (await call(pg, "POST", "/api/chats", {"text": text}))["id"]
async def idle(pg, cid, secs=60):
    async def f():
        c = await call(pg, "GET", f"/api/chats/{cid}")
        return None if c.get("busy") else c
    return await until("the chat to finish", f, secs)
async def open_chat(pg, cid):
    await go(pg, "#/chat/" + cid)
    await shows(pg, "the chat to open", "(id) => chatCur && chatCur.id === id", arg=cid)
def users(c): return [m["text"] for m in c["messages"] if m["role"] == "user"]
async def same(pages, cid):
    """All pages show the messages that the controller has, once each."""
    want = [m["id"] for m in (await call(pages[0], "GET", f"/api/chats/{cid}"))["messages"]]
    for i, p in enumerate(pages):
        await shows(p, f"page {i} to show all of the chat", "(w) => chatCur && !chatCur.busy && JSON.stringify(chatCur.messages.map((m) => m.id)) === JSON.stringify(w)", 15, want)
        n = await p.evaluate("() => new Set([...document.querySelectorAll('#chat-msgs [data-mid]')].map((e) => e.dataset.mid)).size")
        need(n == len(want), f"page {i} draws {n} of {len(want)} messages")

@check
async def send_both_at_once(a, b, ph):
    cid = await chat(a); await idle(a, cid)
    for p in (a, b, ph): await open_chat(p, cid)
    await a.fill("#chat-text", "from tab one"); await b.fill("#chat-text", "from tab two")
    await asyncio.gather(a.click("#chat-send"), b.click("#chat-send"))
    async def both():
        c = await call(a, "GET", f"/api/chats/{cid}"); return not c.get("busy") and len(users(c)) >= 3 and c
    c = await until("both messages to be answered", both, 40)
    need(sorted(users(c)[1:]) == ["from tab one", "from tab two"], f"messages: {users(c)}")
    await same([a, b, ph], cid)

@check
async def queue_in_two_tabs(a, b, ph):
    cid = await chat(a)
    for p in (a, b): await open_chat(p, cid)
    for p, t in ((a, "queued one"), (b, "queued two")):
        await p.fill("#chat-text", t); await p.click("#chat-send")
    async def both():
        c = await call(a, "GET", f"/api/chats/{cid}"); return not c.get("busy") and len(users(c)) >= 3 and c
    c = await until("both queued messages to go out", both, 45)
    need(sorted(users(c)[1:]) == ["queued one", "queued two"], f"messages: {users(c)}")

@check
async def queue_in_a_duplicated_tab(a, b, ph):
    cid = await chat(a)
    await open_chat(a, cid)
    await a.fill("#chat-text", "only once please"); await a.click("#chat-send")
    kept = await a.evaluate("() => JSON.stringify(Object.assign({}, sessionStorage))")
    c2 = await a.context.new_page()  # what Duplicate tab does: the copy starts with the same sessionStorage
    await c2.add_init_script(f"if (!sessionStorage.length) Object.entries({kept}).forEach(([k, v]) => sessionStorage.setItem(k, v))")
    await c2.goto(U + "/#/chat/" + cid)
    await asyncio.sleep(9); c = await idle(a, cid); await asyncio.sleep(6); c = await idle(a, cid)
    await c2.close()
    need(users(c)[1:] == ["only once please"], f"messages: {users(c)}")

@check
async def answer_to_the_send_is_lost(a, b, ph):
    cid = await chat(a); await idle(a, cid); await open_chat(a, cid)
    async def cut(route):
        await route.fetch(); await route.abort()
    await a.route(f"**/api/chats/{cid}/messages", cut)
    await a.fill("#chat-text", "sent on a bad line"); await a.click("#chat-send")
    await asyncio.sleep(1); await a.unroute(f"**/api/chats/{cid}/messages")
    await idle(a, cid)
    if await a.input_value("#chat-text"):  # the page could not know that it went through: the person sends again
        await shows(a, "Send to be ready again", "() => !document.querySelector('#chat-send').disabled && !chatCur.busy")
        await a.click("#chat-send"); await asyncio.sleep(1)
    c = await idle(a, cid)
    need(users(c)[1:] == ["sent on a bad line"], f"messages: {users(c)}")

@check
async def new_chat_answer_is_lost(a, b, ph):
    await go(a, "#/chat"); await shows(a, "a new chat", "() => !chatCur && page === 'chat'")
    async def cut(route):
        await route.fetch(); await route.abort()
    t = f"new chat on a bad line {RUN}"
    await a.route("**/api/chats", cut)
    await a.fill("#chat-text", t); await a.click("#chat-send"); await asyncio.sleep(1.5); await a.unroute("**/api/chats")
    await a.click("#chat-send"); await asyncio.sleep(1)
    n = [c for c in await call(a, "GET", "/api/chats") if c["title"] == t]
    need(len(n) == 1, f"{len(n)} chats instead of one")

@check
async def rename_shows_everywhere(a, b, ph):
    cid = await chat(a); await idle(a, cid); await asyncio.sleep(7)
    await open_chat(b, cid); await open_chat(ph, cid)
    await call(a, "POST", f"/api/chats/{cid}/meta", {"title": "A better name"})
    for p in (b, ph): await shows(p, "the new name in the header", "() => document.querySelector('#chat-title').textContent === 'A better name'", 6)

@check
async def delete_while_open_elsewhere(a, b, ph):
    cid = await chat(a); await idle(a, cid)
    await open_chat(b, cid); await b.fill("#chat-text", "half a thought")
    await call(a, "DELETE", f"/api/chats/{cid}")
    await shows(b, "the page to leave the deleted chat", "(id) => location.hash === '#/chat' && !chatCur", 8, cid)
    need("deleted" in (await b.inner_text("#toast")), "nothing says why")
    await shows(b, "what was being typed", "() => document.getElementById('chat-text').value === 'half a thought'", 3)
    await b.fill("#chat-text", "")

@check
async def late_answer_of_the_controller(a, b, ph):
    """A slow link: the copy of the chat read while it was busy arrives after the finished one."""
    cid = await chat(a); await idle(a, cid); await open_chat(b, cid)
    held = {"n": 0}
    async def slow(route):
        r = await route.fetch(); body = await r.body()
        if json.loads(body).get("busy") and held["n"] < 1:
            held["n"] += 1; await asyncio.sleep(12)
        try: await route.fulfill(response=r, body=body)
        except Exception: pass
    await b.route(f"**/api/chats/{cid}", slow)
    await call(a, "POST", f"/api/chats/{cid}/messages", {"text": "again"}); await idle(a, cid); await asyncio.sleep(8)
    await b.unroute_all(behavior="ignoreErrors")
    st = await b.evaluate("() => [chatCur.busy || '', chatCur.messages.length]")
    need(st == ["", 4], f"the page went back to an older state: {st}")

@check
async def silent_stream_while_idle(a, b, ph):
    """A laptop that slept: the stream is dead without an error."""
    cid = await chat(a); await idle(a, cid); await open_chat(b, cid); await asyncio.sleep(1)
    await b.evaluate("() => { chatES.close(); chatESAt = Date.now() - 60000; }")
    await call(a, "POST", f"/api/chats/{cid}/messages", {"text": "while you slept"}); await idle(a, cid)
    await shows(b, "the missed message", "() => chatCur.messages.length === 4 && !chatCur.busy", 12)
    await go(b, f"#/chat/{cid}/research"); await asyncio.sleep(0.5)  # a pane beside the chat: the live stream goes on
    need(await b.evaluate("() => !!chatES && chatES.readyState < 2"), "opening a pane ended the live stream")

@check
async def offline_and_back(a, b, ph):
    cid = await chat(a); await idle(a, cid); await open_chat(ph, cid)
    await ph.context.set_offline(True)
    await call(a, "POST", f"/api/chats/{cid}/messages", {"text": "while you were away"}); await idle(a, cid)
    await ph.context.set_offline(False)
    await shows(ph, "the missed message", "() => chatCur.messages.length === 4 && !chatCur.busy", 15)

@check
async def edit_survives_and_versions_agree(a, b, ph):
    cid = await chat(a, "first words"); await idle(a, cid); await open_chat(a, cid); await open_chat(b, cid)
    mid = (await call(a, "GET", f"/api/chats/{cid}"))["messages"][0]["id"]
    for p, t in ((a, "edit from a"), (b, "edit from b")):
        await p.evaluate("(m) => { chatEditing = m; chatTyped.edit = null; chatRender(); }", mid); await p.fill("#chat-edit-text", t)
    await call(ph, "POST", f"/api/chats/{cid}/react", {"msg_id": (await call(a, "GET", f"/api/chats/{cid}"))["messages"][1]["id"], "react": "👍"})
    await asyncio.sleep(1)
    need(await a.input_value("#chat-edit-text") == "edit from a", "the open edit was lost when the chat changed")
    async def press(p):
        try: await p.click("[data-edit-send]", timeout=3000)
        except Exception: pass  # the other edit was there a moment before: this one has moved to the box
    await asyncio.gather(press(a), press(b))
    await asyncio.sleep(1); c = await idle(a, cid)
    need(len(c["messages"]) == 2 and len(c["messages"][0]["alts"]) == 1, f"one edit should win: {users(c)}")
    loser = b if users(c) == ["edit from a"] else a
    left = await loser.evaluate("() => { const e = document.getElementById('chat-edit-text'); return (e ? e.value : '') + document.getElementById('chat-text').value; }")
    need("edit from" in left, "the refused edit is gone")
    for p in (a, b): await p.evaluate("() => { chatEditing = null; document.getElementById('chat-text').value = ''; chatRender(); }")

@check
async def typed_text_survives_a_discarded_tab(a, b, ph):
    cid = await chat(a); await idle(a, cid); await open_chat(b, cid)
    await b.fill("#chat-text", "typed and not sent"); await asyncio.sleep(0.5)
    await b.reload(); await shows(b, "the chat again", "() => typeof chatCur !== 'undefined' && chatCur", 15)
    need(await b.input_value("#chat-text") == "typed and not sent", "the text is gone after the reload")
    await b.fill("#chat-text", ""); await asyncio.sleep(0.4)

@check
async def each_chat_has_its_own_draft(a, b, ph):
    one, two = await chat(a), await chat(a); await idle(a, one); await idle(a, two)
    await open_chat(b, one); await b.fill("#chat-text", "for chat one")
    await open_chat(b, two); need(await b.input_value("#chat-text") == "", "the text followed into another chat")
    await b.fill("#chat-text", "for chat two"); await go(b, "#/nodes"); await asyncio.sleep(0.3)
    await open_chat(b, one); need(await b.input_value("#chat-text") == "for chat one", "the first chat's text is gone")
    await b.reload(); await shows(b, "the chat again", "() => typeof chatCur !== 'undefined' && chatCur", 15)
    need(await b.input_value("#chat-text") == "for chat one", "gone after the reload")
    await open_chat(b, two); need(await b.input_value("#chat-text") == "for chat two", "the second chat's text is gone")
    # typed while a message is on its way: only what was sent leaves the box
    async def slow(route): await asyncio.sleep(1.5); await route.continue_()
    await b.route(f"**/api/chats/{two}/messages", slow)
    await b.click("#chat-send"); await b.fill("#chat-text", "for chat two and more"); await asyncio.sleep(2.5)
    need(await b.input_value("#chat-text") == "and more", f"left in the box: {await b.input_value('#chat-text')!r}")
    await shows(b, "the first answer", "() => chatCur.messages.length === 4 && !chatCur.busy")
    await b.click("#chat-send"); await open_chat(b, one); await asyncio.sleep(2)
    need(await b.input_value("#chat-text") == "for chat one", "sending in one chat emptied the box of the next")
    await b.fill("#chat-text", "")
    async def arrived(): return len(users(await call(b, "GET", f"/api/chats/{two}"))) >= 3
    await until("the second message to arrive", arrived)  # before the route goes: a request it still holds would be lost with it
    await b.unroute_all(behavior="ignoreErrors")
    c = await idle(b, two); need(users(c)[1:] == ["for chat two", "and more"], f"{users(c)}")
    await open_chat(b, two); need(await b.input_value("#chat-text") == "", "a sent text came back")

@check
async def project_opened_on_a_slow_link(a, b, ph):
    cid = await chat(a); await idle(a, cid); await open_chat(b, cid); await b.fill("#chat-text", "for the plain chat")
    pid = (await call(a, "POST", "/api/projects", {"name": "Slow " + RUN}))["id"]
    await shows(b, "the project", "(id) => !!projectById(id)", arg=pid)
    async def slow(route): await asyncio.sleep(2); await route.continue_()
    await b.route("**/api/chats?project=*", slow)
    await go(b, "#/projects/" + pid); await asyncio.sleep(0.3)
    need(await b.input_value("#chat-text") == "", "another chat's text is in the project's box")
    await b.fill("#chat-text", "for the project"); await asyncio.sleep(3)
    need(await b.input_value("#chat-text") == "for the project", "what was typed early is gone")
    await b.unroute_all(behavior="ignoreErrors"); await open_chat(b, cid)
    need(await b.input_value("#chat-text") == "for the plain chat", "the plain chat's text is gone")
    await b.fill("#chat-text", ""); await call(a, "DELETE", f"/api/projects/{pid}")

@check
async def instructions_from_two_sides(a, b, ph):
    cid = await chat(a); await idle(a, cid); await open_chat(a, cid); await open_chat(b, cid)
    await a.evaluate("() => chatInstrOpen()"); await b.evaluate("() => chatInstrOpen()")
    await a.fill("#chat-instr-text", "Answer in French."); await a.click("#chat-instr-save"); await asyncio.sleep(0.7)
    await b.fill("#chat-instr-text", "Be short."); await b.click("#chat-instr-save")
    await b.wait_for_selector("#modal-ask:not(.hidden)", timeout=4000)  # it was changed meanwhile: asked, not overwritten
    now = (await call(a, "GET", f"/api/chats/{cid}")).get("instructions")
    need(now == "Answer in French.", f"overwritten without a question: {now}")
    await b.click("#ask-yes")
    await shows(b, "the second text to be saved once confirmed", "() => chatCur.instructions === 'Be short.'", 6)

async def task(pg, prompt="Build a word counter CLI."):
    tid = (await call(pg, "POST", "/api/tasks", {"prompt": prompt, "planner": "claude", "cap_usd": 1}))["id"]
    await task_is(pg, tid, "awaiting_approval"); return tid
async def task_is(pg, tid, *want, secs=60):
    async def f():
        t = await call(pg, "GET", f"/api/tasks/{tid}"); is_[:] = [t["status"]]; return t if t["status"] in want else None
    is_ = []
    try: return await until(f"task {want}", f, secs)
    except AssertionError as e: raise AssertionError(f"{e}, it is {is_}")

@check
async def approve_twice(a, b, ph):
    tid = await task(a)
    for p in (a, b): await go(p, "#/tasks/" + tid); await p.wait_for_selector("[data-act=task-approve]")
    cli = await asyncio.create_subprocess_exec(E + "outpost", "task", "approve", tid, env={**os.environ, **W["cli"]}, stdout=asyncio.subprocess.PIPE, stderr=asyncio.subprocess.STDOUT)
    async def press(p):
        try: await p.click("[data-act=task-approve]", timeout=3000)
        except Exception: pass  # the plan was approved a moment before: the button is gone
    await asyncio.gather(press(a), press(b), cli.wait())
    await asyncio.sleep(1)
    t = await call(a, "GET", f"/api/tasks/{tid}")
    n = sum("approved the plan" in m.get("text", "") for m in t["messages"])
    need(n == 1, f"{n} approvals")
    await call(a, "POST", f"/api/tasks/{tid}/cancel", {}, ok=False)

@check
async def approve_a_plan_not_seen(a, b, ph):
    tid = await task(a)
    await go(b, "#/tasks/" + tid); await b.wait_for_selector("[data-act=task-approve]")
    await b.route(f"**/api/tasks/{tid}", lambda r: r.abort())  # b does not hear of the new plan
    await call(a, "POST", f"/api/tasks/{tid}/messages", {"text": "Use SQLite instead."})
    await asyncio.sleep(0.5); await task_is(a, tid, "awaiting_approval"); await asyncio.sleep(0.5)
    await b.click("[data-act=task-approve]"); await asyncio.sleep(1)
    t = await call(a, "GET", f"/api/tasks/{tid}")
    need(t["status"] == "awaiting_approval", f"a plan that was not on the screen was approved ({t['status']})")
    await b.unroute_all(behavior="ignoreErrors")
    await b.evaluate("() => pollTask()"); await shows(b, "the new plan", "() => taskDetail.messages.filter((m) => m.kind === 'plan').length > 1")
    await b.click("[data-act=task-approve]")
    await task_is(a, tid, "running", "testing", "done"); await call(a, "POST", f"/api/tasks/{tid}/cancel", {}, ok=False)

@check
async def task_message_from_both(a, b, ph):
    tid = await task(a)  # two devices: tabs of one browser share the draft, so one that has just sent empties the box of the other
    for p, t in ((a, "note one"), (ph, "note two")):
        await go(p, "#/tasks/" + tid); await p.wait_for_selector("[data-act=task-approve]"); await p.fill("#tm-text", t)
    await asyncio.gather(a.click("#tm-send"), ph.click("#tm-send"))
    await asyncio.sleep(1)
    async def settled():
        t = await call(a, "GET", f"/api/tasks/{tid}"); return t if t["status"] == "awaiting_approval" and not t.get("queued") else None
    t = await until("the plan with both notes", settled, 60)
    said = [m["text"] for m in t["messages"] if m["role"] == "user"]
    need(sorted(s for s in said if s.startswith("note")) == ["note one", "note two"], f"{said}")

@check
async def task_draft_not_wiped_by_an_empty_tab(a, b, ph):
    tid = await task(a)
    for p in (a, b): await go(p, "#/tasks/" + tid); await p.wait_for_selector("[data-act=task-approve]")
    await a.fill("#tm-text", "a long steering note"); await a.locator("#tm-text").blur()
    await b.focus("#tm-text"); await b.locator("#tm-text").blur()
    c = await tab(a.context, "#/tasks/" + tid); await c.wait_for_selector("[data-act=task-approve]")
    got = await c.input_value("#tm-text"); await c.close()
    need(got == "a long steering note", f"the draft is {got!r}")
    await a.fill("#tm-text", ""); await a.locator("#tm-text").blur()

@check
async def deleted_task(a, b, ph):
    tid = await task(a)
    await go(b, "#/tasks/" + tid); await b.wait_for_selector("[data-act=task-approve]")
    await call(a, "DELETE", f"/api/tasks/{tid}")
    await shows(b, "the page to leave the deleted task", "(id) => !location.hash.includes(id)", 8, tid)

@check
async def settings_in_two_tabs(a, b, ph):
    for p in (a, b): await go(p, "#/settings"); await shows(p, "settings", "() => settings && page === 'settings'"); await asyncio.sleep(0.8)
    was = await call(a, "GET", "/api/settings")
    try:
        # b has an unsaved change in one box of a card, a saves another box of the same card
        await b.evaluate("() => { document.querySelectorAll('.set-sec').forEach((s) => s.classList.remove('hidden')); }")
        await b.evaluate("() => { const e = document.getElementById('nf-webhook'); e.dispatchEvent(new FocusEvent('focusin', {bubbles: true})); e.value = 'https://example.com/hook'; e.dispatchEvent(new Event('input', {bubbles: true})); }")
        await call(a, "POST", "/api/settings", {"notify": {"public_url": "https://outpost.example.com"}})
        await shows(b, "the other tab's change", "() => document.getElementById('nf-public').value === 'https://outpost.example.com'", 8)
        need(await b.input_value("#nf-webhook") == "https://example.com/hook", "the unsaved change is gone")
        await b.evaluate("() => document.getElementById('nf-save').onclick()"); await asyncio.sleep(0.5)
        now = await call(a, "GET", "/api/settings")
        need((now["notify_public_url"], now["notify_webhook_url"]) == ("https://outpost.example.com", "https://example.com/hook"), "one save undid the other")
    finally:
        await call(a, "POST", "/api/settings", {"notify": {"public_url": was.get("notify_public_url", ""), "webhook_url": was.get("notify_webhook_url", "")}})
        for p in (a, b): await p.evaluate("() => Guard.settingsReset()"); await go(p, "#/chat")

@check
async def shared_project_two_people(a, b, ph):
    sam = W["sam"]
    pid = (await call(a, "POST", "/api/projects", {"name": "Shared " + RUN, "instructions": "Be brief."}))["id"]
    await call(a, "POST", f"/api/projects/{pid}/share", {"user_id": W["sam_id"], "role": "edit"})
    for p in (a, sam):
        await go(p, "#/projects/" + pid); await shows(p, "the project", "(id) => page === 'project' && !!projectById(id)", arg=pid)
        await p.evaluate("(id) => openPjSettings(id)", pid); await p.wait_for_selector("#pj-edit-instr")
    await a.fill("#pj-edit-instr", "Always write tests."); await a.click("[data-act=project-save]"); await asyncio.sleep(1)
    await sam.click("#pj-set-body [data-psec=checks]"); await sam.select_option("[data-pf=fix_rounds]", "5"); await sam.click("[data-act=project-save]"); await asyncio.sleep(1)
    p = next(x for x in await call(a, "GET", "/api/projects") if x["id"] == pid)
    need(p["instructions"] == "Always write tests.", f"another setting put the old instructions back: {p['instructions']!r}")
    need(p["fix_rounds"] == 5, "the second person's change is not saved")
    # both change the instructions: the second is asked
    for q in (a, sam): await q.evaluate("(id) => openPjSettings(id)", pid); await asyncio.sleep(0.3)
    await a.fill("#pj-edit-instr", "Owner's rules."); await a.click("[data-act=project-save]"); await asyncio.sleep(1)
    await sam.fill("#pj-edit-instr", "Sam's rules."); await sam.click("[data-act=project-save]")
    await sam.wait_for_selector("#modal-ask:not(.hidden)", timeout=4000)
    p = next(x for x in await call(a, "GET", "/api/projects") if x["id"] == pid)
    need(p["instructions"] == "Owner's rules.", "overwritten without a question")
    await sam.click("#ask-no")
    need(await sam.input_value("#pj-edit-instr") == "Sam's rules.", "what was typed is gone")
    # both approve one task (a task in a shared project is still its owner's: the other person gets 404)
    tid = (await call(a, "POST", "/api/tasks", {"prompt": "Build a word counter CLI.", "planner": "claude", "cap_usd": 1, "project_id": pid}))["id"]
    await task_is(a, tid, "awaiting_approval")
    r = await asyncio.gather(*[call(q, "POST", f"/api/tasks/{tid}/approve", {}, ok=False) for q in (a, sam)])
    need(sorted(x["code"] for x in r) in ([200, 409], [200, 403], [200, 404]), f"{r}")
    await call(a, "POST", f"/api/tasks/{tid}/cancel", {}, ok=False)
    # the project is deleted while the other person has it open
    await sam.evaluate("() => closeModal('modal-pj-settings')")
    await call(a, "DELETE", f"/api/projects/{pid}")
    await shows(sam, "the page to say that the project is gone", "(id) => !location.hash.includes(id) || document.querySelector('#pj-conv').classList.contains('gone')", 10, pid)

@check
async def read_marks_from_two_tabs(a, b, ph):
    await a.evaluate("() => pjMarkSeen('t-one', new Date().toISOString())")
    await shows(b, "what the first tab marked", "() => (localStorage.getItem('outpost.taskSeen') || '').includes('t-one')", 5)  # WebKit hands it over a moment later
    await b.evaluate("() => pjMarkSeen('t-two', new Date().toISOString())")
    got = json.loads(await a.evaluate("() => localStorage.getItem('outpost.taskSeen')"))["seen"]
    need("t-one" in got and "t-two" in got, f"one tab forgot what the other had marked read: {list(got)}")

@check
async def another_person_signs_in_beside(a, b, ph):
    ctx = await W["browser"].new_context(ignore_https_errors=True)
    x = await ctx.new_page(); await x.goto(U + "/"); await sign_in(x, W["pw"])
    y = await tab(ctx)
    await y.evaluate("() => document.getElementById('btn-logout').click()"); await sign_in(y, "sam-password-1", W["sam_name"])
    async def other():
        try: return await x.evaluate("(n) => me && me.name === n", W["sam_name"])
        except Exception: return False  # it is loading again
    await until("the first tab to show who is signed in now", other, 10)
    await ctx.close()

async def sign_in(pg, pw, name=""):
    await pg.wait_for_selector("#pw")
    if name or await pg.is_visible("#login-name"): await pg.fill("#login-name", name or "admin")
    await pg.fill("#pw", pw); await pg.click("#login-form button[type=submit]")
    await pg.wait_for_function("() => typeof state !== 'undefined' && !!state && !!me.name", timeout=20000)

async def main():
    async with async_playwright() as p:
        br = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        W.update(browser=br, pw=open(E + "pw.txt").read().strip())
        desk = await br.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 860})
        # A browser of its own for the second lane. Playwright's WebKit on Linux speaks only HTTP/1.1, with a few
        # connections for all tabs of one browser, and every tab keeps one or two live streams open: with the tabs of both
        # lanes in one browser, requests waited for ever (2026-12-27). Chromium, Firefox and a real Safari use HTTP/2.
        desk2 = await br.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 860})
        phone = await br.new_context(ignore_https_errors=True, viewport={"width": 390, "height": 800}, has_touch=True)
        samc = await br.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 860})
        first = await desk.new_page(); await first.goto(U + "/")
        need((await first.evaluate(CALL, ["POST", "/api/login", {"password": W["pw"], "name": "admin"}]))["code"] == 200, "sign-in")
        W["sam_name"] = "sam" + RUN
        inv = await call(first, "POST", "/api/users", {"name": W["sam_name"], "role": "user"})
        W["sam_id"] = inv.get("id") or inv.get("user", {}).get("id") or next(u["id"] for u in (await call(first, "GET", "/api/users"))["users"] if u["name"] == W["sam_name"])
        for ctx, body, path in ((samc, {"password": "sam-password-1"}, "/api/invite/" + inv["invite"].split("/invite/")[1]), (phone, {"password": W["pw"], "name": "admin"}, "/api/login"), (desk2, {"password": W["pw"], "name": "admin"}, "/api/login")):
            q = await ctx.new_page(); await q.goto(U + "/"); r = await q.evaluate(CALL, ["POST", path, body]); need(r["code"] == 200, r); await q.close()
        tok = await call(first, "POST", "/api/apitokens", {"name": "manytabs " + RUN, "scope": "", "approve_held": True})
        import hashlib, ssl
        fp = hashlib.sha256(ssl.PEM_cert_to_DER_cert(ssl.get_server_certificate(("127.0.0.1", 18460)))).hexdigest()
        W["cli"] = {"OUTPOST_CONTROLLER": U, "OUTPOST_TOKEN": tok["token"], "OUTPOST_API_TOKEN": tok["token"], "OUTPOST_FINGERPRINT": fp}
        await first.close()
        W["sam"] = await tab(samc)
        todo = [f for f in CHECKS if not ONLY or any(w in f.__name__ for w in ONLY)]
        async def lane(desk):  # each lane has its own two tabs and phone; most of the time goes to waiting for answers
            a, b, ph = await tab(desk), await tab(desk), await tab(phone)
            while todo:
                if not await one(todo.pop(0), a, b, ph):
                    print("      the tabs of this lane do not answer any more: going on with new ones", flush=True)
                    a, b, ph = [await asyncio.wait_for(tab(c), 60) for c in (desk, desk, phone)]
        async def one(f, a, b, ph):
            """Runs one check. False when a tab stopped answering: a call to such a tab waits for ever, so all of them have a limit."""
            t = time.time()
            try: await asyncio.wait_for(f(a, b, ph), 240); print(f"ok    {f.__name__} ({time.time() - t:.0f} s)", flush=True); return True
            except Exception as e:
                FAILED.append(f.__name__); print(f"FAIL  {f.__name__}: {(str(e).splitlines() or ['no end after 240 s'])[0]}", flush=True)
            alive = True
            for name, q in (("a", a), ("b", b), ("phone", ph), ("sam", W["sam"])):
                try: print(f"      {name}: " + await asyncio.wait_for(tidy(q), 15), flush=True)
                except Exception as e: alive = False; print(f"      {name}: no answer ({type(e).__name__})", flush=True)
            return alive
        async def tidy(q):
            await q.unroute_all(behavior="ignoreErrors")
            return await q.evaluate("""() => { const open = [...document.querySelectorAll('.overlay:not(.hidden)')], said = location.hash + ' ' + open.map((m) => m.innerText.slice(0, 200)).join(' | ').replace(/\\s+/g, ' ');
              open.forEach((m) => m.classList.add('hidden')); const t = document.getElementById('chat-text'); if (t) t.value = ''; try { chatEditing = null; } catch (e) {} return said; }""")
        open(E + "fast", "w").close()  # the stand-in model answers in about two seconds instead of eight
        try: await asyncio.gather(*[lane(d) for d in (desk, desk2)])
        finally: os.remove(E + "fast")
        try: await asyncio.wait_for(br.close(), 30)
        except asyncio.TimeoutError: print("the browser did not close", flush=True)
    if ERRORS: print("page errors:", ERRORS)
    if FAILED or ERRORS: raise SystemExit("failed: " + ", ".join(FAILED or ["page errors"]))
    print("manytabs: all checks passed")
asyncio.run(main())
