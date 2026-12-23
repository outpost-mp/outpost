# Tight fits found by the weekly UI review: at 1280 px the Models library keeps its row buttons in view and Usage lays
# its cards out in rows of three with 25 nodes, and a task's name keeps room in the pane beside its chat; on a phone the Nodes heading buttons share a row, an answer's actions stay on one
# line and the node details badges stay clear of the arrows; palette rows are all the same height.
# In the Nodes list the update chip stays whole beside a long name.
# Run after `sh testing/e2e/run.sh up`. OUTPOST_E2E_BROWSER picks the engine.
import asyncio, os, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from playwright.async_api import async_playwright
from manynodes import many
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
# the vertical positions of the shown elements a selector matches, one entry per row
ROWS = "(q) => [...new Set([...document.querySelectorAll(q)].filter((e) => e.offsetParent).map((e) => { const r = e.getBoundingClientRect(); return Math.round((r.top + r.bottom) / 8); }))].length"


async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []

        async def page(width):
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": width, "height": 860})
            async def route(r):
                resp = await r.fetch(); await r.fulfill(response=resp, json=many(await resp.json(), 25))
            await ctx.route("**/api/state/events*", lambda r: r.abort()); await ctx.route("**/api/state", route)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]"); await pg.wait_for_selector("#side-tasks")
            return pg

        async def go(pg, h, sel):
            await pg.evaluate("(h) => { location.hash = h; }", h); await pg.wait_for_selector(sel); await pg.wait_for_timeout(500)

        pg = await page(1280)
        await go(pg, "#/models", "#models-list tbody tr")
        w = await pg.evaluate("() => { const t = document.querySelector('#models-list table').parentElement; return [t.scrollWidth, t.clientWidth]; }")
        assert w[0] <= w[1] + 1, f"the Models library is wider than its box, so its buttons are cut off: {w}"
        h = await pg.evaluate("() => document.querySelector('#models-list details.holders:not(.chk) > summary').getBoundingClientRect().height")
        assert h < 30, f"the node count wraps inside its pill: {h} px high"
        await go(pg, "#/nodes", "#nodes .upd-chip")
        cut = await pg.evaluate("() => [...document.querySelectorAll('#nodes .nv-row .upd-chip')].filter((e) => e.getBoundingClientRect().right > e.parentElement.getBoundingClientRect().right + 1).map((e) => e.parentElement.textContent)")
        assert not cut, f"the update chip is cut off beside: {cut}"
        chip = pg.locator("#nodes .nv-row .upd-chip").first
        assert await chip.inner_text() == "↑ update" and "Update to v" in await chip.get_attribute("title"), "the list says update, its tooltip the version"
        await chip.click(); await pg.wait_for_selector("#node-drawer .upd-chip")
        assert "↑ v" in await pg.inner_text("#node-drawer .upd-chip"), "the node's details name the version"
        await pg.keyboard.press("Escape")
        await go(pg, "#/spending", "#sp-tiles .tile")
        n, rows = await pg.locator("#sp-tiles > .tile").count(), await pg.evaluate(ROWS, "#sp-tiles > .tile")
        assert rows == (2 if n == 6 else 1), f"{n} Usage cards in {rows} rows, wanted two rows of three (or one row of five)"
        await pg.keyboard.press("Control+k"); await pg.fill("#pal-q", "node"); await pg.wait_for_selector(".pal-item .sub")
        hs = await pg.evaluate("() => [...document.querySelectorAll('.pal-item')].map((e) => e.getBoundingClientRect().height)")
        assert max(hs) - min(hs) < 2, f"palette rows differ in height: {sorted(set(hs))}"
        await pg.keyboard.press("Escape")
        await go(pg, "#/chat", ".chat-hello"); await pg.click('#pj-mode [data-mode="task"]')
        await pg.fill("#chat-text", "Write hello.py that prints hello world."); await pg.click("#chat-send")
        await pg.wait_for_selector("#chat-pane #tv-title:not(:empty)", timeout=60000); await pg.wait_for_selector("#chat-pane #tv-spend .spend", timeout=30000); await pg.wait_for_timeout(500)
        t = await pg.evaluate("() => { const h = document.getElementById('tv-title'); return [h.clientWidth, h.scrollWidth]; }")
        assert t[0] >= min(80, t[1]), f"the task's name is squeezed in the pane beside its chat: {t}"
        await pg.context.close()

        pg = await page(390)
        await go(pg, "#/nodes", "#btn-add")
        assert await pg.evaluate(ROWS, "#btn-best-all, #btn-check, #btn-add") == 1, "the Nodes heading buttons wrap"
        await pg.click("#nodes .nv-row:not(.nv-head) [data-act=node-detail]:is(button)"); await pg.wait_for_selector("#node-drawer .nd-title"); await pg.wait_for_timeout(300)
        over = await pg.evaluate("() => { const x = Math.min(...[...document.querySelectorAll('.nd-head > button')].map((e) => e.getBoundingClientRect().left)); return [...document.querySelectorAll('.nd-title > *')].filter((e) => e.getBoundingClientRect().right > x).map((e) => e.textContent); }")
        assert not over, f"badges under the arrows of the node details: {over}"
        await pg.keyboard.press("Escape")
        await go(pg, "#/chat", "#chat-text")
        await pg.fill("#chat-text", "Say something short."); await pg.click("#chat-send")
        await pg.wait_for_selector(".chat-answer[data-mid] .chat-acts button", timeout=60000); await pg.wait_for_timeout(800)
        assert await pg.evaluate(ROWS, ".chat-answer[data-mid] .chat-acts > *") == 1, "an answer's actions take more than one line"
        await b.close()
        assert not errs, errs
        print("tightfit: ok")
asyncio.run(main())
