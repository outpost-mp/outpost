# Project threads: in a new project the first message goes to the project chat in the middle; the
# node planner answers and starts a thread for work that needs its own conversation; the thread opens
# in the pane (a frame) with a click and answers there while the project chat stays put; the answer shows a
# line for the thread; the Threads list has the threads only; ＋ New thread starts one by hand in the pane;
# on a phone the card opens the thread in the main view. Light, dark, phone shots in
# $OUTPOST_E2E_DIR/shots/projthreads/.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
OUT = E + "shots/projthreads/"
os.makedirs(OUT, exist_ok=True)
U = "https://127.0.0.1:18460"
POST = "(a) => fetch(a[0], {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(a[1] || {})}).then(r => r.json())"

async def until(pg, expr, timeout=30000):
    for _ in range(timeout // 100):
        if await pg.evaluate(f"() => !!({expr})"):
            return
        await pg.wait_for_timeout(100)
    raise AssertionError("timed out: " + expr)

async def in_frame(pg, expr, timeout=30000):
    # let-declared globals are not window properties, so evaluate inside the frame itself
    for _ in range(timeout // 100):
        h = await pg.query_selector("#pj-frame")
        f = h and await h.content_frame()
        try:
            if f and await f.evaluate(f"() => {{ try {{ return !!({expr}); }} catch (e) {{ return false; }} }}"):
                return
        except Exception:
            pass
        await pg.wait_for_timeout(100)
    raise AssertionError("timed out in the frame: " + expr)

async def login(pg):
    await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
    await pg.wait_for_selector("#chat-text")

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        errors = []
        for scheme in ("light", "dark"):
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 860}, color_scheme=scheme, device_scale_factor=2)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
            await login(pg)
            pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Threads " + scheme}]))["id"]
            await pg.goto(U + "/#/projects/" + pid)
            await pg.wait_for_selector("#chat-text")
            await pg.fill("#chat-text", "Please review the README and tell me what to add")
            await pg.click("#chat-send")
            # the answer starts a thread, which works by itself; a click on its line opens it in the pane
            await pg.click("#chat-msgs .pj-thline a")
            await until(pg, f"/^#\\/projects\\/{pid}\\/pane\\/chat_/.test(location.hash)")
            th = (await pg.evaluate("location.hash")).rsplit("/", 1)[1]
            await until(pg, f"chatCur && chatCur.messages.some((m) => (m.threads || []).includes('{th}'))")
            main_id = await pg.evaluate("chatCur.id")
            assert await pg.locator(f"#chat-msgs .pj-thline[data-thread='{th}']").count() == 1, "a thread card under the answer"
            assert "[start thread]" not in await pg.inner_text("#chat-msgs")
            await in_frame(pg, f"chatCur && chatCur.id === '{th}' && chatCur.messages.length >= 2 && !chatCur.busy")
            fr = pg.frame_locator("#pj-frame")
            assert "missing an install section" in await fr.locator("#chat-msgs").inner_text()
            await fr.locator(".pj-fwd").wait_for(state="visible", timeout=10000)  # the frame may still be drawing
            await until(pg, f"chatCur && chatCur.id === '{main_id}'")  # still the project chat in the middle
            await pg.wait_for_timeout(600)
            await pg.screenshot(path=OUT + f"thread-open-{scheme}.png")
            # the thread beside the project chat is narrow: its message box stays one row, the model at its own width
            one_row = "() => { const y = (q) => { const r = document.querySelector(q).getBoundingClientRect(); return r.y + r.height / 2; }; return Math.abs(y('#chat-plus') - y('#chat-send')) < 6 && Math.abs(y('#pick-btn') - y('#chat-send')) < 6; }"
            assert await (await (await pg.query_selector("#pj-frame")).content_frame()).evaluate(one_row), "the thread's message box wraps"
            # the project chat coordinates: a follow-up goes into the existing thread (no duplicate), and it can read the thread
            await pg.fill("#chat-text", "Tell the README thread to also check the LICENSE")
            await pg.click("#chat-send")
            await until(pg, f"chatCur && chatCur.id === '{main_id}' && chatCur.messages.some((m) => m.role === 'assistant' && (m.text || '').includes('Passing that on'))")
            assert "[to thread]" not in await pg.inner_text("#chat-msgs")
            assert await pg.locator(f"#chat-msgs .pj-thline[data-thread='{th}']").all_inner_texts() and "Sent to" in await pg.locator(f"#chat-msgs .pj-thline[data-thread='{th}']").last.inner_text()
            ths = await pg.evaluate("(p) => fetch('/api/chats?project=' + p).then(r => r.json())", pid)
            assert [c["id"] for c in ths if c.get("parent_id")] == [th], ths  # still one thread
            msgs = (await pg.evaluate("(id) => fetch('/api/chats/' + id).then(r => r.json())", th))["messages"]
            assert any(m.get("from") == "project chat" and "LICENSE" in m["text"] for m in msgs), msgs
            await pg.fill("#chat-text", "What did the README thread find?")
            await pg.click("#chat-send")
            await until(pg, "chatCur && chatCur.messages.some((m) => (m.text || '').includes('From the thread: the README is missing'))")
            assert any("Read thread" in r for m in (await pg.evaluate("chatCur.messages")) for r in (m.get("reads") or [])), "a Read thread chip"
            # the list: the threads, without the project chat, which is beside it
            await pg.click("#pj-pane-back")
            await until(pg, f"location.hash === '#/projects/{pid}'")
            rows = await pg.eval_on_selector_all("#pj-threads .pj-conv-row", "(r) => r.map((x) => x.dataset.chat)")
            assert rows == [th], rows
            await pg.screenshot(path=OUT + f"threads-list-{scheme}.png")
            # ＋ New thread: a new conversation in the pane, filed under the project chat
            await pg.click("[data-act=proj-conv-new]")
            await until(pg, f"location.hash === '#/projects/{pid}/pane/new'")
            await fr.locator("#chat-text").wait_for()
            await fr.locator("#chat-text").fill("A thread started by hand")
            await fr.locator("#chat-send").click()
            await until(pg, f"/^#\\/projects\\/{pid}\\/pane\\/chat_/.test(location.hash) && !location.hash.endsWith('/{th}')")
            new_id = (await pg.evaluate("location.hash")).rsplit("/", 1)[1]
            chats = await pg.evaluate("(p) => fetch('/api/chats?project=' + p).then(r => r.json())", pid)
            row = next(c for c in chats if c["id"] == new_id)
            assert row.get("parent_id") == main_id, row
            await in_frame(pg, f"chatCur && chatCur.id === '{new_id}'")
            # a link out of the thread (its project chat line is not shown in the frame; a task link would be) goes to the page
            await pg.evaluate(f"document.querySelector('#pj-frame').contentWindow.location.hash = '#/projects/{pid}'")
            await until(pg, f"location.hash === '#/projects/{pid}'")
            await ctx.close()
        # phone: the card opens the thread in the main view
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 390, "height": 844}, device_scale_factor=2, is_mobile=True, has_touch=True)
        pg = await ctx.new_page()
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        await login(pg)
        pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Threads phone"}]))["id"]
        await pg.goto(U + "/#/projects/" + pid)
        await pg.wait_for_selector("#chat-text")
        await pg.fill("#chat-text", "Please review the README")
        await pg.click("#chat-send")
        await until(pg, "chatCur && chatCur.messages.some((m) => (m.threads || []).length)")
        await pg.wait_for_selector("#chat-msgs .pj-thline a")
        await pg.wait_for_timeout(400)
        await pg.screenshot(path=OUT + "phone-card.png")
        await pg.click("#chat-msgs .pj-thline a")
        await until(pg, f"/^#\\/projects\\/{pid}\\/chats\\/chat_/.test(location.hash) && chatCur && chatCur.parent_id")
        await pg.wait_for_selector("#chat-msgs .pj-fwd")
        await pg.wait_for_timeout(400)
        await pg.screenshot(path=OUT + "phone-thread.png")
        assert not errors, errors
        await b.close()
        print("projthreads ok")
asyncio.run(main())
