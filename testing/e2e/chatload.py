# Load from chat: a plain "load X on <node>" line runs as /load, a catalog model that would download asks on a
# card, Skip loads nothing, and a model that is already loaded needs no card.
import asyncio, os, sys
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/chatload/"
os.makedirs(S, exist_ok=True)
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

async def login(pg):
    await pg.goto(U + "/")
    await pg.fill("#pw", pw); await pg.click("button[type=submit]")
    await pg.wait_for_selector("#tile-nodes, #side-tasks"); await pg.wait_for_timeout(2500)

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        for scheme, vp in [("dark", {"width": 1440, "height": 900}), ("light", {"width": 1440, "height": 900}), ("phone", {"width": 390, "height": 844})]:
            ctx = await b.new_context(ignore_https_errors=True, viewport=vp, color_scheme="light" if scheme == "light" else "dark", device_scale_factor=2 if scheme != "phone" else 3)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            await login(pg)
            node = await pg.evaluate("state.nodes.find((n) => n.online) && nodeName(state.nodes.find((n) => n.online))")
            assert node, "no online node"
            await pg.goto(U + "/#/chat"); await pg.wait_for_selector("#chat-text"); await pg.wait_for_timeout(800)
            await pg.fill("#chat-text", f"load qwen3.5-0.8b on {node}")
            await pg.keyboard.press("Control+Enter")
            card = pg.locator(".chat-prompt:has([data-prompt])")
            await card.wait_for(timeout=20000)
            txt = await card.inner_text()
            assert "Load a model on" in txt and "Hugging Face" in txt, txt
            await pg.wait_for_timeout(500)
            await pg.screenshot(path=S + f"card-{scheme}.png")
            await card.locator("[data-prompt=no]").click()
            await pg.locator(".msgs, #chat-msgs").get_by_text("Not loaded").wait_for(timeout=20000)
            # Already loaded: the typed command answers at once, with no card.
            loaded = await pg.evaluate("(state.nodes.find((n) => n.online).heartbeat || {}).loaded_model")
            if loaded:
                await pg.fill("#chat-text", f"/load {loaded} on {node}")
                await pg.keyboard.press("Control+Enter")
                await pg.locator("#chat-msgs").get_by_text("is already loaded").wait_for(timeout=20000)
            await pg.screenshot(path=S + f"after-{scheme}.png")
            await ctx.close()
        await b.close()
        if errs:
            print("page errors:", errs); sys.exit(1)
        print("chatload ok")

asyncio.run(main())
