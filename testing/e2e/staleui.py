# A page left open across an update reloads itself (web/app.js versionWatch): once the controller reports a
# version other than the one the page loaded with, it reloads, but not while something is being typed.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"

async def main():
    async with async_playwright() as p:
        b = await launch(p)
        pg = await (await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 800})).new_page()
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text"); await pg.wait_for_timeout(800)
        assert await pg.evaluate("() => bootVersion === state.version && !!bootVersion")
        # Typing holds the reload back, so nothing is lost mid-sentence.
        await pg.fill("#chat-text", "half a thought"); await pg.evaluate("() => document.activeElement.blur()")  # unsent text holds it even when the box is not focused
        await pg.evaluate("() => { window.__old = 1; bootVersion = '0.0.1'; renderAll(); }")
        await pg.wait_for_timeout(600)
        assert await pg.evaluate("() => window.__old === 1"), "reloaded while typing"
        # Once the box is empty the page reloads by itself on the next state push and comes back on the running version.
        await pg.fill("#chat-text", "")
        await pg.evaluate("() => renderAll()")
        for _ in range(40):
            await pg.wait_for_timeout(250)
            try:
                if await pg.evaluate("() => window.__old !== 1 && typeof bootVersion === 'string' && bootVersion === state.version"): break
            except Exception: pass
        else: raise AssertionError("the page did not reload onto the running version")
        await b.close(); print("staleui ok")
asyncio.run(main())
