# Web page faults from the whole-repo read of 2026-12-29 (docs/roadmap/fable-web-faults.md): one check each, all
# failures listed. Slow and refused answers are stubbed with page.route.
import asyncio, os, sys, time
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
checks, bad = [], []

def check(fn):
    checks.append(fn)
    return fn

async def until(pg, js, arg=None, why="", ms=6000):
    end = time.monotonic() + ms / 1000
    while time.monotonic() < end:
        if await pg.evaluate(js, arg):
            return
        await pg.wait_for_timeout(50)
    raise AssertionError(why or js)

async def api(pg, method, path, body=None):
    return await pg.evaluate("([m, p, b]) => api(p, {method: m, ...(b ? {body: JSON.stringify(b)} : {})})", [method, path, body])

async def go(pg, hash, ready, arg=None):
    await pg.evaluate("(h) => { location.hash = h; }", hash)
    await until(pg, ready, arg, "did not open " + hash, 20000)

async def plain(pg, chat):
    await go(pg, "#/chat/" + chat, "(i) => page === 'chat' && chatCur && chatCur.id === i && !chatCur.busy && !chatProject", chat)

async def project(pg, pid):
    await go(pg, "#/projects/" + pid, "(i) => page === 'project' && chatProject === i", pid)

@check
async def storage_blocked(pg, chat, pid):  # W1-1
    await pg.evaluate("""() => { const g = Storage.prototype.getItem, s = Storage.prototype.setItem;
      window._unblock = () => { Storage.prototype.getItem = g; Storage.prototype.setItem = s; };
      Storage.prototype.getItem = function (k) { if (k === 'lost-later') throw new Error('blocked'); return g.call(this, k); };
      Storage.prototype.setItem = function (k, v) { if (k === 'lost-later') throw new Error('full'); return s.call(this, k, v); }; }""")
    try:
        await pg.evaluate("() => renderAll()")
        await pg.evaluate("() => { state.lost_chats = [{id: 'gone', title: 'x'}]; renderLost(); }")
        assert await pg.locator("#lost-banner").is_visible(), "the notice did not show"
        await pg.click("[data-lost=later]")
        assert not await pg.locator("#lost-banner").is_visible(), "Not now left the notice up"
    finally:
        await pg.evaluate("() => { window._unblock(); state.lost_chats = []; renderLost(); }")

async def file_beside(pg):
    await pg.evaluate("""() => { document.querySelector('#chat-msgs').insertAdjacentHTML('beforeend', '<a id="t-file" href="/api/t-file.txt" download="t-file.txt">t-file.txt</a>');
      fv.list = [{url: '/api/t-file.txt', dl: '/api/t-file.txt', name: 't-file.txt', file: 't-file.txt', kind: 'text'}]; fv.i = 0; fv.to = 'chat'; fvStart(); fvBeside('right'); }""")
    await until(pg, "() => fv.el && fv.side")

@check
async def escape_beside_a_file(pg, chat, pid):  # W1-2
    await plain(pg, chat)
    await pg.route("**/api/t-file.txt", lambda r: r.fulfill(status=200, content_type="text/plain", body="words"))
    await file_beside(pg)
    await pg.fill("#chat-text", "/")
    await pg.locator("#chat-text").press("End")
    await pg.evaluate("() => $('chat-text').dispatchEvent(new Event('input', {bubbles: true}))")
    await until(pg, "() => !document.querySelector('#chat-cmd-menu').classList.contains('hidden')", None, "the command list did not open")
    await pg.press("#chat-text", "Escape")
    assert await pg.evaluate("() => !!fv.el"), "Esc for the command list closed the file"
    assert await pg.evaluate("() => document.querySelector('#chat-cmd-menu').classList.contains('hidden')"), "the command list stayed open"
    await pg.fill("#chat-text", "")
    await pg.evaluate("() => $('chat-text').dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', keyCode: 229, bubbles: true}))")
    assert await pg.evaluate("() => !!fv.el"), "Esc of an input method closed the file"
    for name, open_it, shut in [("the ＋ menu", "() => $('chat-plus').click()", "() => $('chat-plus-menu').classList.contains('hidden')"),
                                ("the help card", "() => chatHelpShow()", "() => !$('chat-cmd').firstChild")]:
        await pg.evaluate(open_it)
        await pg.focus("#chat-text") if name == "the help card" else None
        await pg.keyboard.press("Escape")
        assert await pg.evaluate("() => !!fv.el"), f"Esc for {name} closed the file"
        await until(pg, shut, None, f"Esc did not close {name}")
    await pg.focus("#chat-text"); await pg.keyboard.press("Escape")
    assert await pg.evaluate("() => !fv.el"), "with nothing else open, Esc did not close the file"

