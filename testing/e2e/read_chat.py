# Fixes from reading the chat files (docs/roadmap/web-read-chat.md): files, a skill and dictated words stay with their
# chat, /skill text sends, cards and refused sends give the text and the button back, a pinned node that is away stays the
# choice, and the smaller ones. Slow and refused answers are stubbed with page.route. Every check runs; all failures are listed.
import asyncio, json, os, sys, time
from playwright.async_api import async_playwright
from pwlaunch import launch, permissions, console_noise, BROWSER
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
MARK = "read_chat: "
CAD = {"models": [], "model_nodes": [{"id": "n", "name": "n", "model": "m"}], "render_nodes": ["n"]}
checks, bad = [], []

def check(fn):
    checks.append(fn)
    return fn

async def api(pg, method, path, body=None):
    return await pg.evaluate("([m, p, b]) => api(p, {method: m, ...(b ? {body: JSON.stringify(b)} : {})})", [method, path, body])

async def until(pg, js, arg=None, why="", ms=6000):
    end = time.monotonic() + ms / 1000
    while time.monotonic() < end:
        if await pg.evaluate(js, arg):
            return
        await pg.wait_for_timeout(50)
    raise AssertionError(why or js)

async def go(pg, chat=""):
    await pg.evaluate("(h) => { if (location.hash === h) chatOpen(pageArg); else location.hash = h; }", "#/chat" + ("/" + chat if chat else ""))
    await until(pg, "(i) => page === 'chat' && chatWant === i && (!i || (chatCur && chatCur.id === i && !chatCur.busy))", chat, "the chat did not open", 20000)

async def refuse(route, status=503, error="stubbed refusal"):
    await route.fulfill(status=status, content_type="application/json", body=json.dumps({"error": error}))

def on_post(fn):
    async def h(route):
        if route.request.method == "POST": await fn(route)
        else: await route.continue_()
    return h

async def attach(pg, name="secret.txt"):
    await pg.set_input_files("#chat-file", {"name": name, "mimeType": "text/plain", "buffer": b"for the first chat"})
    await until(pg, "() => chatImg.docs().length === 1", None, "the file was not attached")

async def busy(pg, on=True):  # the open chat looks as if it is answering, also when the page reads it again
    c = await pg.evaluate("() => chatCur"); url = "**/api/chats/" + c["id"]
    async def answering(route): await route.fulfill(json={**c, "busy": "answering"})
    if on: await pg.route(url, answering)
    else: await pg.unroute(url)
    await pg.evaluate("(b) => { chatCur.busy = b ? 'answering' : ''; chatButtons(); }", on)

@check
async def files_and_skill_stay(pg, a, b):  # CHAT-1, ARTIFACTS-5
    await go(pg, a); await attach(pg)
    await pg.evaluate("() => chatUserSkillSet({id: 'x', name: 'some-skill'})")
    await pg.evaluate("(i) => chatLoad(i)", a)
    assert await pg.evaluate("() => chatImg.docs().length === 1 && !!chatUserSkill"), "a reload of the same chat keeps them"
    await go(pg, b)
    assert await pg.evaluate("() => chatImg.docs().length === 0 && !chatUserSkill"), "they followed into the next chat"
    # what is attached right after the first message of a new chat goes along when that chat gets its id
    await go(pg); await pg.evaluate("() => chatBoxDone('', '', 'made-1')"); await attach(pg)
    await pg.evaluate("() => { chatReset('/made-1'); chatWant = 'made-1'; }"); kept = await pg.evaluate("() => { chatWant = ''; return chatImg.docs().length; }")
    assert kept == 1, "the new chat lost its file when it got its id"

@check
async def link_stays(pg, a, b):  # ARTIFACTS-5
    let = asyncio.Event()
    async def slow(route):
        await let.wait(); await route.fulfill(json={"name": "page.txt", "size": 3, "data": "data:text/plain;base64,YWJj", "web": True})
    await pg.route("**/api/chats/doc-url", slow)
    await go(pg, a); await pg.evaluate("() => { window._link = chatImg.addLink('https://example.com/x').then(() => { window._linked = true; }); }")
    await go(pg, b); let.set()
    await until(pg, "() => window._linked"); assert await pg.evaluate("() => chatImg.docs().length === 0"), "a link asked for in another chat landed here"

