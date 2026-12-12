# Phoning home: the three-way setting under Settings, Security, and the
# "Internet for code" switch in a chat's + menu, which exists only when the setting is Per chat (light, dark, phone).
import asyncio, os
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/ownnet/"
os.makedirs(S, exist_ok=True)
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

async def login(pg):
    await pg.goto(U + "/")
    await pg.fill("#pw", pw); await pg.click("button[type=submit]")
    await pg.wait_for_selector("#side-tasks"); await pg.wait_for_timeout(1500)

async def card(pg):
    await pg.goto(U + "/#/settings"); await pg.wait_for_timeout(800)
    await pg.click("text=Security and tokens"); await pg.wait_for_selector("#set-ownnet")
    await pg.evaluate("() => document.getElementById('set-ownnet-card').scrollIntoView({block: 'center'})")
    await pg.wait_for_timeout(300)

async def mode(pg):
    return await pg.get_attribute("#set-ownnet button.on", "data-v")

async def run_on(pg):
    if await pg.get_attribute("#chat-run", "aria-pressed") != "true":
        await pg.click("#chat-plus"); await pg.click("[data-sk-menu=run]")

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        for scheme in ["light", "dark"]:
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900}, color_scheme=scheme, device_scale_factor=2)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            await login(pg)
            await card(pg)
            if await mode(pg) != "chat":  # an earlier run stopped half way
                await pg.click("#set-ownnet [data-v=chat]"); await pg.wait_for_timeout(600)
            assert await mode(pg) == "chat", "Per chat is the setting at first"
            assert "unless you turn on Internet for code" in await pg.inner_text("#set-ownnet-mode")
            await pg.screenshot(path=S + f"settings-chat-{scheme}.png")
            # Per chat: the switch is in the + menu once Run code is on, off at first, and shows as a chip while on.
            await pg.goto(U + "/#/chat"); await pg.wait_for_selector(".mcard")
            await pg.click("#chat-plus")
            assert await pg.locator("[data-sk-menu=net]").count() == 0, "no switch while Run code is off"
            await pg.keyboard.press("Escape")
            await run_on(pg)
            await pg.click("#chat-plus"); await pg.wait_for_selector("[data-sk-menu=net]")
            assert await pg.get_attribute("[data-sk-menu=net]", "aria-pressed") == "false", "blocked at first"
            await pg.screenshot(path=S + f"menu-{scheme}.png")
            await pg.click("[data-sk-menu=net]")
            await pg.wait_for_selector("[data-sk-chip=net]")
            await pg.screenshot(path=S + f"chip-{scheme}.png")
            await pg.click("[data-sk-chip=net]")
            assert await pg.locator("[data-sk-chip=net]").count() == 0, "the chip blocks it again"
            if scheme == "light":
                # On: no switch in any chat. Off: none either.
                for v, words in [("on", "neither can a program"), ("off", "may connect to the internet")]:
                    await card(pg)
                    await pg.click(f"#set-ownnet [data-v={v}]"); await pg.wait_for_timeout(700)
                    assert await mode(pg) == v and words in await pg.inner_text("#set-ownnet-mode"), v
                    await card(pg)
                    assert await mode(pg) == v, f"{v} was not saved"
                    if v == "on":
                        await pg.screenshot(path=S + "settings-on-light.png")
                    await pg.goto(U + "/#/chat"); await pg.wait_for_selector(".mcard")
                    await run_on(pg)
                    await pg.click("#chat-plus"); await pg.wait_for_selector("[data-sk-menu=run]")
                    assert await pg.locator("[data-sk-menu=net]").count() == 0, f"{v}: a chat has no switch"
                    await pg.keyboard.press("Escape")
                await card(pg)
                await pg.click("#set-ownnet [data-v=chat]"); await pg.wait_for_timeout(700)
            await ctx.close()
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 390, "height": 844}, color_scheme="dark", is_mobile=True, has_touch=True, device_scale_factor=2)
        pg = await ctx.new_page(); pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await login(pg)
        await card(pg); await pg.screenshot(path=S + "settings-phone.png")
        await pg.goto(U + "/#/chat"); await pg.wait_for_selector(".mcard")
        await run_on(pg)
        await pg.click("#chat-plus"); await pg.click("[data-sk-menu=net]")
        await pg.click("#chat-plus"); await pg.wait_for_selector("[data-sk-menu=net][aria-pressed=true]")
        await pg.screenshot(path=S + "menu-phone.png")
        assert not await pg.locator("[data-sk-chip=net]").is_visible(), "phone: no chip, the + menu shows the state"
        await b.close()
        assert not errs, errs
        print("ownnet ok")
asyncio.run(main())