@check
async def help_card_switch(pg, chat, pid):  # W1-3
    await plain(pg, chat); await pg.evaluate("() => chatHelpShow()")
    t = await pg.inner_text("#chat-cmd")
    assert "Ask | Task | Research" in t, "a plain chat is not told about its switch"
    await project(pg, pid); await pg.evaluate("() => chatHelpShow()")
    t = await pg.inner_text("#chat-cmd")
    assert "switch above the box" not in t, "a project chat is told about a switch it does not have"
    assert "Start as a task" in t and "Research" in t, "a project chat is not told where Task and Research are"
    await pg.evaluate("() => chatHelpClose()")

@check
async def send_button_follows_mode(pg, chat, pid):  # W1-4
    await project(pg, pid)
    await pg.evaluate("() => { chatCur = {id: 'none', busy: 'answering', messages: []}; chatQueued = {id: 'none', text: 'first'}; $('chat-text').value = 'next'; chatButtons(); }")
    send = pg.locator("#chat-send")
    assert await send.is_disabled(), "setup: a second message cannot be queued"
    await pg.click("#chat-plus"); await pg.click('[data-sk-menu="mode-task"]')
    assert await send.inner_text() == "Start task" and await send.is_enabled(), "Start as a task left the button as drawn for Ask"
    assert await send.get_attribute("title") is None, "the button still says the message waits"
    await pg.click('[data-sk-chip="mode"]')
    assert await send.inner_text() == "Queue" and await send.is_disabled(), f"removing the chip left: {await send.inner_text()}"
    await pg.evaluate("() => { chatQueued = null; chatCur = null; $('chat-text').value = ''; chatButtons(); }")

async def saved_chat(pg, chat, msgs):
    await plain(pg, chat)
    await pg.evaluate("(m) => { chatCur.messages = m; chatCur.busy = ''; chatRender(); }", msgs)

@check
async def held_redraw_keeps_buttons_off(pg, chat, pid):  # W1-5
    q = {"id": "u1", "role": "user", "text": "hello"}
    a = {"id": "a1", "role": "assistant", "text": "hi"}
    await saved_chat(pg, chat, [q, a])
    await pg.locator("#chat-msgs [data-copy-msg]").first.hover(force=True)
    await pg.mouse.down()
    try:
        await pg.evaluate("() => { chatCur.busy = 'answering'; chatCur.messages.push({id: 'u2', role: 'user', text: 'again'}); chatRender(); }")
        assert await pg.locator("#chat-msgs [data-mid=u2]").count() == 0, "setup: the redraw was not held"
    finally:
        await pg.mouse.up()
    await until(pg, "() => !!document.querySelector('#chat-msgs [data-mid=u2]')", None, "the held redraw never came")
    on = await pg.evaluate("() => [...document.querySelectorAll('#chat-msgs [data-idle]')].filter((b) => !b.disabled).length")
    assert on == 0, f"{on} buttons are on during an answer"

@check
async def menu_edit_like_button(pg, chat, pid):  # W1-6
    msgs = [{"id": "u1", "role": "user", "text": "started a thread", "threads": ["t1"]}, {"id": "a1", "role": "assistant", "text": "ok"}]
    await saved_chat(pg, chat, msgs)
    assert await pg.locator("#chat-msgs [data-edit=u1]").count() == 0, "setup: the button under the message is there"
    try: await pg.locator("#chat-msgs .bubble[data-mid=u1]").click(button="right", position={"x": 5, "y": 5})
    except Exception as e:
        print("WHY", str(e)[-1500:])
        for _ in range(3):
            print("BOX", await pg.evaluate("() => { const b = document.querySelector('#chat-msgs .bubble[data-mid=u1]'); const r = b && b.getBoundingClientRect(); return [location.hash, page, r && [r.x, r.y, r.width, r.height], b && getComputedStyle(b).visibility, b && b.closest('.hidden') && b.closest('.hidden').id, document.querySelector('#chat-msgs').innerHTML.slice(0, 400)] }"))
            await pg.wait_for_timeout(700)
        raise
    await pg.wait_for_selector("#chat-ctx")
    assert await pg.locator("#chat-ctx [data-ctx-edit]").count() == 0, "the menu offers Edit and resend for a started message"
    await pg.keyboard.press("Escape")

