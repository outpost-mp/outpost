# Found on a walk of the web UI in Safari's engine and on a phone (2026-12-24): a page opened by a link starts at its
# top and Back returns to where one was, short pages do not scroll on a phone, the jump-to-latest arrow stays with
# its chat, dropdowns draw their own arrow, a command's help and the words in a table are not cut up, a pinch does not
# shrink the chat, a node's settings close from the corner, and an iPhone is told not to zoom in on a field.
# Run after `sh testing/e2e/run.sh up`. OUTPOST_E2E_BROWSER=webkit runs it in Safari's engine.
import asyncio, os, re, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from playwright.async_api import async_playwright
from manynodes import many
from pwlaunch import launch, console_noise, BROWSER
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
IPHONE = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.5 Mobile/15E148 Safari/604.1"
TABLE = "| Name | Size | What it does |\n|---|---|---|\n| alphabet | 12 GB | A long cell with several words in it |\n"
CHAT = {"id": "chat_walk", "title": "A long chat", "updated": "2026-12-24T01:00:00Z", "created": "2026-12-23T01:00:00Z", "node": "auto", "busy": "", "group_id": "",
        "messages": [{"id": f"m{i}", "role": "assistant" if i % 2 else "user", "text": TABLE if i == 39 else f"Message {i}. " + "Some words. " * 20, "at": "2026-12-23T01:00:00Z"} for i in range(40)]}


