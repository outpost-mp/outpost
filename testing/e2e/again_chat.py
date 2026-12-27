# Chat page, message box, dictation, compare and preview: what the second full read of the code found. Each check says what the
# person saw. Everything it makes is deleted again.
import asyncio, json, os, time
from playwright.async_api import async_playwright
from pwlaunch import BROWSER, launch, console_noise, permissions
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
PW = open(E + "pw.txt").read().strip()
JS = "application/json"

async def until(pg, expr, ms=15000):
    for _ in range(ms // 100):
        if await pg.evaluate(expr):
            return
        await pg.wait_for_timeout(100)
    raise AssertionError("timed out: " + expr)

async def new_chat(pg, text="Name one colour."):
    # A chat with one answered question, made without the page.
    id = await pg.evaluate("async (text) => (await post('/api/chats', { text, node: 'auto' })).id", text)
    for _ in range(300):
        if await pg.evaluate("async (id) => { const c = await api('/api/chats/' + id); return !c.busy && c.messages.length > 1; }", id):
            return id
        await pg.wait_for_timeout(200)
    raise AssertionError("no answer in " + id)

async def show(pg, id):
    await pg.evaluate("(h) => { location.hash = h; }", "#/chat" + ("/" + id if id else ""))
    await until(pg, f"page === 'chat' && chatWant === '{id}'" + (f" && chatCur && chatCur.id === '{id}'" if id else " && !chatCur"))

class Held:
    # Holds the answer to a request until go() is called.
    def __init__(self, status=None, body=None):
        self.ev, self.hits, self.status, self.body = asyncio.Event(), 0, status, body
    async def __call__(self, r):
        self.hits += 1
        await self.ev.wait()
        if self.status:
            await r.fulfill(status=self.status, content_type=JS, body=json.dumps(self.body))
        else:
            await r.continue_()
    def go(self): self.ev.set()

async def hit(pg, h):
    for _ in range(80):
        if h.hits: return
        await pg.wait_for_timeout(50)
    raise AssertionError("the request was not made")

async def edit_kept(pg):
    # A message was being edited, another page was opened for a moment: the edit was gone.
    a, b = await new_chat(pg), await new_chat(pg)
    await show(pg, a); await pg.click("#chat-msgs [data-edit]"); await pg.fill("#chat-edit-text", "Name one colour of the rainbow")
    await pg.evaluate("() => { location.hash = '#/nodes'; }"); await until(pg, "page === 'nodes'")
    await show(pg, b)
    assert not await pg.locator("#chat-edit-text").count(), "the edit follows into another chat"
    await show(pg, a); await pg.wait_for_timeout(300)
    got = await pg.input_value("#chat-edit-text") if await pg.locator("#chat-edit-text").count() else None
    assert got == "Name one colour of the rainbow", f"the edit is gone: {got!r}"
    await pg.click("[data-edit-cancel]"); await show(pg, b); await show(pg, a)
    assert not await pg.locator("#chat-edit-text").count(), "a cancelled edit came back"

async def edit_refused(pg):
    # An edit was sent, another chat opened, and then the edit was refused: its text was gone.
    a, b = await new_chat(pg), await new_chat(pg); await show(pg, a)
    await pg.click("#chat-msgs [data-edit]"); await pg.fill("#chat-edit-text", "Name one colour of the rainbow")
    h = Held(500, {"error": "no"}); await pg.route("**/api/chats/*/edit", h)
    await pg.click("[data-edit-send]"); await hit(pg, h); await show(pg, b); h.go(); await pg.wait_for_timeout(400)
    await pg.unroute("**/api/chats/*/edit"); await show(pg, a); await pg.wait_for_timeout(300)
    got = await pg.input_value("#chat-edit-text") if await pg.locator("#chat-edit-text").count() else None
    assert got == "Name one colour of the rainbow", f"the refused edit is gone: {got!r}"

async def new_options_kept(pg):
    # Instructions saved for a chat not started yet were gone after a look at another page.
    await show(pg, ""); await pg.click("#chat-instr-btn"); await pg.fill("#chat-instr-text", "Answer in French"); await pg.click("#chat-instr-save")
    await pg.evaluate("() => { location.hash = '#/nodes'; }"); await until(pg, "page === 'nodes'"); await show(pg, "")
    got = await pg.evaluate("chatPendingInstr"); assert got == "Answer in French", f"instructions for the new chat: {got!r}"
    a = await new_chat(pg); await show(pg, a); await show(pg, "")
    assert await pg.evaluate("chatPendingInstr") is None, "they went on to another new chat"

async def command_place(pg):
    # /status in a new chat, another chat opened before the answer: the page jumped away from it.
    a = await new_chat(pg); await show(pg, "")
    h = Held(); await pg.route("**/api/chats", h)
    await pg.fill("#chat-text", "/status"); await pg.press("#chat-text", "Enter"); await hit(pg, h)
    await show(pg, a); h.go(); await pg.wait_for_timeout(900); await pg.unroute("**/api/chats")
    now = await pg.evaluate("chatWant"); assert now == a, f"the page left the chat that was opened for {now}"

async def command_typed_after(pg):
    # What was typed after a command in a new chat stayed behind in New chat when the chat was there.
    await show(pg, ""); h = Held(); await pg.route("**/api/chats", h)
    await pg.fill("#chat-text", "/status"); await pg.press("#chat-text", "Enter"); await hit(pg, h)
    await pg.fill("#chat-text", "and then this"); h.go(); await until(pg, "chatCur && chatCur.messages.length > 0"); await pg.unroute("**/api/chats")
    got = await pg.input_value("#chat-text"); assert got == "and then this", f"typed after the command: {got!r}"
    await pg.fill("#chat-text", "")

async def command_refused(pg):
    # A command that was refused after another chat was opened landed in that chat's box.
    a, b = await new_chat(pg), await new_chat(pg); await show(pg, b); h = Held(409, {"error": "busy"}); await pg.route("**/api/chats/*/command", h)
    await pg.fill("#chat-text", "/status"); await pg.press("#chat-text", "Enter"); await hit(pg, h)
    await show(pg, a); h.go(); await pg.wait_for_timeout(400); await pg.unroute("**/api/chats/*/command")
    got = await pg.input_value("#chat-text"); assert got == "", f"in the other chat's box: {got!r}"
    await show(pg, b); got = await pg.input_value("#chat-text"); assert got == "/status", f"in its own box: {got!r}"
    await pg.fill("#chat-text", "")

async def load_on(pg):
    # "/load on <node>" asked the controller for a model called "on <node>" instead of opening the dialog for that node.
    a = await new_chat(pg); await show(pg, a); sent = []
    async def take(r): sent.append(r.request.post_data); await r.fulfill(status=409, content_type=JS, body='{"error":"no"}')
    await pg.route("**/api/chats/*/command", take)
    name = await pg.evaluate("nodeName(state.nodes.find((n) => n.online))")
    await pg.fill("#chat-text", "/load on " + name); await pg.press("#chat-text", "Enter"); await pg.wait_for_timeout(600)
    await pg.unroute("**/api/chats/*/command")
    assert not sent, sent
    assert await pg.evaluate("!$('modal-load').classList.contains('hidden')"), "no dialog"
    await pg.evaluate("() => closeModal('modal-load')"); await pg.fill("#chat-text", "")

async def branch_once(pg):
    # Two clicks on Branch made two copies of the chat.
    a = await new_chat(pg); await show(pg, a)
    n = "async () => (await api('/api/chats')).length"
    before = await pg.evaluate(n); await pg.dblclick("#chat-msgs [data-branch]"); await pg.wait_for_timeout(800)
    got = await pg.evaluate(n) - before; assert got == 1, f"{got} new chats"

async def branch_place(pg):
    # Another chat opened before the branch was there: the page jumped away from it.
    a, b = await new_chat(pg), await new_chat(pg); await show(pg, a); h = Held(); await pg.route("**/api/chats/*/branch", h)
    await pg.click("#chat-msgs [data-branch]"); await hit(pg, h); await show(pg, b); h.go(); await pg.wait_for_timeout(700)
    await pg.unroute("**/api/chats/*/branch")
    now = await pg.evaluate("chatWant"); assert now == b, "the page left the chat that was opened"

async def quote_kept(pg):
    # Reply pressed on an answer while a message was still on its way: the quote was thrown away.
    a = await new_chat(pg); await show(pg, a); h = Held(); await pg.route("**/api/chats/*/messages", h)
    await pg.fill("#chat-text", "Name another."); await pg.press("#chat-text", "Enter"); await hit(pg, h)
    await pg.click("#chat-msgs .chat-answer [data-reply]"); h.go(); await until(pg, "chatCur.messages.length > 2"); await pg.unroute("**/api/chats/*/messages")
    assert await pg.evaluate("chatReplyTo === chatCur.messages[1].id"), "the quote is gone"
    await pg.click("[data-reply-clear]"); await until(pg, "!chatCur.busy", 60000)

async def queued_files(pg):
    # A queued message came back into the box without its picture and document, and nothing said so.
    a, b = await new_chat(pg), await new_chat(pg); await show(pg, a)
    await pg.evaluate("""() => { const c = document.createElement('canvas'); c.width = c.height = 8;
      chatQueueTake('what is this', [{ name: 'dot.png', data: c.toDataURL('image/png') }], [{ name: 'a.txt', data: textDataURL('hello') }]); }""")
    await show(pg, b); await show(pg, a); await until(pg, "$('chat-text').value === 'what is this'")
    got = await pg.evaluate("[chatImg.payload().map((x) => x.name), chatImg.docs().map((x) => x.name)]")
    assert got == [["dot.png"], ["a.txt"]], f"back in the box: {got}"
    assert await pg.locator("#chat-imgs .img-chip").count() == 1 and "5 B" in await pg.inner_text("#chat-imgs"), await pg.inner_text("#chat-imgs")
    await pg.evaluate("() => chatImg.clear()"); await pg.fill("#chat-text", "")

async def queued_refused(pg):
    # A queued message with a picture was refused: it stayed "Queued, sends when the answer ends" with no answer to wait for.
    a = await new_chat(pg); await show(pg, a)
    async def no(r): await r.fulfill(status=500, content_type=JS, body='{"error":"no"}')
    await pg.route("**/api/chats/*/messages", no)
    await pg.evaluate("""async () => { const c = document.createElement('canvas'); c.width = c.height = 8;
      chatQueueTake('what is this', [{ name: 'dot.png', data: c.toDataURL('image/png') }], []); await chatQueueFlush(); }""")
    got = await pg.evaluate("[!!chatQueued, $('chat-text').value, chatImg.payload().length]")
    await pg.evaluate("() => { chatImg.clear(); chatQueued = null; chatQueueForget(chatCur.id); chatButtons(); }"); await pg.fill("#chat-text", "")
    assert got == [False, "what is this", 1], f"still queued, box, pictures: {got}"

async def edit_reload(pg):
    # The page was reloaded while a message was being edited: the edit was gone.
    a = await new_chat(pg); await show(pg, a); await pg.click("#chat-msgs [data-edit]"); await pg.fill("#chat-edit-text", "Name two colours")
    await pg.reload(); await until(pg, "typeof chatCur !== 'undefined' && !!chatCur"); await pg.wait_for_timeout(300)
    got = await pg.input_value("#chat-edit-text") if await pg.locator("#chat-edit-text").count() else None
    assert got == "Name two colours", f"after a reload: {got!r}"
    await pg.click("[data-edit-send]"); await until(pg, "!chatEditing && chatCur.messages[0].text === 'Name two colours' && !chatCur.busy", 60000)
    await show(pg, ""); await show(pg, a); assert not await pg.locator("#chat-edit-text").count(), "a sent edit came back"

async def not_loaded(pg):
    # Instructions and Run code set while the chat was still loading said "saved" and were thrown away.
    a, b = await new_chat(pg), await new_chat(pg); await show(pg, b)
    h = Held(); await pg.route("**/api/chats/" + a, h)
    await pg.evaluate("(h) => { location.hash = h; }", "#/chat/" + a); await hit(pg, h)
    await pg.evaluate("() => chatRunToggle()"); await pg.wait_for_timeout(200)
    shown = await pg.evaluate("$('chat-run').getAttribute('aria-pressed')")
    await pg.click("#chat-instr-btn"); await pg.wait_for_timeout(200)
    opened = await pg.evaluate("!$('modal-chat-instr').classList.contains('hidden')")
    h.go(); await until(pg, f"chatCur && chatCur.id === '{a}'"); await pg.unroute("**/api/chats/" + a)
    await pg.evaluate("() => closeModal('modal-chat-instr')")
    assert shown == "false" and not opened, f"run code shown on: {shown}, dialog opened: {opened}"

async def note_chip(pg):
    # A reason picked under a thumbs-down replaced what had been typed there.
    a = await new_chat(pg); await show(pg, a)
    await pg.evaluate("async () => { const m = chatCur.messages[1]; chatReactNote = m.id; await chatDo('react', { msg_id: m.id, react: '👎' }); }")
    await pg.click("[data-react-why='Too long']"); await pg.click("[data-react-why='Wrong']")
    assert await pg.input_value("#react-note-text") == "Wrong"
    await pg.fill("#react-note-text", "red is a colour too"); await pg.click("[data-react-why='Wrong']")
    got = await pg.input_value("#react-note-text"); assert "red is a colour too" in got and "Wrong" in got, got

async def compare_again(pg):
    # One lost request while two models answered, and Compare stopped following them: the answers never came.
    n = 0
    async def poll(r):
        nonlocal n
        n += 1
        if n == 2: await r.abort(); return
        side = {"model": "m", "node": "n", "status": "done" if n > 2 else "working", "text": "the answer" if n > 2 else ""}
        await r.fulfill(status=200, content_type=JS, body=json.dumps({"id": "cmp1", "done": n > 2, "sides": [side, side]}))
    async def start(r): await r.fulfill(status=200, content_type=JS, body='{"id":"cmp1"}')
    await pg.route("**/api/compare/cmp1", poll); await pg.route("**/api/compare", start)
    await pg.evaluate("""() => { openModal('modal-compare'); for (const [id, v] of [['cmp-a', 'x'], ['cmp-b', 'y']]) { $(id).add(new Option(v, v)); $(id).value = v; } $('cmp-prompt').value = 'hi'; $('cmp-run').click(); }""")
    await pg.wait_for_timeout(6000)
    text, run = await pg.inner_text("#cmp-cols"), await pg.is_enabled("#cmp-run")
    await pg.unroute("**/api/compare/cmp1"); await pg.unroute("**/api/compare")
    await pg.evaluate("() => { closeModal('modal-compare'); $('cmp-prompt').value = ''; $('cmp-cols').classList.add('hidden'); cmpId = null; }")
    assert "the answer" in text and run, f"after one lost request: {text!r}"

async def dictation_part(pg):
    if BROWSER == "webkit": return  # no fake microphone there
    # A long dictation of which one part failed: all of it was thrown away, also what had been understood.
    await show(pg, ""); n = 0
    async def tr(r):
        nonlocal n
        n += 1
        await (r.fulfill(status=200, content_type=JS, body='{"text":"the first half"}') if n == 1 else r.fulfill(status=503, content_type=JS, body='{"error":"no node is free"}'))
    await pg.route("**/api/speech/transcribe", tr)
    await pg.evaluate("""() => { window.__sd = speechDecode; window.__sp = speechPieces; window.speechDecode = async () => { const p = new Float32Array(16000 * 40); for (let i = 0; i < p.length; i++) p[i] = Math.sin(i / 10) / 2; return p; };
      speechDecode = window.speechDecode; }""")
    await pg.click("#chat-mic"); await pg.wait_for_selector("#chat-mic.rec"); await pg.wait_for_timeout(600); await pg.click("#chat-mic")
    await until(pg, "speechMic.st === 'idle'"); await pg.unroute("**/api/speech/transcribe")
    got, said = await pg.input_value("#chat-text"), await pg.inner_text("#toast")
    await pg.evaluate("() => { speechDecode = window.__sd; }"); await pg.fill("#chat-text", "")
    assert got.strip() == "the first half", f"in the box: {got!r}, said: {said!r}"
    assert "no node is free" in said.lower(), said

async def box_keys(pg):
    # Shift+Tab at the start of a list line sent the caret to the end of the text.
    await show(pg, ""); await pg.fill("#chat-text", "  - one\n- two"); await pg.evaluate("() => { $('chat-text').focus(); $('chat-text').setSelectionRange(0, 0); }")
    await pg.keyboard.press("Shift+Tab")
    got = await pg.evaluate("[$('chat-text').value, $('chat-text').selectionStart]"); assert got == ["- one\n- two", 0], got

async def paste_address(pg):
    # An address pasted over a selected address made a link of the two instead of replacing it.
    await show(pg, ""); await pg.fill("#chat-text", "https://old.example.com"); await pg.evaluate("""() => { const t = $('chat-text'); t.focus(); t.select();
      const d = new DataTransfer(); d.setData('text/plain', 'https://new.example.com'); const e = new ClipboardEvent('paste', { clipboardData: d, bubbles: true, cancelable: true }); window.__took = !t.dispatchEvent(e); }""")
    assert not await pg.evaluate("window.__took"), await pg.input_value("#chat-text")
    await pg.fill("#chat-text", "")

async def up_arrow(pg):
    # The Up arrow brought back something typed long ago instead of the message that was just sent (one that came back after a reload).
    a = await new_chat(pg); await show(pg, a); await pg.fill("#chat-text", "older words"); await pg.fill("#chat-text", "")
    await pg.fill("#chat-text", "the last message"); await pg.wait_for_timeout(400); await pg.reload(); await until(pg, "!!chatCur && $('chat-text').value === 'the last message'"); await pg.press("#chat-text", "Enter"); await until(pg, "$('chat-text').value === '' && !chatCur.busy && chatCur.messages.length > 3", 60000)
    await pg.press("#chat-text", "ArrowUp"); got = await pg.input_value("#chat-text"); await pg.fill("#chat-text", "")
    assert got == "the last message", got

async def signin_node(pg):
    # Signed in on a link to a chat: the chat's own node was shown as Auto, and the next message went to any node.
    a = await new_chat(pg)
    node = await pg.evaluate("state.nodes.find((n) => n.online && n.heartbeat && n.heartbeat.loaded_model).id")
    await pg.evaluate("async ([a, node]) => { await post(`/api/chats/${a}/messages`, { text: 'Name a shape.', node }); }", [a, node])
    await until(pg, f"(async () => !(await api('/api/chats/{a}')).busy)()", 60000)
    c = await pg.context.browser.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 860}); p2 = await c.new_page()
    await p2.goto(U + "/#/chat/" + a); await p2.fill("#pw", PW)
    async def late(r): await asyncio.sleep(1.5); await r.continue_()
    await p2.route("**/api/state", late); await p2.route("**/api/state/events*", late)
    await p2.click("button[type=submit]"); await until(p2, "!!state && !!chatCur"); await p2.wait_for_timeout(800)
    got = await p2.evaluate("[chatCur.node, $('chat-node').value]"); await p2.unroute_all(behavior="ignoreErrors"); await c.close()
    assert got == [node, node], f"the chat's node and the one that is picked: {got}"