@check
async def copy_link_code_says_so(pg, chat, pid):  # W1-7
    app = {"id": "telegram", "name": "Telegram", "connected": True, "bot": "b", "pending": {"code": "abc123", "expires": "2030-01-01T00:00:00Z"}, "links": []}
    await pg.route("**/api/messaging", lambda r: r.fulfill(json={"apps": [app]}))
    await go(pg, "#/settings", "() => page === 'settings'")
    await pg.evaluate("() => mgLoad()")
    await until(pg, "() => !!document.querySelector('[data-mg=copy]')")
    await pg.evaluate("() => { const c = document.querySelector('#ig-telegram'); for (let e = c; e; e = e.parentElement) { e.classList.remove('hidden'); if (e.tagName === 'DETAILS') e.open = true; } }")
    await pg.locator("#mg-telegram [data-mg=copy]").scroll_into_view_if_needed(timeout=3000)
    for ok, want in [(True, "Copied"), (False, "Select the")]:
        await pg.evaluate("(ok) => { window.copyText = () => ok ? Promise.resolve() : Promise.reject(new Error('blocked')); $('toast').textContent = ''; }", ok)
        await pg.click("[data-mg=copy]")
        await until(pg, "(w) => $('toast').textContent.includes(w)", want, f"no '{want}' after Copy", 3000)

@check
async def one_link_poller(pg, chat, pid):  # W2-1
    n = {"posts": 0, "gets": 0}
    async def links(r):
        n["gets"] += 1
        await r.fulfill(json={"links": [], "running": True})
    async def test_links(r):
        n["posts"] += 1
        await r.fulfill(json={})
    await pg.route("**/api/links", links); await pg.route("**/api/links/test", test_links)
    await go(pg, "#/nodes", "() => page === 'nodes' && models && models.models.length")
    await pg.evaluate("""() => { const me = state.nodes[0];
      loadNodeId = me.id; const name = models.models[0].name;  // the rig's own: the page reads the list again by itself
      $('load-model').innerHTML = `<option value="${name}">m</option>`; $('load-pool').innerHTML = '<input type="checkbox" class="pool-cb" checked>';
      openModal('modal-load'); $('load-pool-wrap').classList.remove('hidden'); $('load-pool-wrap').open = true; $('load-pool').querySelector('.pool-cb').value = me.id; renderPoolPreview(); }""")
    for _ in range(3):
        if await pg.locator("#pool-test-links").is_enabled():
            await pg.click("#pool-test-links")
        await pg.wait_for_timeout(100)
    n["gets"] = 0
    await pg.wait_for_timeout(3200)
    assert n["posts"] == 1, f"{n['posts']} link tests started"
    assert n["gets"] <= 6, f"{n['gets']} reads of /api/links in 3 s: more than one poller"
    await pg.evaluate("() => closeModal('modal-load')")
    await pg.wait_for_timeout(1700); n["gets"] = 0; await pg.wait_for_timeout(3200)
    assert n["gets"] == 0, f"{n['gets']} reads of /api/links after the dialog closed"

@check
async def wizard_one_code(pg, chat, pid):  # W2-2
    posts = []
    async def tokens(r):
        if r.request.method == "POST":
            posts.append(1); await asyncio.sleep(1.5)
            await r.fulfill(json={"id": "new", "curl_unix": "x", "curl_win": "x"})
        else:
            await asyncio.sleep(1.5); await r.fulfill(json={"status": "used", "node": "n"})
    await pg.route("**/api/tokens*", tokens); await pg.route("**/api/tokens/*", tokens)
    await pg.evaluate("""async () => { addToken = {id: 'old'}; await Promise.all([wizTest(), wizTest()]); }""".replace("wizTest()", "(wiz = wiz || {step: 3, adv: false, nas: {}, os: 'unix'}, wizLive())"))
    assert len(posts) == 1, f"{len(posts)} join codes were made by two overlapping ticks"
    await pg.evaluate("() => { wiz = null; addToken = null; }")

async def main():
    async with async_playwright() as p:
        br = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        ctx = await br.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 860})
        pg = await ctx.new_page(); errs = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#side-tasks"); await until(pg, "() => state && me && me.role && state.nodes.some((n) => n.online)", ms=20000)
        chat = (await api(pg, "POST", "/api/chats", {"text": "/status", "command": True}))["id"]  # a command needs no model
        pid = (await api(pg, "POST", "/api/projects", {"name": "fable web"}))["id"]
        only = sys.argv[1:]
        try:
            for fn in checks:
                if only and fn.__name__ not in only: continue
                try: await fn(pg, chat, pid)
                except Exception as e: bad.append(fn.__name__); print(f"FAILED {fn.__name__}: {str(e)[:300]}")
                await pg.unroute_all(behavior="ignoreErrors")
                await pg.reload(); await until(pg, "() => typeof state !== 'undefined' && state && me && me.role", ms=20000)
        finally:
            await api(pg, "DELETE", "/api/chats/" + chat)
            await api(pg, "DELETE", "/api/projects/" + pid)
        await br.close()
        if errs: bad.append("page errors"); print("page errors:", errs)
    if bad: print(f"fable_web: {len(bad)} failed: {', '.join(bad)}"); sys.exit(1)
    print("fable_web: ok")

asyncio.run(main())
