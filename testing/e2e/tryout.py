# Try a model on my chats: after one chat exists, Models page -> Try a model on my chats -> Start, the replayed answer appears beside the old one.
import asyncio, os
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/tryout/"
os.makedirs(S, exist_ok=True)
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        for scheme, vp in [("light", (1360, 900)), ("dark", (1360, 900)), ("light", (390, 800))]:
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": vp[0], "height": vp[1]}, color_scheme=scheme)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]")
            await pg.wait_for_selector("#tile-nodes, #side-tasks"); await pg.wait_for_timeout(1200)
            if scheme == "light" and vp[0] > 400:  # one chat to replay
                await pg.goto(U + "/#/chat"); await pg.wait_for_selector(".mcard")
                await pg.fill("#chat-text", "How does a hash map work?"); await pg.click("#chat-send")
                await pg.wait_for_selector(".chat-answer .chat-text", timeout=60000)
                await pg.wait_for_function("() => document.querySelector('#chat-stop').classList.contains('hidden')", timeout=60000)
            await pg.goto(U + "/#/models"); await pg.wait_for_selector("#try-open")
            await pg.click("#try-open")
            await pg.wait_for_selector("#modal-try:not(.hidden)")
            await pg.select_option("#try-count", "3")
            await pg.click("#try-run")
            await pg.wait_for_function("() => !document.getElementById('try-run').disabled", timeout=90000)
            assert "answered" in await pg.inner_text("#try-sum"), "summary"
            await pg.click("#try-items .try-item summary"); await pg.wait_for_timeout(300)
            txt = await pg.inner_text("#try-items")
            assert "How does a hash map work?" in txt and "Before" in txt and "Now" in txt, txt
            await pg.screenshot(path=S + f"tryout-{scheme}-{vp[0]}.png")
            await ctx.close()
        assert not errs, errs
        await b.close()
    print("tryout ok")
asyncio.run(main())
