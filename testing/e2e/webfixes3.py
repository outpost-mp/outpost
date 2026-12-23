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

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None, args=["--no-sandbox"])
        pg = await (await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 860})).new_page()
        errs = []; pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text"); await until(pg, "!!state")
        for step in (drawer, oauth_switch):
            await step(pg)
        assert not errs, errs
        print("webfixes3 ok"); await b.close()
asyncio.run(main())
