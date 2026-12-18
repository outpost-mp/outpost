# New project welcome: a quiet greeting with starter buttons that fill the message box, and the
# empty Threads pane's one-line explanation. Screenshots go to $OUTPOST_E2E_DIR/shots/pjwelcome/.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
OUT = E + "shots/pjwelcome/"
os.makedirs(OUT, exist_ok=True)
U = "https://127.0.0.1:18460"
POST = "(a) => fetch(a[0], {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(a[1] || {})}).then(r => r.json())"

async def login(pg):
    await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
    await pg.wait_for_selector("#chat-text")

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        errors = []
        for name, vp, scheme in [("desktop-light", (1440, 860), "light"), ("desktop-dark", (1440, 860), "dark"), ("phone-dark", (390, 800), "dark")]:
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": vp[0], "height": vp[1]}, device_scale_factor=1, color_scheme=scheme)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
            await login(pg)
            pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Dice roller"}]))["id"]
            await pg.goto(U + "/#/projects/" + pid)
            await pg.wait_for_selector(".pj-starter")
            assert await pg.locator(".pj-starter").count() == 3
            if vp[0] > 900 and not await pg.locator("#pj-wrap.panel-open").count():
                await pg.click("#pj-threads-btn")
            await pg.wait_for_selector("#pj-threads .pj-th-empty, #pj-panel .pj-th-empty", state="attached")
            await pg.screenshot(path=OUT + name + ".png")
            if name == "desktop-light":
                assert await pg.locator(".pj-starter").all_inner_texts() == ["↺ Pick up recent work", "☰ Make a plan", "＋ Add context"]
                await pg.click(".pj-starter >> nth=1")
                assert "step-by-step plan" in await pg.input_value("#chat-text")
                assert await pg.locator("#pj-mode [data-mode=ask][aria-pressed=true]").count() == 1
                await pg.click(".pj-starter >> nth=0")
                assert "where things stand" in await pg.input_value("#chat-text")
                await pg.fill("#chat-text", "")
                await pg.click(".pj-starter >> nth=2")  # Add context opens the pane's Context tab
                await pg.wait_for_selector("#pj-tab-context[aria-selected=true]")
                assert await pg.locator("#pj-context").is_visible()
            await ctx.close()
        await b.close()
        assert not errors, errors
    print("pjwelcome ok")
asyncio.run(main())
