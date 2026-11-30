# A conversation chosen in the project's Threads list opens inside the pane (the chat view moves
# there, the main pane waits with a note), ‹ Threads and Esc go back, ✕ and "Show it here" bring it
# back to the main view; on a phone the conversation opens in the main view. Shots in $OUTPOST_E2E_DIR/shots/chatpane/.
import asyncio, os
from playwright.async_api import async_playwright
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
OUT = E + "shots/chatpane/"
os.makedirs(OUT, exist_ok=True)
U = "https://127.0.0.1:18460"
POST = "(a) => fetch(a[0], {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(a[1] || {})}).then(r => r.json())"

async def until(pg, expr, timeout=15000):
    for _ in range(timeout // 100):
        if await pg.evaluate(f"() => !!({expr})"):
            return
        await pg.wait_for_timeout(100)
    raise AssertionError("timed out: " + expr)

async def login(pg):
    await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
    await pg.wait_for_selector("#nt-prompt")

async def main():
    async with async_playwright() as p:
        b = await p.chromium.launch(executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        errors = []
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1600, "height": 900}, device_scale_factor=1)
        pg = await ctx.new_page()
        pg.on("pageerror", lambda e: errors.append(str(e)))
        await login(pg)
        pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Pane chat"}]))["id"]
        c1 = (await pg.evaluate(POST, ["/api/chats", {"text": "First question", "node": "planner", "project_id": pid}]))["id"]
        c2 = (await pg.evaluate(POST, ["/api/chats", {"text": "Second question", "node": "planner", "project_id": pid}]))["id"]
        await pg.goto(U + "/#/projects/" + pid)
        await pg.wait_for_selector("#pj-name")
        if not await pg.locator("#pj-wrap.panel-open").count():
            await pg.click("#pj-threads-btn")
        await pg.wait_for_selector(f"#pj-threads .pj-conv-row[data-chat='{c1}'] .pj-row-main")
        await pg.click(f"#pj-threads .pj-conv-row[data-chat='{c1}'] .pj-row-main")
        await until(pg, f"location.hash === '#/projects/{pid}/pane/{c1}'")
        await until(pg, "document.querySelector('#pj-panel > #chat-main')")
        assert await pg.locator("#pj-panel #chat-text").is_visible()
        assert not await pg.locator("#pj-threads").is_visible() and not await pg.locator("#pj-tabs").is_visible()
        assert await pg.locator("#pj-pane-back").is_visible() and not await pg.locator("#pj-pane-full").is_visible()
        assert await pg.locator("#pj-conv-away").is_visible()
        await pg.screenshot(path=OUT + "in-pane.png")
        # back arrow: list again, the conversation returns to the main view
        await pg.click("#pj-pane-back")
        await until(pg, f"location.hash === '#/projects/{pid}'")
        await until(pg, "document.querySelector('#pj-conv > #chat-main')")
        assert await pg.locator("#pj-threads").is_visible() and not await pg.locator("#pj-conv-away").is_visible()
        # Esc goes back too
        await pg.click(f"#pj-threads .pj-conv-row[data-chat='{c2}'] .pj-row-main")
        await until(pg, f"location.hash === '#/projects/{pid}/pane/{c2}'")
        await pg.locator("#pj-panel-close").focus(); await pg.keyboard.press("Escape")
        await until(pg, f"location.hash === '#/projects/{pid}'")
        # ✕ closes the pane and shows the conversation in the main view
        await pg.click(f"#pj-threads .pj-conv-row[data-chat='{c1}'] .pj-row-main")
        await until(pg, f"location.hash === '#/projects/{pid}/pane/{c1}'")
        await pg.click("#pj-panel-close")
        await until(pg, f"location.hash === '#/projects/{pid}/chats/{c1}'")
        await until(pg, "document.querySelector('#pj-conv > #chat-main')")
        # "Show it here"
        await pg.click("#pj-threads-btn")
        await pg.click(f"#pj-threads .pj-conv-row[data-chat='{c2}'] .pj-row-main")
        await until(pg, f"location.hash === '#/projects/{pid}/pane/{c2}'")
        await pg.click("#pj-away-show")
        await until(pg, f"location.hash === '#/projects/{pid}/chats/{c2}'")
        await until(pg, "document.querySelector('#pj-conv > #chat-main')")
        # a narrow window: the pane address falls back to the main view
        await pg.set_viewport_size({"width": 700, "height": 900})
        await pg.goto(U + f"/#/projects/{pid}/pane/{c1}"); await pg.reload()
        await until(pg, f"location.hash === '#/projects/{pid}/chats/{c1}'")
        assert not errors, errors
        await b.close()
        print("chatpane ok")
asyncio.run(main())