async def preview_save(pg):
    # Save to project offered projects that are shared for use only, and the controller then refused.
    await show(pg, "")
    await pg.evaluate("""() => { window.__p = projects; window.__sp = setProjects; setProjects = () => {}; projects = [{ id: 'p1', name: 'Mine' }, { id: 'p2', name: 'Read only', role: 'use' }, { id: 'p3', name: 'Shared', role: 'edit' }];
      pvShow([{ kind: 'md', name: 'a.md', text: '# hi', ver: 1 }], 0); pvSaveOpen(); }""")
    got = await pg.evaluate("[...$('pv-save-proj').options].map((o) => o.text)")
    only = await pg.evaluate("() => { closeModal('modal-pv-save'); projects = [projects[1]]; pvDraw(); return $('pv-save').classList.contains('hidden'); }")
    await pg.evaluate("() => { pvClose(); setProjects = window.__sp; projects = window.__p; }")
    assert got == ["Mine", "Shared"], got
    assert only, "the button shows with no project to save to"

async def preview_name(pg):
    # Save to project with an empty file name did nothing and said nothing.
    await show(pg, "")
    said = await pg.evaluate("""async () => { pvShow([{ kind: 'md', name: 'a.md', text: '# hi', ver: 1 }], 0); $('toast').textContent = ''; $('pv-save-path').value = ' '; $('pv-save-proj').innerHTML = '<option value="p1">'; $('pv-save-proj')._h = null; await pvSave(); pvClose(); return $('toast').textContent; }""")
    assert said, "Save without a file name says nothing"

