# A page left open across an update reloads itself (web/app.js versionWatch): once the controller reports a
# version other than the one the page loaded with, it reloads, but not while something is being typed.
# Answers from before a sign-in that arrive after it change nothing: neither the sign-in page comes back over the app,
# nor does the page start over and lose the switch to Task.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"

async def late_answers(b):
    pw = open(E + "pw.txt").read().strip()
    for case in ("setup", "401", "retry"):
        pg = await (await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 800})).new_page()
        hit = []
        async def setup(r):  # asked by the sign-in page, answered after the sign-in
            hit.append("setup"); await asyncio.sleep(2); await r.continue_()
        async def state(r):
            if "state" in hit: return await r.continue_()
            hit.append("state")
            if case == "retry": return await r.abort()  # tried again after 2 s, signed in by then
            await asyncio.sleep(2); await r.fulfill(status=401, json={"error": "not signed in"})
        if case == "setup": await pg.route("**/api/setup", setup)
        else: await pg.route("**/api/state", state)
        await pg.goto(U + "/"); await pg.wait_for_timeout(300)
        await pg.evaluate("() => { document.getElementById('login').classList.remove('hidden'); }")  # its own answer is what is late
        await pg.fill("#pw", pw); await pg.click("button[type=submit]")
        await pg.click("#pj-mode [data-mode=task]", timeout=1200); await pg.wait_for_timeout(3000)
        assert hit[0] == ("setup" if case == "setup" else "state"), hit
        assert await pg.is_visible("#chat-text") and not await pg.is_visible("#login"), f"{case}: a late answer put the sign-in page back over the app"
        assert await pg.get_attribute("#pj-mode [data-mode=task]", "aria-pressed") == "true", f"{case}: the page started over and forgot the switch to Task"
        await pg.context.close()

async def main():
    async with async_playwright() as p:
        b = await launch(p)
        await late_answers(b)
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
