"""Nodes page: tick boxes, bulk bar (pause/resume on the real rig node, 12 simulated nodes for the layout) and the
History list in the node details. Screenshots go to $NODEBULK_OUT when set. Run against the rig (sh testing/e2e/run.sh up)."""
import asyncio, os, json, sys
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from manynodes import many
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
OUT = os.environ.get("NODEBULK_OUT")
U = "https://127.0.0.1:18460"
if OUT: os.makedirs(OUT, exist_ok=True)

async def shot(pg, name):
    if OUT: await pg.screenshot(path=f"{OUT}/{name}.png")

async def login(b, scheme, w, h):
    ctx = await b.new_context(ignore_https_errors=True, viewport={"width": w, "height": h}, color_scheme=scheme)
    pg = await ctx.new_page()
    errs = []
    pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
    await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
    await pg.wait_for_selector("#chat-text", timeout=15000)
    return ctx, pg, errs

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None)
        # 1. The real node: tick it, pause and resume through the bar, read its History.
        ctx, pg, errs = await login(b, "light", 1360, 850)
        await pg.goto(U + "/#/nodes"); await pg.wait_for_selector("#nodes .nk-box")
        await pg.check("#nodes .nk-box")
        await pg.wait_for_selector("#node-bulk .nk-bar")
        assert await pg.locator("#node-drawer:not(.hidden)").count() == 0, "ticking a box must not open the details panel"
        assert "1 selected" in await pg.inner_text("#node-bulk")
        if await pg.locator("#node-bulk select[data-nk=pause][disabled]").count():  # left paused by an earlier run
            await pg.click("#node-bulk button[data-nk=resume]"); await pg.wait_for_selector("#node-bulk .nk-res"); await pg.wait_for_timeout(1500)
            await pg.check("#nodes .nk-box")
        await pg.select_option("#node-bulk select[data-nk=pause]", "drain")
        await pg.wait_for_function("() => document.querySelector('#node-bulk .nk-res') && /Pause: 1 of 1 done/.test(document.querySelector('#node-bulk .nk-res').textContent)", timeout=15000)
        await pg.wait_for_timeout(800)
        await pg.click("#nodes .nv-row")  # open the details
        await pg.wait_for_selector("#node-drawer:not(.hidden)")
        await pg.wait_for_function("() => document.querySelector('#node-drawer').textContent.includes('Paused (drain)')", timeout=15000)
        txt = await pg.inner_text("#node-drawer")
        assert "history" in txt.lower() and "Paused (drain)" in txt, txt[-600:]
        await shot(pg, "history-light")
        await pg.click("#node-drawer .nd-x")
        await pg.check("#nodes .nk-box")
        await pg.click("#node-bulk button[data-nk=resume]")
        await pg.wait_for_function("() => /Resume: 1 of 1 done/.test(document.querySelector('#node-bulk .nk-res').textContent)", timeout=15000)
        assert not errs, errs
        await ctx.close()
        # 2. Twelve simulated nodes: layout in light, dark and phone width.
        for name, scheme, w, h in [("light", "light", 1360, 850), ("dark", "dark", 1360, 850), ("phone", "dark", 390, 844)]:
            ctx, pg, errs = await login(b, scheme, w, h)
            async def state(route):
                r = await route.fetch(); st = json.loads(await r.body())
                await route.fulfill(response=r, body=json.dumps(many(st, 12)))
            await pg.route("**/api/state", state)
            await pg.route("**/api/state/events*", lambda r: r.abort())
            await pg.route("**/api/nodes/*/events", lambda r: r.fulfill(status=200, content_type="application/json", body=json.dumps({"events": [
                {"t": "2026-12-10T01:00:00Z", "kind": "connected", "text": "Connected, version 1.4.2"},
                {"t": "2026-12-10T00:50:00Z", "kind": "load_failed", "text": "Loading qwen3-32b failed", "error": "not enough memory: needs 21 GB, 12 GB free"},
                {"t": "2026-12-09T22:00:00Z", "kind": "update", "text": "Now on version 1.4.2"},
                {"t": "2026-12-09T21:59:00Z", "kind": "restart", "text": "Restart asked from the web UI"}]})))
            # Load the page again: the live stream opened at sign-in, before the routes above, would
            # otherwise push the real one-node state a few seconds later and the twelve nodes vanish.
            await pg.goto(U + "/#/nodes"); await pg.reload(); await pg.wait_for_selector("#nodes .nk-box")
            await pg.wait_for_function("() => document.querySelectorAll('#nodes .nk-box').length === 12", timeout=20000)
            boxes = pg.locator("#nodes .nk-box")
            assert await boxes.count() == 12, await boxes.count()
            await boxes.nth(1).check(); await boxes.nth(2).check(); await boxes.nth(4).check()
            await pg.wait_for_selector("#node-bulk .nk-bar")
            assert "3 selected" in await pg.inner_text("#node-bulk")
            await pg.wait_for_timeout(300); await shot(pg, f"bulk-{name}")
            await pg.click("#node-bulk button[data-nk=clear]")
            assert await pg.locator("#node-bulk .nk-bar").count() == 0
            await pg.locator("#nodes .nk-grp input").first.check()
            assert await pg.locator("#nodes .nk-box:checked").count() >= 1
            await pg.click("#node-bulk button[data-nk=clear]")
            if name != "phone":
                await pg.wait_for_selector("#nodes .nv-row[data-id]")
                await pg.locator("#nodes .nv-row[data-id]").nth(1).click(); await pg.wait_for_selector("#node-drawer:not(.hidden)")
                await pg.wait_for_function("() => document.querySelector('#node-drawer').textContent.includes('not enough memory')")
                await pg.wait_for_timeout(300); await shot(pg, f"history-{name}")
            ov = await pg.evaluate("document.documentElement.scrollWidth - document.documentElement.clientWidth")
            assert ov <= 1, f"{name}: sideways overflow {ov}px"
            assert not errs, errs
            await ctx.close()
        await b.close()
    print("nodebulk ok")
asyncio.run(main())
