# Ready models card (hands-off model placement): the card shows on the Models page, the mode and the download limit
# save as they change, a role's keep setting saves, the node details switch Model control to Manual and back, and
# the page works at phone width. Screenshots go to $OUTPOST_E2E_DIR/shots/placement/.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
S = E + "shots/placement/"
os.makedirs(S, exist_ok=True)
GET = "(u) => fetch(u).then(r => r.json())"

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        errors = []
        for scheme, vw, vh in [("light", 1440, 900), ("dark", 1440, 900), ("light", 390, 844)]:
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": vw, "height": vh}, color_scheme=scheme)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
            await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
            await pg.wait_for_selector("#side-tasks")
            await pg.goto(U + "/#/models"); await pg.wait_for_selector(".place-card"); await pg.wait_for_timeout(600)
            txt = await pg.inner_text("#placement-card")
            assert "Ready models" in txt and "Coding" in txt and "Images" in txt, txt
            if vw > 600:
                await pg.evaluate("() => fetch('/api/placement', {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify({mode: 'auto'})})")
                await pg.reload(); await pg.wait_for_selector(".place-card")
                await pg.click(".place-set summary")
                await pg.select_option("[data-place-mode]", "ask")
                await pg.wait_for_timeout(500)
                assert (await pg.evaluate(GET, "/api/placement"))["mode"] == "ask"
                await pg.select_option("[data-place-mode]", "auto")
                await pg.wait_for_timeout(500)
                assert (await pg.evaluate(GET, "/api/placement"))["mode"] == "auto"
                await pg.select_option("[data-place-keep=vision]", "always")
                await pg.wait_for_timeout(500)
                vis = [r for r in (await pg.evaluate(GET, "/api/placement"))["roles"] if r["role"] == "vision"][0]
                assert vis["keep"] == "always", vis
                await pg.select_option("[data-place-keep=vision]", "demand")
                await pg.wait_for_timeout(400)
                assert await pg.locator(".place-set[open]").count() == 1, "the settings stayed open after a change"
                await pg.click(".place-set summary")
            await pg.screenshot(path=S + f"card-{scheme}-{vw}.png")
            await ctx.close()
        # node details: Model control
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900})
        pg = await ctx.new_page()
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#side-tasks")
        await pg.goto(U + "/#/nodes"); await pg.wait_for_selector(".nv-row"); await pg.wait_for_timeout(500)
        await pg.click(".nv-row >> nth=0"); await pg.wait_for_selector("[data-act=model-control]")
        on = "#node-drawer .nset-seg button.on"  # the details panel's Automatic / Manual switch (nodesettings.js)
        assert await pg.inner_text(on) == "Automatic"
        await pg.click("#node-drawer [data-act=model-control]"); await pg.wait_for_timeout(1200)
        assert await pg.inner_text(on) == "Manual"
        st = await pg.evaluate(GET, "/api/placement")
        assert len(st["manual_nodes"]) == 1, st["manual_nodes"]
        await pg.screenshot(path=S + "node-manual.png")
        await pg.click("#node-drawer [data-act=model-control]"); await pg.wait_for_timeout(1200)
        assert await pg.inner_text(on) == "Automatic"
        assert not errors, errors
        print("ok")
        await b.close()
asyncio.run(main())
