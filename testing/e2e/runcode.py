# Run code in chat: turn on "Run code" for a new chat, the model runs a program that fails,
# fixes it, and the run cards show code, output, a chart and a CSV download (light, dark, phone).
import asyncio, os
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/runcode/"
os.makedirs(S, exist_ok=True)
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise, answer_details
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

async def idle(pg):
    await pg.wait_for_timeout(700)
    await pg.wait_for_function("() => !document.querySelector('#chat-stop') || document.querySelector('#chat-stop').classList.contains('hidden')", timeout=120000)
    await pg.wait_for_timeout(500)

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 900}, color_scheme="light", device_scale_factor=2)
        pg = await ctx.new_page()
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/")
        await pg.fill("#pw", pw); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#side-tasks"); await pg.wait_for_timeout(1000)
        await pg.goto(U + "/#/chat"); await pg.wait_for_selector(".mcard")
        # Run code is off until the person switches it on
        if await pg.get_attribute("#chat-run", "aria-pressed") != "true":
            await pg.click("#chat-plus"); await pg.click("[data-sk-menu=run]")
        assert await pg.get_attribute("#chat-run", "aria-pressed") == "true"
        await pg.fill("#chat-text", "Sum these numbers and chart them: 3 1 4 1 5 9 2 6")
        await pg.click("#chat-send")
        await pg.wait_for_selector(".run-files img", timeout=120000); await idle(pg)
        # the files a run returned show with the answer; the code and its output are a detail
        assert await pg.locator(".run-card summary").count() == 0
        await answer_details(pg)
        await pg.wait_for_selector(".run-card >> nth=1")
        heads = await pg.locator(".run-card summary").all_inner_texts()
        assert "Ran Python on" in heads[0] and "exit 1" in heads[0] and "exit 0" in heads[1] and "2 files" in heads[1], heads
        ans = await pg.inner_text(".chat-answer .chat-text")
        assert "sum 31 max 9" in ans, ans
        await pg.wait_for_selector(".run-files img")
        ok = await pg.evaluate("() => { const i = document.querySelector('.run-files img'); return i.complete && i.naturalWidth > 0; }")
        assert ok, "chart did not load"
        await pg.click(".run-card >> nth=0 >> summary")
        assert "NameError" in await pg.inner_text(".run-card >> nth=0 >> .run-out")
        r = await pg.request.get(U + await pg.get_attribute(".run-dl a:has-text('numbers.csv')", "href"))
        assert r.ok and "9" in await r.text(), await r.text()
        assert await pg.get_attribute("#chat-run", "aria-pressed") == "true"  # kept on the new chat
        await pg.screenshot(path=S + "chat-light.png")
        await pg.emulate_media(color_scheme="dark"); await pg.wait_for_timeout(500)
        await pg.screenshot(path=S + "chat-dark.png")
        await pg.set_viewport_size({"width": 390, "height": 844}); await pg.wait_for_timeout(600)
        await pg.screenshot(path=S + "chat-phone-dark.png")
        # An edited file that lost a row says so, to the model and under the file.
        await pg.set_viewport_size({"width": 1280, "height": 900}); await pg.wait_for_timeout(400)
        await pg.set_input_files("#chat-file", [{"name": "costs.csv", "mimeType": "text/csv", "buffer": b"Item,Cost\nRent,1200\nPower,150\n"}])
        await pg.wait_for_timeout(800)
        await pg.fill("#chat-text", "Add a row for Internet, 60, to costs.csv")
        await pg.click("#chat-send")
        await pg.wait_for_selector(".run-lost", timeout=120000); await idle(pg)
        lost = "\n".join(await pg.locator(".run-lost").all_inner_texts())
        assert 'the row "Total | 1350" still has the sum from before the edit' in lost, lost
        assert 'costs.csv no longer has: the row "Power | 150".' in lost, lost
        assert "I was told what is missing" in await pg.inner_text(".chat-answer >> nth=-1"), "the model was not told"
        for name, scheme, size in (("lost-light", "light", (1280, 900)), ("lost-dark", "dark", (1280, 900)), ("lost-phone-dark", "dark", (390, 844))):
            await pg.emulate_media(color_scheme=scheme); await pg.set_viewport_size({"width": size[0], "height": size[1]}); await pg.wait_for_timeout(500)
            await pg.locator(".run-lost >> nth=-1").scroll_into_view_if_needed()
            await pg.screenshot(path=S + name + ".png")
        # Turning it off sticks after a reload.
        await pg.set_viewport_size({"width": 1280, "height": 900})
        await pg.click("#chat-plus"); await pg.click("[data-sk-menu=run]"); await pg.wait_for_timeout(500)
        await pg.reload(); await pg.wait_for_selector(".run-files")
        assert await pg.get_attribute("#chat-run", "aria-pressed") == "false"
        await b.close()
        assert not errs, errs
        print("ok", S)

asyncio.run(main())