async def preview_blank(pg):
    # Preview, Code and Preview pressed quickly: the preview could stay empty.
    await show(pg, "")
    await pg.evaluate("() => pvShow([{ kind: 'html', name: 'a.html', text: '<!doctype html><html><body><h1>one</h1></body></html>', ver: 1 }, { kind: 'html', name: 'a.html', text: '<!doctype html><html><body><h1>two</h1></body></html>', ver: 2 }], 0)")
    bad = []
    for ms in range(0, 60, 2):
        await pg.evaluate("(ms) => new Promise((ok) => { pvCur.i = 0; pvDraw(); setTimeout(() => { pvCur.i = 1; pvDraw(); ok(); }, ms); })", ms)
        await pg.wait_for_timeout(350)
        f = [f for f in pg.frames if "/preview/frame" in f.url]
        t = (await f[0].evaluate("document.body ? document.body.innerText : ''")).strip() if f else "no frame"
        if t != "two": bad.append((ms, t))
    await pg.evaluate("() => pvClose()"); assert not bad, bad

STEPS = [edit_kept, edit_refused, edit_reload, new_options_kept, command_place, command_typed_after, command_refused, load_on, branch_once, branch_place, quote_kept, queued_files, queued_refused, not_loaded, note_chip, compare_again, dictation_part, box_keys, paste_address, up_arrow, signin_node, preview_save, preview_name, preview_blank]

