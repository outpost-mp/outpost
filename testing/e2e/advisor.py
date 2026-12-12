# Hardware advisor card on the Models page ("What would unlock more"): present, opens, lists bigger models; screenshots dark, light, phone.
import asyncio, os
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/advisor/"
os.makedirs(S, exist_ok=True)
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        for scheme, vp in [("dark", (1440, 900)), ("light", (1440, 900)), ("light", (390, 800))]:
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": vp[0], "height": vp[1]}, color_scheme=scheme)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            await pg.goto(U + "/")
            await pg.fill("#pw", pw); await pg.click("button[type=submit]")
            await pg.wait_for_selector("#tile-nodes, #side-tasks"); await pg.wait_for_timeout(1500)
            await pg.goto(U + "/#/models"); await pg.wait_for_selector("#advisor-card .advisor", timeout=20000)
            assert await pg.locator(".advisor-list li").count() == 0 or not await pg.locator(".advisor-list").is_visible(), "closed by default"
            await pg.click("#advisor-card summary"); await pg.wait_for_timeout(300)
            n = await pg.locator(".advisor-list li").count()
            assert n >= 1, "advice rows"
            assert "estimate" in (await pg.locator("#advisor-card .hint").inner_text()).lower()
            await pg.locator("#advisor-card").scroll_into_view_if_needed()
            await pg.screenshot(path=S + f"advisor-{scheme}-{vp[0]}.png")
            await ctx.close()
        assert not errs, errs
        await b.close()
    print("advisor ok")
asyncio.run(main())
