# More web UI fixes from the line-by-line review (docs/roadmap/review-fixes-web-ui-2.md): choices and typed text
# that a redraw used to undo (chat model, Ask | Research, an edit, a connector's boxes, the image node list,
# Settings), one message per Enter, the read-only Nodes page for a plain user, and the code highlighter.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
POST = "(a) => fetch(a[0], {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(a[1] || {})}).then(r => r.json())"

async def until(pg, expr, ms=15000):
    for _ in range(ms // 100):
        if await pg.evaluate(expr):
            return
        await pg.wait_for_timeout(100)
    raise AssertionError("timed out: " + expr)

async def chat(pg):
    # Two Enters before the controller has answered send one message.
    await pg.goto(U + "/#/chat"); await pg.wait_for_selector("#chat-text")
    posts = []
    async def slow(route):
        if route.request.method == "POST":
            posts.append(1); await asyncio.sleep(0.6)
        await route.continue_()
    await pg.route("**/api/chats", slow)
    await pg.fill("#chat-text", "Name one colour."); await pg.keyboard.press("Enter"); await pg.keyboard.press("Enter")
    await until(pg, "location.hash.startsWith('#/chat/') && chatCur && !chatCur.busy && chatCur.messages.length > 1", 60000)
    await pg.unroute("**/api/chats")
    assert len(posts) == 1, f"{len(posts)} chats were created"
    cid = await pg.evaluate("chatCur.id")

    # A chat that loads again keeps the model and the mode picked for the next message.
    node = await pg.evaluate("[...$('chat-node').options].map((o) => o.value).find((v) => !['auto', 'research', 'planner'].includes(v))")
    await pg.evaluate("(v) => { $('chat-node').value = v; }", node); await pg.evaluate("(id) => chatLoad(id)", cid)
    assert await pg.evaluate("$('chat-node').value") == node, "a reload of the chat put the model back"
    await pg.evaluate("() => pjModeSet('research')"); await pg.evaluate("(id) => chatLoad(id)", cid)
    assert await pg.evaluate("pjMode") == "research", "a reload of the chat put the mode back"
    await pg.evaluate("() => pjModeSet('ask')")

    # A redraw keeps an edit, and a refused edit stays open.
    await pg.hover(".bubble-row"); await pg.evaluate("() => document.querySelector('[data-edit]').click()")
    await pg.fill("#chat-edit-text", "Name two colours."); await pg.evaluate("() => $('chat-edit-text').setSelectionRange(4, 4)")
    await pg.evaluate("() => { chatCur.messages[1].text += ' (changed)'; chatRender(); }")
    got = await pg.evaluate("() => { const t = $('chat-edit-text'); return [t.value, document.activeElement === t, t.selectionStart]; }")
    assert got == ["Name two colours.", True, 4], f"after a redraw: {got}"
    await pg.route("**/api/chats/*/edit", lambda r: r.fulfill(status=409, content_type="application/json", body='{"error":"busy now"}'))
    await pg.click("[data-edit-send]"); await until(pg, "$('toast').textContent.toLowerCase().includes('busy now')")
    assert await pg.input_value("#chat-edit-text") == "Name two colours.", "a refused edit was thrown away"
    await pg.unroute("**/api/chats/*/edit"); await pg.click("[data-edit-cancel]")

    # Before the first state is here, the project choices do not fail; a chat that has not loaded is not replaced by a new one.
    await pg.evaluate("() => { const s = state, p = chatProject; state = null; chatProject = 'x'; try { chatChoices(); } finally { state = s; chatProject = p; } }")
    await pg.route(f"**/api/chats/{cid}", lambda r: r.abort())
    made = []
    pg.on("request", lambda r: made.append(r.url) if r.method == "POST" and r.url.endswith("/api/chats") else None)
    await pg.evaluate("() => { chatCur = null; }"); await pg.fill("#chat-text", "hello"); await pg.evaluate("() => chatSend()")
    assert not made and await pg.input_value("#chat-text") == "hello", "a chat that had not loaded was replaced"
    await pg.unroute(f"**/api/chats/{cid}"); await pg.fill("#chat-text", "")

async def compare(pg):
    # Compare closed while it runs: open again, it follows the run to its end.
    sides = lambda st: {"id": "c1", "done": st == "done", "sides": [{"node": n, "model": "m", "status": st, "text": "x", "tok_s": 1} for n in ("a", "b")]}
    now = {"st": "working"}
    await pg.route("**/api/compare/c1", lambda r: r.fulfill(json=sides(now["st"])))
    await pg.evaluate("() => { cmpNodes = () => ['a', 'b'].map((id) => ({ id, name: id, heartbeat: { loaded_model: 'm' } })); cmpId = 'c1'; $('cmp-run').disabled = true; cmpOpen(); }")
    await pg.evaluate("() => closeModal('modal-compare')"); await pg.wait_for_timeout(1000)
    now["st"] = "done"
    await pg.evaluate("() => cmpOpen()"); await until(pg, "!$('cmp-run').disabled")
    await pg.evaluate("() => closeModal('modal-compare')")

async def settings(pg):
    await pg.goto(U + "/#/settings"); await pg.wait_for_selector("#set-nav")
    # A box that saves itself leaves text waiting in another card alone.
    await pg.click("#set-nav a[data-sec=defaults]"); await pg.wait_for_selector("#pref-chat", state="visible"); await pg.wait_for_timeout(600)
    await pg.fill("#pref-chat", "Be brief."); await pg.wait_for_selector(".sb-bar", state="visible")
    await pg.evaluate("() => loadSettings()"); await pg.wait_for_timeout(1500)
    assert await pg.input_value("#pref-chat") == "Be brief.", "reading the settings back wiped unsaved text"
    # Save with one card refused: that one stays, with what was typed and its message.
    await pg.evaluate("() => { const e = $('set-idle'); e.dispatchEvent(new FocusEvent('focusin', { bubbles: true })); e.value = 'abc'; e.dispatchEvent(new Event('input', { bubbles: true })); }")
    await until(pg, "document.querySelector('.sb-what').textContent.startsWith('2 unsaved')")
    await pg.click(".sb-bar [data-sb=save]"); await until(pg, "document.querySelector('.sb-what').textContent.startsWith('1 unsaved')")
    await pg.wait_for_timeout(1000)
    assert await pg.input_value("#set-idle") == "abc", "the refused value was thrown away"
    assert "saved" not in (await pg.evaluate("$('toast').textContent")).lower(), "the refusal is hidden by the next card's message"
    assert (await pg.evaluate("fetch('/api/me').then((r) => r.json())"))["prefs"].get("chat_instructions") == "Be brief." or await pg.evaluate("prefNoAccount")
    await pg.click(".sb-bar [data-sb=drop]"); await pg.wait_for_selector(".sb-bar", state="hidden")
    await pg.evaluate("() => { $('pref-chat').value = ''; return $('pref-save').onclick(); }")

async def lists(pg):
    # A connector's box keeps what was typed when another control in it saves.
    await pg.evaluate("""() => { const c = { id: 'c1', name: 'Hub', url: 'https://hub.example.local/mcp', tools: [{ name: 't' }], policies: {} };
      cnOAuthOn = true; cnAdmin = [c]; cnRender(); document.querySelector('.cn-row').open = true;
      document.querySelector('[data-cn-hval]').value = 'Bearer x'; document.querySelector('[data-cn-cid]').value = 'id1';
      cnKeep('c1', { ...c, everyone: true }); }""")
    got = await pg.evaluate("() => [document.querySelector('.cn-row').open, document.querySelector('[data-cn-hval]').value, document.querySelector('[data-cn-cid]').value, document.querySelector('[data-cn-everyone]').checked]")
    assert got == [True, "Bearer x", "id1", True], f"connector after a redraw: {got}"
    await pg.evaluate("() => cnLoadAdmin()")

    # The node picked for an image model stays while the list redraws.
    await pg.evaluate("""() => { const n = ['n1', 'n2'].map((id) => ({ id, name: id, online: true, fit: 'yes' }));
      imgModels = [{ id: 'zz', kind: imgKind, label: 'ZZ', license: 'x', bytes: 1, about: '', nodes: n }]; imgModelsCard();
      const s = document.querySelector('[data-nodesel=zz]'); s.value = 'n2'; s.dispatchEvent(new Event('change', { bubbles: true }));
      imgModels[0].about = 'new'; imgModelsCard(); }""")
    assert await pg.evaluate("document.querySelector('[data-nodesel=zz]').value") == "n2", "the node list went back to the first node"

    # The highlighter colours and never changes the text.
    bad = await pg.evaluate(r"""() => { const out = [], d = document.createElement('div');
      for (const [f, t] of [['a.html', "<p>Don't</p>"], ['a.rs', "fn f(x: &'a str) {}"], ['a.py', "x = 1 # it's 5"], ['a.c', '#include <a.h>'], ['a.css', 'a { color: #39f }'], ['a.go', 'x := "a & b" // 1']]) {
        d.innerHTML = highlight(t, f); if (d.textContent !== t) out.push([f, d.textContent]); }
      return out; }""")
    assert not bad, f"the highlighter changed the text: {bad}"
    assert "hl-s" in await pg.evaluate("highlight('x = 1 # note', 'a.py')") and "hl-s" not in await pg.evaluate("highlight('#include <a.h>', 'a.c')")

async def reader(pg):
    # A plain user can look things up on the Nodes page and still cannot change anything.
    await pg.goto(U + "/#/nodes"); await pg.wait_for_selector("#nodes tr, #nodes [data-act=node-detail]")
    await pg.evaluate("() => { document.body.classList.add('is-user'); $('node-filter').classList.remove('hidden'); if (!$('nf-chips').firstChild) $('nf-chips').innerHTML = '<button>All</button>'; }")
    off = "(q) => { const e = document.querySelector(q); return e ? getComputedStyle(e).pointerEvents === 'none' : null; }"
    for q in ("#nf-q", "#nf-sort", "#nf-chips button", "[data-act=node-view]", "#jobs-status", "#jobs-bg"):
        assert await pg.evaluate(off, q) is False, f"{q} is not usable for a plain user"
    for q in ("#btn-gh-check", "#gh-channel"):
        assert await pg.evaluate(off, q) is True, f"{q} should be off for a plain user"
    await pg.evaluate("() => document.body.classList.remove('is-user')")

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None, args=["--no-sandbox"])
        pg = await (await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 860})).new_page()
        errs = []; pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text"); await until(pg, "!!state")
        for step in (chat, compare, settings, lists, reader):
            await step(pg)
        assert not errs, errs
        print("webfixes2 ok"); await b.close()
asyncio.run(main())