async def main():
    only = os.environ.get("ONLY", "").split(",") if os.environ.get("ONLY") else None
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None, args=["--no-sandbox", "--use-fake-device-for-media-stream", "--use-fake-ui-for-media-stream"])
        pg = await (await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 860}, permissions=permissions("microphone"))).new_page()
        errs, bad = [], []; pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", PW); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text"); await until(pg, "!!state && !!me.id")
        was = await pg.evaluate("async () => (await api('/api/chats')).map((c) => c.id)")
        open(E + "fast", "w").close()  # the stand-in model answers in about two seconds instead of eight
        for step in STEPS:
            if only and step.__name__ not in only: continue
            t0 = time.time()
            try: await step(pg); print("ok", step.__name__, f"{time.time() - t0:.1f} s")
            except Exception as e: bad.append(step.__name__); print("FAIL", step.__name__ + ":", str(e)[:400].replace("\n", " "))
            await pg.unroute_all(behavior="ignoreErrors")
            await pg.evaluate("() => { document.querySelectorAll('.overlay:not(.hidden)').forEach((o) => closeModal(o.id)); $('chat-text').value = ''; BoxKeep.save(); }")
        await pg.evaluate("async (was) => { for (const c of await api('/api/chats')) if (!was.includes(c.id)) await api('/api/chats/' + c.id, { method: 'DELETE' }); }", was)
        os.remove(E + "fast")
        await b.close()
        assert not errs and not bad, (bad, errs)
        print("again_chat ok")
asyncio.run(main())
