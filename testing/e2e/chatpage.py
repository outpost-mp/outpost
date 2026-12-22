# Chat page layout: model cards on a new chat, docked composer, chats panel, phone sheet.
import asyncio, os
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/chatpage/"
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
        for scheme in ["dark", "light"]:
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900}, color_scheme=scheme, device_scale_factor=1)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            pg.on("console", lambda m: errs.append(m.text) if m.type == "error" and not console_noise(m.text) and "401" not in m.text else None)
            await login(pg)
            await pg.goto(U + "/#/chat"); await pg.wait_for_selector(".mcard"); await pg.wait_for_timeout(800)
            assert await pg.locator(".mcard").count() >= 1, "expected the Auto card"
            await pg.click("[data-specific]")  # specific models and nodes are behind one link under Auto and Research
            await pg.wait_for_selector(".mpick-n")
            assert await pg.locator(".mcard.sel").count() == 1
            await pg.screenshot(path=S + f"empty-{scheme}.png")
            await pg.locator(".mpick-n").first.click()
            assert await pg.locator("#chat-node").input_value() not in ("auto", "research"), "picking a model should set it"
            await pg.fill("#chat-text", "Say hello in one short sentence.")
            await pg.keyboard.press("Control+Enter")
            await pg.wait_for_selector(".chat-answer .chat-text", timeout=60000); await pg.wait_for_timeout(1200)
            assert await pg.locator(".mcard").count() == 0, "cards leave once a chat is open"
            await pg.screenshot(path=S + f"active-{scheme}.png")
            # The chats are listed in the left sidebar; the Chat page has no list of its own.
            assert await pg.locator("#chat-panel, #chat-panel-btn, #chat-list").count() == 0, "the right-hand Chats panel is gone"
            assert await pg.locator("#side-tasks .side-chat").count() >= 1, "the chat is listed in the sidebar"
            assert await pg.locator("#side-tasks .side-chat.active").count() == 1, "and marked as the open one"
            await ctx.close()
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 390, "height": 844}, color_scheme="dark", is_mobile=True, has_touch=True, device_scale_factor=2)
        pg = await ctx.new_page(); pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await login(pg)
        await pg.goto(U + "/#/chat"); await pg.wait_for_selector(".mcard"); await pg.wait_for_timeout(600)
        await pg.screenshot(path=S + "phone-empty.png")
        await pg.click("#side-open"); await pg.wait_for_timeout(300)
        assert await pg.locator("#side-tasks .side-chat").count() >= 1, "phone: the drawer lists the chats"
        await pg.screenshot(path=S + "phone-chats.png")
        await pg.click("#side-tasks .side-chat a >> nth=0"); await pg.wait_for_timeout(1200)
        assert await pg.locator("#side.open").count() == 0, "picking a chat closes the drawer"
        await pg.screenshot(path=S + "phone-active.png")
        await b.close()
        assert not errs, errs
        print("chatpage ok")
asyncio.run(main())