@check
async def slash_skill_sends(pg, a, b):  # CHAT-2
    sent = []
    async def take(route): sent.append(json.loads(route.request.post_data)); await refuse(route)
    await go(pg, a); await pg.evaluate("() => userSkillsLoad()")
    await pg.route("**/messages", on_post(take))
    await pg.fill("#chat-text", "/code-review please look"); await pg.press("#chat-text", "Enter")
    for _ in range(60):
        if sent: break
        await pg.wait_for_timeout(50)
    assert sent and sent[0]["text"] == "please look" and sent[0].get("skill"), f"/skill text did not send: {sent}"

async def cad_card(pg, text, cad=None):
    await pg.route("**/api/cad", on_post(refuse) if cad is None else cad)
    await go(pg); await pg.evaluate("() => { cadChatOnlyNew = false; cadInfo = null; }")
    await pg.fill("#chat-text", text); await pg.press("#chat-text", "Enter"); await pg.wait_for_selector("[data-sk=go]", timeout=5000)

async def cad_ok(route):
    if route.request.method == "POST": await refuse(route)
    else: await route.fulfill(json=CAD)

@check
async def make_it_again(pg, a, b):  # CHAT-3
    await cad_card(pg, "Make a 3D model of a 20 mm cube", cad_ok)
    await until(pg, "() => cadInfo && !document.querySelector('[data-sk=go]').disabled")
    seq = await pg.evaluate("() => toastSeq"); await pg.click("[data-sk=go]")
    await until(pg, "(n) => toastSeq > n", seq)
    await until(pg, "() => !document.querySelector('[data-sk=go]').disabled", None, "Make it stays off after a refusal", 1500)

@check
async def cancel_gives_text_back(pg, a, b):  # CHAT-5
    await cad_card(pg, "Make a 3D model of a bracket", cad_ok); await pg.click("[data-sk=cancel]")
    assert await pg.input_value("#chat-text") == "Make a 3D model of a bracket", "Cancel threw the text away"

@check
async def card_text_stays_in_its_chat(pg, a, b):
    await cad_card(pg, "Make a 3D model of a hook", cad_ok); await go(pg, b)
    assert await pg.locator("#chat-skill .skill-card").count() == 0 and await pg.input_value("#chat-text") == "", "the card followed into another chat"
    await go(pg); assert await pg.input_value("#chat-text") == "Make a 3D model of a hook", "its text is not in the chat it came from"

@check
async def answer_in_chat_keeps_box(pg, a, b):  # CHAT-16
    sent = []
    async def take(route): sent.append(json.loads(route.request.post_data)["text"]); await refuse(route)
    await cad_card(pg, "Make a 3D model of a lid", cad_ok)
    await pg.route("**/api/chats", on_post(take))
    await pg.fill("#chat-text", "typed meanwhile"); await pg.click("[data-sk=chat]")
    await until(pg, "() => !chatSending"); v = await pg.input_value("#chat-text")
    assert sent == ["Make a 3D model of a lid"] and "typed meanwhile" in v, (sent, v)

@check
async def card_sees_new_model(pg, a, b):  # CHAT-11
    now = {**CAD, "model_nodes": []}
    async def cad(route): await route.fulfill(json=now)
    await cad_card(pg, "Make a 3D model of a knob", cad)
    await until(pg, "() => document.querySelector('[data-sk=go]').disabled")
    now = CAD
    await until(pg, "() => !document.querySelector('[data-sk=go]').disabled", None, "Make it stays off once a model is loaded", 6000)
    now = {**CAD, "model_nodes": []}
    await pg.click("[data-sk=cancel]"); await pg.press("#chat-text", "Enter"); await pg.wait_for_selector("[data-sk=go]")
    await until(pg, "() => document.querySelector('[data-sk=go]').disabled", None, "the card is opened with what was known before", 1500)