async def main():
    problems = []
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)

        async def opened(width, height, **kw):
            phone = width < 700
            if BROWSER != "firefox": kw["is_mobile"] = phone
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": width, "height": height}, has_touch=phone, **kw)
            async def state(r):
                resp = await r.fetch(); await r.fulfill(response=resp, json=many(await resp.json(), 25))
            await ctx.route("**/api/state/events*", lambda r: r.abort()); await ctx.route("**/api/state", state)
            await ctx.route(re.compile(r".*/api/chats/chat_walk$"), lambda r: r.fulfill(json=CHAT))
            await ctx.route(re.compile(r".*/api/chats/chat_walk/events$"), lambda r: r.abort())
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else problems.append(f"{width} px: page error {e}"))
            await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]"); await pg.wait_for_selector("#side-tasks", state="attached"); await pg.wait_for_timeout(800)
            return pg

        async def go(pg, h):
            await pg.evaluate("(h) => { location.hash = h; }", h); await pg.wait_for_timeout(600)

        async def walk(width, height):
            pg = await opened(width, height)
            bad = lambda what: problems.append(f"{width} px: {what}")
            y = lambda: pg.evaluate("() => Math.round(scrollY)")
            for h in ("#/models", "#/nodes"): await go(pg, h)  # drawn once, so both are long at once when opened again
            await pg.evaluate("() => scrollTo(0, 400)"); await pg.wait_for_timeout(150)
            was = await y()
            if was < 300: bad(f"the Nodes page does not scroll ({was}), so this script checks nothing")
            await go(pg, "#/models")
            if await y(): bad(f"Models opens {await y()} px down, where Nodes was")
            await pg.go_back(); await pg.wait_for_timeout(700)
            if abs(await y() - was) > 5: bad(f"Back to Nodes lands at {await y()}, not at {was}")
            if width < 700:
                for h in ("#/chat", "#/projects", "#/scheduled", "#/chat/chat_walk"):
                    await go(pg, h)
                    d = await pg.evaluate("() => { const c = document.getElementById('content'); return [Math.round(c.getBoundingClientRect().bottom + scrollY), innerHeight, [...c.children].filter((e) => e.offsetParent).reduce((n, e) => n + e.offsetHeight, 0)]; }")
                    if d[0] > d[1] + 1 and d[2] < d[1] - 60: bad(f"{h} is {d[0]} px tall on a screen of {d[1]}, with {d[2]} px in it")
                nid = await pg.evaluate("() => state.nodes[0].id")
                await go(pg, f"#/nodes/{nid}/settings"); await pg.wait_for_selector("#nset-body .nset-row")
                off = await pg.evaluate("() => { const at = (s) => document.querySelector(s).getBoundingClientRect(), x = at('[data-act=nset-close]'), t = at('#modal-nset-title'); return x.top > t.bottom || innerWidth - x.right > 24; }")
                if off: bad("the close button of a node's settings is not at the end of its first line")
                await pg.keyboard.press("Escape")
                await pg.evaluate("() => { openModal('modal-load'); document.getElementById('load-ctx-max').textContent = '128K (model max)'; }"); await pg.wait_for_timeout(200)
                out = await pg.evaluate("() => { const at = (s) => document.querySelector(s).getBoundingClientRect(), [a, b, c] = [...document.querySelectorAll('#modal-load .ctx-ticks > *')].map((e) => e.getBoundingClientRect()), end = at('#load-cache').right; return a.right > b.left || b.right > c.left || c.right > end || at('#modal-load .ctx-slider input[type=number]').right > end + 1; }")
                if out: bad("the marks under Load model's context slider overlap, or push its number out of line")
                await pg.keyboard.press("Escape")
            await go(pg, "#/chat/chat_walk"); await pg.wait_for_selector("[data-mid=m39] td")
            cut = await pg.evaluate("""() => [...document.querySelectorAll('[data-mid=m39] :is(td, th)')].filter((c) => { const t = c.firstChild, w = t.data.split(' ')[0], r = document.createRange(); r.setStart(t, 0); r.setEnd(t, w.length); return r.getClientRects().length > 1; }).map((c) => c.textContent)""")
            if cut: bad(f"words broken in two in a table: {cut}")
            await pg.evaluate("() => { document.getElementById('chat-msgs').scrollTop = 0; }"); await pg.wait_for_timeout(200)
            if not await pg.locator("#chat-jump:not(.hidden)").count(): bad("no arrow to the latest message in a chat scrolled to its start")
            await go(pg, "#/chat")
            if await pg.locator("#chat-jump:not(.hidden)").count(): bad("the arrow of the chat before is on a new chat")
            await pg.fill("#chat-text", "/"); await pg.wait_for_selector(".cmd-opt")
            cut = await pg.evaluate("() => { const m = document.getElementById('chat-cmd-menu'), right = m.getBoundingClientRect().right; return [...m.querySelectorAll('.cmd-opt .sub')].filter((e) => { const r = document.createRange(); r.selectNodeContents(e); return r.getBoundingClientRect().right > right + 1 || e.scrollWidth > e.clientWidth + 1; }).map((e) => e.textContent); }")
            if cut: bad(f"command help cut off: {cut}")
            await pg.fill("#chat-text", "")
            plain = await pg.evaluate("() => [...document.querySelectorAll('select')].filter((e) => { const s = getComputedStyle(e); return s.appearance !== 'none' || !s.backgroundImage.startsWith('url'); }).map((e) => e.id || e.className)")
            if plain: bad(f"dropdowns drawn by the browser: {plain}")
            if BROWSER == "chromium" and width < 700:
                await go(pg, "#/chat/chat_walk")
                tall = "() => document.querySelector('.page-chat').offsetHeight"
                before = await pg.evaluate(tall)
                cdp = await pg.context.new_cdp_session(pg)
                await cdp.send("Emulation.setPageScaleFactor", {"pageScaleFactor": 2}); await pg.wait_for_timeout(300)
                if await pg.evaluate("() => visualViewport.scale") < 1.5: bad("the pinch did not zoom, so this script checks nothing")
                if await pg.evaluate(tall) != before: bad(f"zoomed in with two fingers, the chat goes from {before} to {await pg.evaluate(tall)} px")
            await pg.context.close()

        async def iphone():
            for ua, want in ((IPHONE, True), (IPHONE.replace("iPhone", "Linux; Android 16", 1).replace("CPU iPhone OS 18_5 like Mac OS X", "Pixel"), False)):
                ctx = await b.new_context(ignore_https_errors=True, user_agent=ua); pg = await ctx.new_page(); await pg.goto(U + "/")
                v = await pg.get_attribute("meta[name=viewport]", "content")
                if ("maximum-scale=1" in v) != want: problems.append(f"viewport for {ua[:40]}: {v}")
                await ctx.close()

        await asyncio.gather(walk(390, 844), walk(1280, 800), iphone())
        await b.close()
    print("\n".join(problems) or f"safariphone ({BROWSER}): ok")
    sys.exit(1 if problems else 0)
asyncio.run(main())
