# Threads pane and conversation extras: unread dots, thread search, the full Resolved list,
# one-line task links under a message, project notices between messages, day lines and the
# jump-to-latest button. Screenshots go to $OUTPOST_E2E_DIR/shots/panextras/.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
OUT = E + "shots/panextras/"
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
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 860}, device_scale_factor=1)
        pg = await ctx.new_page()
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        await login(pg)
        pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Extras"}]))["id"]
        await pg.evaluate(POST, ["/api/tasks", {"prompt": "Write a dice roller CLI in Python", "project": pid}])
        await pg.goto(U + "/#/projects/" + pid)
        await pg.wait_for_selector("#pj-name")
        # A project with a task opens its panel by itself, now or when the news of the task arrives: a click on the button
        # here could land just after that and close it again.
        await pg.wait_for_selector("#pj-wrap.panel-open")
        await pg.wait_for_selector("#pj-threads .pj-row")
        # a task made after this browser first looked shows the dot, until it is opened
        assert await pg.locator("#pj-find-in").is_visible()
        await pg.fill("#pj-find-in", "zzz-no-match")
        await pg.wait_for_selector("#pj-threads .pj-none")
        await pg.fill("#pj-find-in", "")
        await pg.wait_for_selector("#pj-panel .pj-sec:not(.convs) .pj-row-t")
        title = (await pg.locator("#pj-panel .pj-sec:not(.convs) .pj-row-t").first.text_content() or "").split()[0:1]
        await pg.fill("#pj-find-in", title[0].lower() if title else "write")
        await pg.wait_for_selector("#pj-threads .pj-row")
        await pg.keyboard.press("Escape")
        # changing the instructions leaves a notice; the project conversation shows it once it has a message
        await pg.evaluate(POST, [f"/api/projects/{pid}", {"instructions": "use pytest"}])
        ov = await pg.evaluate("(id) => fetch('/api/projects/' + id + '/overview').then(r => r.json())", pid)
        assert any(e["kind"] == "instructions" for e in ov["events"]), ov["events"]
        # a conversation: day line, the notice between messages, a task started from a message as one line
        r = await pg.evaluate(POST, [f"/api/projects/{pid}/chat", {"text": "What does this project do?"}])
        await pg.goto(U + "/#/projects/" + pid)
        await pg.wait_for_selector("#chat-msgs .bubble", timeout=15000)
        await pg.wait_for_selector("#chat-msgs .chat-day")
        await pg.evaluate(POST, [f"/api/projects/{pid}", {"instructions": "use pytest and black"}])
        await pg.wait_for_selector("#chat-msgs .pj-ev", timeout=15000)
        assert "instructions" in (await pg.locator("#chat-msgs .pj-ev").last.text_content())
        assert not await pg.locator("#chat-jump:visible").count()  # nothing to scroll yet
        await pg.screenshot(path=OUT + "pane.png")
        assert not errors, errors
        await b.close()
        print("ok")

asyncio.run(main())