@check
async def pinned_node_stays(pg, a, b):  # CHAT-4
    await go(pg, a)
    r = await pg.evaluate("""() => { const n = state.nodes.find((x) => x.online && x.heartbeat && x.heartbeat.loaded_model), box = $('chat-node'), out = [];
      box.value = n.id; n.online = false; fillChatNodes(); out.push(box.value === n.id, $('pick-btn').textContent.includes('offline'));
      chatOpen(null); out.push(box.value === 'auto'); box.value = n.id;
      n.online = true; fillChatNodes(); out.push(box.value === n.id, !$('pick-btn').textContent.includes('offline')); box.value = 'auto'; return out; }""")
    assert all(r), f"the node was away for a moment: {r}"

@check
async def queued_bar_stays(pg, a, b):  # CHAT-6
    await go(pg, a); await busy(pg)
    await pg.fill("#chat-text", MARK + "queued"); await pg.click("#chat-send"); await pg.wait_for_selector("#chat-queued:not(.hidden)", timeout=3000)
    await pg.unroute("**/api/chats/" + a)
    await go(pg); assert not await pg.is_visible("#chat-queued"), "the queued bar shows in a new chat"
    await go(pg, a); assert await pg.input_value("#chat-text") == MARK + "queued", "the queued text did not come back"

@check
async def command_takes_options(pg, a, b):  # CHAT-7
    await go(pg); await pg.evaluate("() => { chatPendingInstr = 'Answer in French'; chatPendingRun = true; chatButtons(); }")
    await pg.fill("#chat-text", "/status"); await pg.press("#chat-text", "Enter")
    await until(pg, "() => chatCur && !chatCur.busy", ms=15000); c = await pg.evaluate("() => [chatCur.instructions, chatCur.run_code]")
    assert c == ["Answer in French", True], c

@check
async def dictation_stays(pg, a, b):  # CHAT-8
    if BROWSER == "webkit": return  # no fake microphone there
    let = asyncio.Event()
    async def slow(route): await let.wait(); await route.fulfill(json={"text": "said in the first chat"})
    await pg.route("**/api/speech/transcribe", slow)
    await go(pg, a); await pg.evaluate("() => { $('chat-mic').classList.remove('hidden'); speechMicToggle(); }")
    await until(pg, "() => speechMic.st === 'rec'"); await pg.wait_for_timeout(1300) # long enough for the fake device to beep
    async with pg.expect_request("**/api/speech/transcribe", timeout=8000): await pg.evaluate("() => speechMicStop()")
    await go(pg, b); let.set(); await until(pg, "() => speechMic.st === 'idle'")
    assert await pg.input_value("#chat-text") == "", "the words landed in another chat"
    await go(pg, a); assert await pg.input_value("#chat-text") == "said in the first chat", "the words are not in their own chat"
    await pg.evaluate("() => speechMicToggle()"); await until(pg, "() => speechMic.st === 'rec'")
    await pg.evaluate("() => { location.hash = '#/nodes'; }")
    try: await until(pg, "() => speechMic.st !== 'rec'", None, "it goes on recording on another page", 2000)
    finally: await pg.evaluate("() => speechMicStop()"); await until(pg, "() => speechMic.st === 'idle'", ms=8000)

@check
async def focus_stays(pg, a, b):  # CHAT-9
    let = asyncio.Event()
    async def slow(route): await let.wait(); await route.fulfill(json={})
    await pg.route("**/messages", on_post(slow))
    await go(pg, a); await pg.fill("#chat-text", "slow one"); await pg.press("#chat-text", "Enter")
    await pg.evaluate("() => chatInstrOpen()"); await until(pg, "() => document.activeElement.id === 'chat-instr-text'"); let.set()
    await until(pg, "() => !chatSending && $('chat-text').value === ''", None, "the first message was not sent")
    assert await pg.evaluate("() => document.activeElement.id") == "chat-instr-text", "the caret jumped out of the dialog"
    await pg.evaluate("() => closeModal('modal-chat-instr')")
    await pg.fill("#chat-text", "by mouse"); await pg.click("#chat-send")
    try: await until(pg, "() => !chatSending && $('chat-text').value === ''")
    except AssertionError:
        raise AssertionError(await pg.evaluate("() => JSON.stringify({sending: !!chatSending, box: $('chat-text').value, busy: chatCur && chatCur.busy, queued: !!chatQueued, btn: $('chat-send').textContent + '|' + $('chat-send').title + '|' + $('chat-send').disabled, toast: $('toast').textContent, open: [...document.querySelectorAll('.overlay:not(.hidden)')].map((o) => o.id)})"))
    assert await pg.evaluate("() => document.activeElement.id") == "chat-text", "after a click on Send the box has the caret"

