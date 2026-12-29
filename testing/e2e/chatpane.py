# A thread chosen in the project's Threads list opens inside the pane, in a frame, while the project
# chat stays in the main view; ‹ Threads and Esc go back, ✕ closes it, ↗ opens the thread in the main
# view; the project chat's own row opens in the main view; on a phone a thread opens in the main view.
# Shots in $OUTPOST_E2E_DIR/shots/chatpane/.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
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

async def frame_loaded(pg, th):
    for _ in range(150):
        h = await pg.query_selector("#pj-frame")
        f = h and await h.content_frame()
        try:
            if f and await f.evaluate(f"() => {{ try {{ return chatCur && chatCur.id === '{th}'; }} catch (e) {{ return false; }} }}"): return
        except Exception:
            pass  # the frame is navigating
        await pg.wait_for_timeout(100)
    raise AssertionError("the thread did not load in the frame")

async def login(pg):
    await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
    await pg.wait_for_selector("#chat-text")

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        errors = []
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1600, "height": 900}, device_scale_factor=1)
        pg = await ctx.new_page()
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        await login(pg)
        pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Pane chat"}]))["id"]
        main_id = (await pg.evaluate(POST, ["/api/chats", {"text": "First question", "node": "planner", "project_id": pid}]))["id"]
        th = (await pg.evaluate(POST, ["/api/chats", {"text": "Second question", "node": "planner", "project_id": pid, "parent_id": main_id}]))["id"]
        await pg.goto(U + "/#/projects/" + pid)
        await pg.wait_for_selector("#pj-name")
        await until(pg, f"chatCur && chatCur.id === '{main_id}'")  # the project address opens the project chat
        if not await pg.locator("#pj-wrap.panel-open").count():
            await pg.click("#pj-threads-btn")
        await pg.wait_for_selector(f"#pj-threads .pj-conv-row[data-chat='{th}'] .pj-row-main")
        assert await pg.locator(f"#pj-threads .pj-conv-row[data-chat='{main_id}'][data-main]").count() == 1
        await pg.click(f"#pj-threads .pj-conv-row[data-chat='{th}'] .pj-row-main")
        await until(pg, f"location.hash === '#/projects/{pid}/pane/{th}'")
        fr = pg.frame_locator("#pj-frame")
        await fr.locator("#chat-text").wait_for()
        await frame_loaded(pg, th)
        await fr.locator(".pj-fwd").wait_for(state="visible", timeout=10000)
        assert not await fr.locator(".side").is_visible() and not await fr.locator(".pj-bar").is_visible()
        await until(pg, f"chatCur && chatCur.id === '{main_id}'")  # the project chat stays in the middle
        assert await pg.locator("#pj-conv > #chat-main #chat-text").is_visible()
        assert not await pg.locator("#pj-threads").is_visible() and not await pg.locator("#pj-tabs").is_visible()
        assert await pg.locator("#pj-pane-back").is_visible() and await pg.locator("#pj-pane-full").get_attribute("href") == f"#/projects/{pid}/chats/{th}"
        await pg.screenshot(path=OUT + "in-pane.png")
        # back arrow: the list again, the frame is emptied
        await pg.click("#pj-pane-back")
        await until(pg, f"location.hash === '#/projects/{pid}'")
        await pg.wait_for_selector("#pj-threads", state="visible")
        await pg.wait_for_selector("#pj-frame", state="hidden")
        # Esc goes back too. Wait for the thread to load in the frame first: once loaded it puts the focus in its own
        # message box, and an Esc that lands there stays in the frame (nightly CI, slower than a laptop, hit that).
        await pg.click(f"#pj-threads .pj-conv-row[data-chat='{th}'] .pj-row-main")
        await until(pg, f"location.hash === '#/projects/{pid}/pane/{th}'")
        await frame_loaded(pg, th); await pg.wait_for_timeout(300)
        await pg.locator("#pj-panel-close").focus(); await pg.keyboard.press("Escape")
        await until(pg, f"location.hash === '#/projects/{pid}'")
        # Esc typed in the thread's own message box (where the focus lands) goes back too
        await pg.click(f"#pj-threads .pj-conv-row[data-chat='{th}'] .pj-row-main")
        await until(pg, f"location.hash === '#/projects/{pid}/pane/{th}'")
        await frame_loaded(pg, th)
        await fr.locator("#chat-text").focus(); await pg.keyboard.press("Escape")
        await until(pg, f"location.hash === '#/projects/{pid}'")
        # Esc that closes something open in the thread (the ＋ menu, the file viewer) stays there; the next one goes back
        await pg.click(f"#pj-threads .pj-conv-row[data-chat='{th}'] .pj-row-main")
        await until(pg, f"location.hash === '#/projects/{pid}/pane/{th}'")
        await frame_loaded(pg, th)
        await fr.locator("#chat-plus").click(); await fr.locator("#chat-plus-menu").wait_for(state="visible")
        await pg.keyboard.press("Escape"); await fr.locator("#chat-plus-menu").wait_for(state="hidden")
        frame = await (await pg.query_selector("#pj-frame")).content_frame()
        await frame.evaluate("() => { const a = document.createElement('a'); a.href = '/style.css'; a.textContent = 'style.css'; document.querySelector('main').append(a); fvOpen(a); a.remove(); }"); await fr.locator("#fileview").wait_for()
        await pg.keyboard.press("Escape"); await fr.locator("#fileview").wait_for(state="detached")
        await pg.wait_for_timeout(300)
        assert await pg.evaluate("() => location.hash") == f"#/projects/{pid}/pane/{th}", "Esc left the thread"
        await fr.locator("#chat-text").focus(); await pg.keyboard.press("Escape")
        await until(pg, f"location.hash === '#/projects/{pid}'")
        # ✕ closes the pane and the thread; the project chat stays
        await pg.click(f"#pj-threads .pj-conv-row[data-chat='{th}'] .pj-row-main")
        await until(pg, f"location.hash === '#/projects/{pid}/pane/{th}'")
        await pg.click("#pj-panel-close")
        await until(pg, f"location.hash === '#/projects/{pid}'")
        await until(pg, f"chatCur && chatCur.id === '{main_id}'")
        # ↗ opens the thread in the main view
        await pg.click("#pj-threads-btn")
        await pg.click(f"#pj-threads .pj-conv-row[data-chat='{th}'] .pj-row-main")
        await until(pg, f"location.hash === '#/projects/{pid}/pane/{th}'")
        await pg.click("#pj-pane-full")
        await until(pg, f"location.hash === '#/projects/{pid}/chats/{th}'")
        await until(pg, f"chatCur && chatCur.id === '{th}'")
        # the project chat's row opens it in the main view, not in the pane
        if not await pg.locator("#pj-wrap.panel-open").count(): await pg.click("#pj-threads-btn")
        await pg.click(f"#pj-threads .pj-conv-row[data-chat='{main_id}'] .pj-row-main")
        await until(pg, f"location.hash === '#/projects/{pid}/chats/{main_id}'")
        # a narrow window: the pane address falls back to the main view
        await pg.set_viewport_size({"width": 700, "height": 900})
        # A fresh load: a reload right after changing only the hash races the app's own redirect (WebKit hung there).
        await pg.goto("about:blank"); await pg.goto(U + f"/#/projects/{pid}/pane/{th}")
        await until(pg, f"location.hash === '#/projects/{pid}/chats/{th}'")
        assert not errors, errors
        await b.close()
        print("chatpane ok")
asyncio.run(main())
