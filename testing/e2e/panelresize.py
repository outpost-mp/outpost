# Resizable side panels: drag the left edge of the project's Threads panel (and, on a task page,
# the pane), keyboard on the focused handle, double-click to reset, the width kept
# after a reload, and no handle where the panel is an overlay (narrow screens, phone).
# Pass "before" to only take screenshots (for a build without the handle).
# Screenshots go to $OUTPOST_E2E_DIR/shots/panelresize/.
import asyncio, os, sys
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
OUT = E + "shots/panelresize/"
os.makedirs(OUT, exist_ok=True)
U = "https://127.0.0.1:18460"
BEFORE = "before" in sys.argv[1:]
POST = "(a) => fetch(a[0], {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(a[1] || {})}).then(r => r.json())"

async def login(pg):
    await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
    await pg.wait_for_selector("#chat-text")

async def pw(pg, sel):
    return await pg.evaluate(f"document.querySelector('{sel}').getBoundingClientRect().width")

async def drag(pg, handle, dx):
    box = await handle.bounding_box()
    x, y = box["x"] + box["width"] / 2, box["y"] + 300
    await pg.mouse.move(x, y); await pg.mouse.down()
    vw = pg.viewport_size["width"]
    for i in range(1, 11):
        # stay inside the window: Firefox reports a move past its edge at x 0 and drops the release
        await pg.mouse.move(min(vw - 1, max(1, x + dx * i / 10)), y)
    await pg.mouse.up()

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        errors, first = [], None
        for scheme in ("dark", "light"):
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 860}, color_scheme=scheme, device_scale_factor=2)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
            await login(pg)
            pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Dice roller " + scheme}]))["id"]
            first = first or pid
            await pg.evaluate(POST, ["/api/tasks", {"prompt": "Write a dice roller CLI in Python with a pytest test", "project": pid}])
            sid = (await pg.evaluate(POST, [f"/api/projects/{pid}/stash", {}]))["id"]
            for name, body in (("dice-rules.md", "# Rules\nRoll NdM, add modifiers."), ("api-notes.txt", "The CLI takes 2d6+1 style arguments.")):
                await pg.evaluate("(a) => fetch(a[0], {method: 'POST', body: a[1]}).then(r => r.json())", [f"/api/stash/{sid}/resources?name={name}", body])
            await pg.goto(U + "/#/projects/" + pid)
            await pg.wait_for_selector("#pj-name")
            await pg.wait_for_selector("#pj-panel .pj-row", state="attached")  # the panel opens by itself once the task list is in
            if not await pg.locator("#pj-wrap.panel-open").count():
                await pg.click("#pj-threads-btn")
            await pg.wait_for_selector(".pj-row")
            await pg.wait_for_timeout(400)
            tag = "before" if BEFORE else "after"
            if BEFORE:
                await pg.screenshot(path=OUT + f"{tag}-{scheme}.png")
                await ctx.close(); continue
            await pg.wait_for_selector("#pj-panel .pj-acard.k-resource")
            assert await pg.locator("#pj-panel .pj-acard.k-resource").count() == 2
            # sections fold and stay folded after a reload
            await pg.click("#pj-panel [data-act=proj-fold][data-key=waiting]")
            assert not await pg.locator("#pj-panel .pj-sec.g-waiting .pj-row").count()
            # nobody chose: a project with tasks opens its panel by itself, after a reload too (the task list comes later then)
            await pg.evaluate("localStorage.removeItem('pj-panel')")
            await pg.reload(); await pg.wait_for_selector("#pj-panel .pj-sec.g-waiting")
            assert not await pg.locator("#pj-panel .pj-sec.g-waiting .pj-row").count()
            await pg.click("#pj-panel [data-act=proj-fold][data-key=waiting]")
            await pg.wait_for_selector("#pj-panel .pj-sec.g-waiting .pj-row")
            await pg.screenshot(path=OUT + f"after-{scheme}.png")
            h = pg.locator("#pj-panel .side-resize")
            assert await h.count() == 1
            assert abs(await pw(pg, "#pj-panel") - 480) < 2, await pw(pg, "#pj-panel")
            # the page redraws while the edge is held (nothing saved yet): the width stays under the pointer
            box = await h.bounding_box()
            x, y = box["x"] + box["width"] / 2, box["y"] + 300
            await pg.mouse.move(x, y); await pg.mouse.down(); await pg.mouse.move(x - 100, y)
            held = await pw(pg, "#pj-panel")
            await pg.evaluate("renderProjectPage(); window.dispatchEvent(new Event('resize'))")
            assert abs(await pw(pg, "#pj-panel") - held) < 2 and held > 570, (held, await pw(pg, "#pj-panel"))
            await pg.mouse.move(x, y); await pg.mouse.up()
            await h.dblclick()
            # drag left widens
            await drag(pg, h, -220)
            w = await pw(pg, "#pj-panel")
            assert 690 < w < 710, w
            await h.hover()
            await pg.screenshot(path=OUT + f"after-wide-{scheme}.png")
            # clamped: the main column keeps 420 px, the panel at most 760
            await drag(pg, h, -900)
            top = min(1200, await pw(pg, "#pj-wrap") - 420)
            assert abs(await pw(pg, "#pj-panel") - top) < 2, (await pw(pg, "#pj-panel"), top)
            await drag(pg, h, 900)
            assert abs(await pw(pg, "#pj-panel") - 380) < 2, await pw(pg, "#pj-panel")
            await pg.mouse.move(700, 400)
            await pg.screenshot(path=OUT + f"after-narrow-{scheme}.png")
            # keyboard: arrows on the focused handle, Enter resets
            await h.focus()
            await pg.keyboard.press("ArrowLeft"); await pg.keyboard.press("Shift+ArrowLeft")
            assert abs(await pw(pg, "#pj-panel") - (380 + 16 + 64)) < 2
            assert await h.get_attribute("aria-valuenow") == "460"
            await pg.keyboard.press("Enter")
            assert abs(await pw(pg, "#pj-panel") - 480) < 2
            # remembered after a reload; double-click resets
            await drag(pg, h, -120)
            await pg.reload(); await pg.wait_for_selector(".pj-row")
            assert abs(await pw(pg, "#pj-panel") - 600) < 2, await pw(pg, "#pj-panel")
            await pg.locator("#pj-panel .side-resize").dblclick()
            assert abs(await pw(pg, "#pj-panel") - 480) < 2
            assert await pg.evaluate("localStorage.getItem('outpost.pjPanelW')") is None
            # one width: the list, a task in the pane and back
            await drag(pg, pg.locator("#pj-panel .side-resize"), -100)
            kept = await pw(pg, "#pj-panel")
            await pg.locator("#pj-panel .pj-row .pj-row-t").first.click()
            await pg.wait_for_selector("#pj-wrap.pane-task")
            assert abs(await pw(pg, "#pj-panel") - kept) < 2, (kept, await pw(pg, "#pj-panel"))
            await drag(pg, pg.locator("#pj-panel .side-resize"), -60)
            kept = await pw(pg, "#pj-panel")
            await pg.click("#pj-pane-back"); await pg.wait_for_selector("#pj-wrap:not(.pane-task)")
            assert abs(await pw(pg, "#pj-panel") - kept) < 2, (kept, await pw(pg, "#pj-panel"))
            await pg.locator("#pj-panel .side-resize").dblclick()
            # narrower than 900 px the Threads panel is an overlay: no handle, fixed width (860 px and below it is full width)
            await pg.set_viewport_size({"width": 880, "height": 800})
            await pg.goto(U + "/#/projects/" + pid); await pg.wait_for_selector("#pj-name")
            await pg.wait_for_selector("#pj-panel .pj-row", state="attached")  # the panel opens by itself once the task list is in
            if not await pg.locator("#pj-wrap.panel-open").count():
                await pg.click("#pj-threads-btn")
            await pg.wait_for_selector(".pj-row")
            assert not await pg.locator("#pj-panel .side-resize").is_visible()
            assert abs(await pw(pg, "#pj-panel") - 420) < 2, await pw(pg, "#pj-panel")
            await ctx.close()
        # phone: unchanged full-screen panel, no handle
        ctx = await b.new_context(ignore_https_errors=True, **p.devices["iPhone 13"], color_scheme="dark")
        pg = await ctx.new_page()
        await login(pg)
        pid = first
        await pg.goto(U + "/#/projects/" + pid); await pg.wait_for_selector("#pj-name")
        await pg.click("#pj-threads-btn"); await pg.wait_for_selector("#pj-panel .pj-row")
        await pg.wait_for_timeout(300)
        await pg.screenshot(path=OUT + ("before" if BEFORE else "after") + "-phone.png")
        if not BEFORE:
            assert not await pg.locator("#pj-panel .side-resize").is_visible()
        await ctx.close()
        await b.close()
        assert not errors, errors
        print("panelresize: ok" + (" (before shots only)" if BEFORE else ""))

asyncio.run(main())