@check
async def export_partial(pg, a, b):  # CHAT-12
    await go(pg, a)
    t = await pg.evaluate("() => { const was = chatCur.messages; chatCur.messages = [{id: 'q', role: 'user', text: 'q'}, {id: 'p', role: 'assistant', error: 'stopped', partial: 'half an answer'}]; const t = chatExportMarkdown() + chatExportText(); chatCur.messages = was; return t; }")
    assert t.count("half an answer") == 2 and "> Stopped" in t, t

@check
async def countdown(pg, a, b):  # CHAT-14
    await go(pg, b)
    c = await api(pg, "GET", "/api/chats/" + a); c["busy"] = "answering"
    c["prompt"] = {"state": "action", "kind": "load_model", "title": "Load x", "seconds": 120, "deadline_ms": int(time.time() * 1000) + 20000, "id": "p1"}
    async def late(route): await route.fulfill(json=c)
    await pg.route("**/api/chats/" + a, late)
    await pg.evaluate("(i) => { location.hash = '#/chat/' + i; }", a); await pg.wait_for_selector("#chat-prompt-left", timeout=5000)
    n = int(await pg.inner_text("#chat-prompt-left")); assert 10 <= n <= 21, f"20 s are left, the card says {n}"
    await pg.evaluate("() => { chatCur.prompt = {...chatCur.prompt, id: 'p2', deadline_ms: Date.now() + 90000}; chatRender(); }") # comes up while the page watches, on a device whose clock is off
    n = int(await pg.inner_text("#chat-prompt-left")); assert n >= 118, f"a new card has all its time, it says {n}"

@check
async def edit_once(pg, a, b):  # CHAT-15
    n = []
    async def slow(route): n.append(1); await asyncio.sleep(0.4); await refuse(route)
    await go(pg, a); await pg.route("**/edit", on_post(slow))
    await pg.evaluate("() => { chatEditing = chatCur.messages[0].id; chatRender(); }")
    await pg.evaluate("() => { const b = document.querySelector('[data-edit-send]'); b.click(); b.click(); }")
    await until(pg, "() => { const b = document.querySelector('[data-edit-send]'); return b && !b.disabled && b.isConnected; }"); await pg.wait_for_timeout(500)
    assert len(n) == 1, f"sent {len(n)} times"
    assert await pg.locator("#chat-edit-text").count() == 1 and await pg.input_value("#chat-text") == "", "a refused edit stays open"
    await pg.click("[data-edit-cancel]")

@check
async def task_mode_button(pg, a, b):  # CHAT-17
    await go(pg, a); await busy(pg); await pg.fill("#chat-text", "do this")
    assert await pg.inner_text("#chat-send") == "Queue"
    await pg.click("#pj-mode [data-mode=task]"); await pg.fill("#chat-text", "do this now")
    assert await pg.inner_text("#chat-send") == "Start task" and await pg.is_enabled("#chat-send"), "Task mode says " + await pg.inner_text("#chat-send")
    await pg.click("#pj-mode [data-mode=ask]"); assert await pg.inner_text("#chat-send") == "Queue"
    await busy(pg, False)

@check
async def file_alone_queues(pg, a, b):  # CHAT-18
    await go(pg, a); await busy(pg); assert await pg.is_disabled("#chat-send")
    await attach(pg); assert await pg.is_enabled("#chat-send"), "a file alone cannot be queued"
    await busy(pg, False)

