# Small web fixes from the line-by-line review (docs/roadmap/review-small-fixes-apis-cli.md and review-small-fixes-web-ui.md).
import os
from playwright.async_api import async_playwright
import asyncio
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"

async def until(pg, expr, ms=8000):
    for _ in range(ms // 100):
        if await pg.evaluate(expr):
            return
        await pg.wait_for_timeout(100)
    raise AssertionError("timed out: " + expr)

async def drawer(pg):
    # Phone: a page picked in the drawer, Back, Forward: Forward returns to it, and Back still leaves it in one press.
    await pg.set_viewport_size({"width": 390, "height": 800})
    await pg.goto(U + "/#/models"); await until(pg, "page === 'models'")
    await pg.click("#side-open:visible, .menu-btn:visible"); await until(pg, "sideIsOpen()")
    await pg.click("#side a[href='#/nodes']"); await until(pg, "page === 'nodes' && !sideIsOpen()")
    await pg.go_back(); await until(pg, "page === 'models' && !(history.state && history.state.side)")
    await pg.go_forward(); await until(pg, "page === 'nodes'")
    await pg.go_back(); await until(pg, "page === 'models' && !(history.state && history.state.side)")
    # A drawer that was only opened and closed leaves nothing to go forward to: the page stays usable.
    await pg.click("#side-open:visible, .menu-btn:visible"); await until(pg, "sideIsOpen()")
    await pg.go_back(); await until(pg, "!sideIsOpen()")
    await pg.go_forward(); await pg.wait_for_timeout(600)
    assert await pg.evaluate("page === 'models' && !sideIsOpen() && !(history.state && history.state.side)"), "Forward onto a closed drawer's entry"
    await pg.set_viewport_size({"width": 1280, "height": 860})

async def oauth_switch(pg):
    # The connector sign-in switch saves itself and leaves nothing unsaved behind.
    await pg.goto(U + "/#/settings"); await until(pg, "page === 'settings' && !!$('cn-oauth-on')")
    await pg.evaluate("() => { const b = $('cn-oauth-on'); b.closest('details') && (b.closest('details').open = true); b.scrollIntoView(); }")
    await pg.wait_for_timeout(500)
    for _ in range(2):
        was = await pg.evaluate("$('cn-oauth-on').checked")
        await pg.evaluate("() => { document.querySelectorAll('.set-sec').forEach((s) => s.classList.remove('hidden')); }")
        await pg.locator("#cn-oauth-on").click(force=True)
        await until(pg, f"cnOAuthOn === {str(not was).lower()}")
        await until(pg, "Guard.pending() === null")

async def leave_on_top(pg):
    # The leave question is drawn above an open dialog, not under it.
    await pg.goto(U + "/#/nodes"); await until(pg, "page === 'nodes'")
    await pg.goto(U + "/#/projects"); await until(pg, "page === 'projects'")
    await pg.evaluate("() => openModal('modal-newproj')"); await pg.fill("#np-name", "Half typed")
    await pg.go_back(); await until(pg, "!$('modal-leave').classList.contains('hidden')")
    assert await pg.evaluate("""() => { const r = $('leave-stay').getBoundingClientRect();
      return document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2) === $('leave-stay'); }"""), "the leave question is under the dialog"
    await pg.click("#leave-stay"); await until(pg, "$('modal-leave').classList.contains('hidden') && page === 'projects'")
    await pg.fill("#np-name", ""); await pg.evaluate("() => closeModal('modal-newproj')")

async def helpers(pg):
    # JSON is laid out without changing what the file says.
    raw = r'{"id":9007199254740993,"v":[1.0,1e3],"e":{},"a":"x, \"y\": {","a":2}'
    want = r"""{
  "id": 9007199254740993,
  "v": [
    1.0,
    1e3
  ],
  "e": {},
  "a": "x, \"y\": {",
  "a": 2
}"""
    got = await pg.evaluate("(t) => fvJSON(t)", raw)
    assert got == want, got
    # Search terms are marked in the text, never inside an escaped character.
    assert await pg.evaluate("shMark('R&D amp <b>', 'amp')") == "R&amp;D <mark>amp</mark> &lt;b&gt;"
    # A folder may have any name.
    assert "a.js" in await pg.evaluate("() => { pjCtx.openDirs.add('constructor/'); return pjTree([{ path: 'constructor/a.js', bytes: 1 }]); }")
    # A skill's file is not a link to a project file, and neither is one outside a project.
    assert "proj-file" not in await pg.evaluate("() => { const p = chatProject; chatProject = 'p1'; try { return pjReads(['Read a.md from skill x']); } finally { chatProject = p; } }")
    assert "proj-file" in await pg.evaluate("() => { const p = chatProject; chatProject = 'p1'; try { return pjReads(['Read main.go 12']); } finally { chatProject = p; } }")
    # Enter in front of a list item's words adds a line; on an empty item it ends the list.
    await pg.goto(U + "/#/chat"); await pg.wait_for_selector("#chat-text")
    async def enter(text, at):
        await pg.fill("#chat-text", text); await pg.evaluate("(n) => { $('chat-text').focus(); $('chat-text').setSelectionRange(n, n); }", at)
        await pg.keyboard.press("Shift+Enter"); return await pg.input_value("#chat-text")
    assert await enter("1. words", 3) == "1. \n2. words"
    assert await enter("1. words\n2. ", 12) == "1. words\n"
    await pg.fill("#chat-text", "")

async def queued_quote(pg):
    # A message queued as a reply keeps its quote, the reply bar is empty again, and a refused one does not overwrite the box.
    await pg.fill("#chat-text", "Name one colour."); await pg.keyboard.press("Enter")
    await until(pg, "location.hash.startsWith('#/chat/') && chatCur && !chatCur.busy && chatCur.messages.length > 1", 60000)
    await pg.evaluate("() => { chatReplySet(chatCur.messages[1].id); chatQueueTake('and another', [], []); }")
    assert await pg.evaluate("chatQueued.reply_to === chatCur.messages[1].id && chatReplyTo === ''"), "the quote did not go with the queued message"
    await pg.route("**/api/chats/*/messages", lambda r: r.fulfill(status=500, content_type="application/json", body='{"error":"no"}'))
    await pg.fill("#chat-text", "typed since"); await pg.evaluate("() => chatQueueFlush()")
    assert await pg.input_value("#chat-text") == "typed since" and await pg.evaluate("chatQueued && chatQueued.text") == "and another"
    await pg.unroute("**/api/chats/*/messages"); await pg.evaluate("() => chatQueueFlush()")
    await until(pg, "!chatQueued && !chatCur.busy && chatCur.messages.some((m) => m.text === 'and another')", 60000)
    await pg.fill("#chat-text", "")

async def reload_state(pg):
    # Firefox puts back what fields held before a reload; the page must show what is really in effect instead.
    await pg.goto(U + "/#/nodes"); await pg.reload(); await pg.wait_for_selector("#jobs tbody tr")
    n = await pg.locator("#jobs tbody tr").count()
    await pg.select_option("#jobs-status", "failed"); await pg.check("#jobs-bg")
    await pg.evaluate("() => { $('load-extra').value = '--left-over'; $('load-split').selectedIndex = 1; }")
    await pg.reload(); await pg.wait_for_selector("#jobs tbody tr")
    got = await pg.evaluate("() => [$('jobs-status').value, $('jobs-bg').checked, $('load-extra').value, $('load-split').selectedIndex, document.querySelectorAll('#jobs tbody tr').length]")
    assert got == ["", False, "", 0, n], f"after a reload the fields show old choices: {got}"

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None, args=["--no-sandbox"])
        pg = await (await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 860})).new_page()
        errs = []; pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text"); await until(pg, "!!state")
        for step in (drawer, oauth_switch, leave_on_top, helpers, queued_quote, reload_state):
            await step(pg)
        assert not errs, errs
        print("webfixes3 ok"); await b.close()
asyncio.run(main())
