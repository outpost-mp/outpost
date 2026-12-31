# A schedule asked for in a project chat: the card shows the request and the times and saves nothing; Save schedule
# makes a saved task with a schedule in that project; the Scheduled page lists it. Light, dark and phone screenshots.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
OUT = E + "shots/schedchat/"
os.makedirs(OUT, exist_ok=True)
POST = "(a) => fetch(a[0], {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(a[1] || {})}).then(async (r) => [r.status, await r.json()])"
GET = "(u) => fetch(u).then((r) => r.json())"

async def run():
    async with async_playwright() as p:
        b = await launch(p, args=["--no-sandbox"])
        errors = []
        async def open_as(**kw):
            ctx = await b.new_context(ignore_https_errors=True, **kw)
            page = await ctx.new_page(); page.set_default_timeout(30000)
            page.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
            await page.goto(U + "/"); await page.fill("#pw", open(E + "pw.txt").read().strip()); await page.click("button[type=submit]"); await page.wait_for_selector("#chat-text")
            return page
        pg = await open_as(viewport={"width": 1440, "height": 900}, device_scale_factor=2, color_scheme="light")
        pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Garden shed"}]))[1]["id"]
        await pg.goto(U + "/#/projects/" + pid); await pg.wait_for_selector(".pj-starter")
        await pg.fill("#chat-text", "Check the dependencies every Monday at 9"); await pg.click("#chat-send")
        await pg.wait_for_selector(".sched-card button[data-sched-act=save]")
        text = await pg.inner_text(".sched-card")
        assert "Every Monday at 09:00, controller time" in text and "DEPENDENCIES.md" in text, text
        assert not [t for t in await pg.evaluate(GET, "/api/templates") if t.get("schedule") and t["request"].get("project") == pid], "saved without a click"
        await asyncio.sleep(1); await pg.screenshot(path=OUT + "light.png")
        url = pg.url
        dark = await open_as(viewport={"width": 1440, "height": 900}, device_scale_factor=2, color_scheme="dark")
        await dark.goto(url); await dark.wait_for_selector(".sched-card"); await asyncio.sleep(1); await dark.screenshot(path=OUT + "dark.png")
        phone = await open_as(viewport={"width": 390, "height": 844}, device_scale_factor=2)
        await phone.goto(url); await phone.wait_for_selector(".sched-card"); await asyncio.sleep(1)
        await phone.locator(".sched-card").scroll_into_view_if_needed(); await phone.screenshot(path=OUT + "phone.png")
        over = await phone.evaluate("() => document.documentElement.scrollWidth - window.innerWidth")
        assert over <= 0, "the phone page is %d px too wide" % over
        await pg.click(".sched-card button[data-sched-act=save]")
        await pg.wait_for_function("() => document.querySelector('.sched-card').innerText.includes('Saved.')")
        saved = [t for t in await pg.evaluate(GET, "/api/templates") if t.get("schedule") and t["request"].get("project") == pid]
        assert len(saved) == 1 and saved[0]["request"]["planner"] == "auto" and saved[0].get("next_run"), saved
        await asyncio.sleep(1); await pg.screenshot(path=OUT + "saved.png")
        await pg.click(".sched-card a"); await pg.wait_for_function("() => location.hash === '#/scheduled' && document.body.innerText.includes('Check dependencies')")
        await b.close()
        assert not errors, errors
    print("schedchat ok")

asyncio.run(run())