@check
async def queued_comes_back_whole(pg, a, b):  # CHAT-19
    await go(pg, a)
    await pg.evaluate("() => { chatUserSkill = {id: 'x', name: 'some-skill'}; chatReplySet(chatCur.messages[0].id); $('chat-text').value = 'queued one'; }"); await busy(pg)
    await pg.click("#chat-send"); once = await pg.evaluate("() => chatQueued.once")
    await pg.route("**/messages", on_post(refuse))
    await busy(pg, False); await pg.evaluate("() => chatQueueFlush()")
    async def whole(where):
        r = await pg.evaluate("() => [$('chat-text').value, chatUserSkill && chatUserSkill.id, !!chatReplyTo, $('chat-text')._send && $('chat-text')._send.id]")
        assert r == ["queued one", "x", True, once], (where, r)
    await whole("refused")
    await pg.evaluate("""() => { chatQueueSave({id: chatCur.id, once: chatQueueOnce, text: 'queued one', node: 'auto', images: [], docs: [], skill: 'x', with: chatUserSkill, reply_to: chatReplyTo});
      $('chat-text').value = ''; $('chat-text')._send = null; chatUserSkill = null; chatReplySet(''); chatQueueRestore(chatCur); }""".replace("chatQueueOnce", json.dumps(once)))
    await whole("after a reload")

@check
async def project_words(pg, a, b):  # CHAT-20, CHAT-21
    await go(pg, a)
    r = await pg.evaluate("() => { const out = [chatCommandsNow().some((c) => c.name === 'ssh')]; chatProject = 'p'; out.push(chatTryOn(chatCur.messages[0]).includes('Project planner on'), chatCommandsNow().some((c) => c.name === 'ssh')); chatProject = ''; return out; }")
    assert r == [True, False, False], r

@check
async def plain_user_words(pg, a, b):  # CHAT-22
    await go(pg)
    t = await pg.evaluate("""() => { const m = me, s = state, g = setupGone; try { me = {...m, role: 'user'}; setupGone = ['node', 'model'];
      state = {...s, nodes: s.nodes.map((n) => ({...n, heartbeat: {...n.heartbeat, loaded_model: ''}}))}; chatPickRender(); return $('chat-msgs').textContent; } finally { me = m; state = s; setupGone = g; chatPickRender(); } }""")
    assert "Ask an admin to load one" in t and "Set up a model" not in t, t

async def main():
    async with async_playwright() as p:
        br = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None,
                          args=["--use-fake-device-for-media-stream", "--use-fake-ui-for-media-stream"])
        ctx = await br.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 860}, permissions=permissions("microphone") if BROWSER != "webkit" else [])
        pg = await ctx.new_page(); errs = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#side-tasks"); await until(pg, "() => state && me && me.role && state.nodes.some((n) => n.online && n.heartbeat && n.heartbeat.loaded_model)", ms=20000)
        before = {c["id"] for c in await api(pg, "GET", "/api/chats")}
        a, b = [(await api(pg, "POST", "/api/chats", {"text": "/status", "command": True}))["id"] for _ in range(2)]  # a command needs no model, so no waiting
        only = sys.argv[1:]
        try:
            for fn in checks:
                if only and fn.__name__ not in only: continue
                t0 = time.monotonic()
                try: await fn(pg, a, b)
                except Exception as e: bad.append(fn.__name__); print(f"FAILED {fn.__name__}: {str(e)[:300]}")
                if os.environ.get("TIMES"): print(f"{fn.__name__} {time.monotonic() - t0:.1f} s")
                await pg.unroute_all(behavior="ignoreErrors")
                await pg.evaluate("""() => { chatProject = ''; if (chatQueued) { chatQueueForget(chatQueued.id); chatQueued = null; } chatImg.clear(); chatUserSkill = chatSkill = skillCardState = null; chatReplySet('');
                  document.querySelectorAll('.overlay:not(.hidden)').forEach((o) => closeModal(o.id)); $('chat-text').value = ''; $('chat-text')._send = null; BoxKeep.save(); }""")
        finally:
            for c in await api(pg, "GET", "/api/chats"):
                if c["id"] not in before: await api(pg, "DELETE", "/api/chats/" + c["id"])
        await br.close()
        if errs: bad.append("page errors"); print("page errors:", errs)
    if bad: print(f"read_chat: {len(bad)} failed: {', '.join(bad)}"); sys.exit(1)
    print("read_chat: ok")

asyncio.run(main())
