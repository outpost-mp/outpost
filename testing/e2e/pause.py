# Pause a project: Pause in the project's menu, work asked for meanwhile waits (the chat still answers), the banner
# and the thread list say so, one task's Resume is refused, and Resume project starts what waited.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
OUT = E + "shots/pause/"
os.makedirs(OUT, exist_ok=True)
POST = "(a) => fetch(a[0], {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(a[1] || {})}).then(async (r) => [r.status, await r.json()])"
GET = "(u) => fetch(u).then((r) => r.json())"

async def run():
    async with async_playwright() as p:
        b = await launch(p, args=["--no-sandbox"])
        errors = []
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900}, device_scale_factor=2, color_scheme="light")
        pg = await ctx.new_page(); pg.set_default_timeout(30000)
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        async def login(page):
            await page.goto(U + "/"); await page.fill("#pw", open(E + "pw.txt").read().strip()); await page.click("button[type=submit]"); await page.wait_for_selector("#chat-text")
        await login(pg)
        pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Pause me"}]))[1]["id"]
        await pg.goto(U + "/#/projects/" + pid); await pg.wait_for_selector(".pj-starter")
        await pg.click("#pj-name-btn"); await pg.click("[data-pctx=pause]")
        await pg.wait_for_selector("#pj-paused:not(.hidden)")
        assert "Paused by you just now" in await pg.inner_text("#pj-paused")
        assert await pg.get_attribute("#chat-text", "placeholder") == "Paused: work waits for Resume"
        await pg.fill("#chat-text", "Build a word counter script"); await pg.click("#chat-send")
        task = None
        for _ in range(60):
            ts = [t for t in await pg.evaluate(GET, "/api/tasks") if t.get("project_id") == pid]
            if ts and ts[0]["status"] == "interrupted":
                task = ts[0]; break
            await asyncio.sleep(0.5)
        assert task and task.get("project_paused"), "the task did not wait: %r" % task
        await pg.wait_for_selector("#pj-threads .g-paused")
        await pg.wait_for_function("() => document.querySelector('#pj-paused').innerText.includes('1 task waits')")
        await asyncio.sleep(1)
        await pg.screenshot(path=OUT + "light.png")
        status, body = await pg.evaluate(POST, ["/api/tasks/%s/resume" % task["id"], {}])
        assert status == 409 and "paused" in body["error"], (status, body)
        dark = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900}, device_scale_factor=2, color_scheme="dark")
        d = await dark.new_page(); await login(d); await d.goto(U + "/#/projects/" + pid); await d.wait_for_selector("#pj-threads .g-paused"); await asyncio.sleep(1)
        await d.screenshot(path=OUT + "dark.png")
        await d.goto(U + "/#/projects"); await d.wait_for_selector(".pj-card-pills >> visible=true"); await asyncio.sleep(1)
        await d.screenshot(path=OUT + "list.png")
        phone = await b.new_context(ignore_https_errors=True, viewport={"width": 390, "height": 844}, device_scale_factor=2)
        ph = await phone.new_page(); await login(ph); await ph.goto(U + "/#/projects/" + pid); await ph.wait_for_selector("#pj-paused:not(.hidden)"); await asyncio.sleep(1)
        await ph.screenshot(path=OUT + "phone.png")
        await pg.click("#pj-paused [data-act=proj-resume]")
        await pg.wait_for_selector("#pj-paused.hidden", state="attached")
        for _ in range(60):
            t = await pg.evaluate(GET, "/api/tasks/" + task["id"])
            if t["status"] != "interrupted":
                break
            await asyncio.sleep(0.5)
        assert t["status"] != "interrupted", t["status"]
        await b.close()
        assert not errors, errors
    print("pause ok")

asyncio.run(run())
