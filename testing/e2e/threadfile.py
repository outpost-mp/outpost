# Files and steps of a project's threads: a file that a thread's task wrote opens beside the thread, is searched, copied
# and quoted into the thread's message; Esc closes the file before the thread; ↑ and ↓ go to the next thread in the order
# of the list; a pinned thread stays at the top of the list until it is resolved; and what the owner writes in a thread
# shows as one light line in the project chat. On a narrow window and a phone the file covers the page.
# Shots in $OUTPOST_E2E_DIR/shots/threadfile/.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
OUT = E + "shots/threadfile/"
os.makedirs(OUT, exist_ok=True)
U = "https://127.0.0.1:18460"
POST = "(a) => fetch(a[0], {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(a[1] || {})}).then(r => r.json())"
GET = "(u) => fetch(u).then((r) => r.json())"
SCALE = 2 if os.environ.get("SHOTS") else 1

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        errors = []
        async def page(w, h, mode="dark"):
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": w, "height": h}, color_scheme=mode, device_scale_factor=SCALE)
            pg = await ctx.new_page(); pg.set_default_timeout(20000)
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
            await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
            await pg.wait_for_selector("#chat-text")
            return pg
        pg = await page(1600, 900)
        pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Thread files"}]))["id"]
        await pg.goto(U + "/#/projects/" + pid); await pg.wait_for_selector(".pj-starter")
        async def say(where, text):
            await where.locator("#chat-text").fill(text); await where.locator("#chat-send").click()
        await say(pg, "Compare the stores and review the README")
        await pg.wait_for_function("() => document.querySelectorAll('#chat-msgs .pj-thline').length === 2")
        await pg.locator("#chat-msgs .ask-opt").first.wait_for()
        await say(pg, "Build a word counter")
        # the work the project chat planned starts by itself
        async def threads():
            return {c["title"]: c for c in await pg.evaluate(GET, "/api/chats?project=" + pid)}
        for _ in range(100):
            tasks = [t for t in await pg.evaluate(GET, "/api/tasks") if t.get("project_id") == pid]
            if tasks and tasks[0]["status"] == "done": break
            await pg.wait_for_timeout(300)
        th = {k: v["id"] for k, v in (await threads()).items()}
        build = next(v for k, v in th.items() if "word counter" in k.lower())
        store, readme = th["Pick a store"], th["Review the README"]

        # the file beside the thread
        await pg.goto(U + f"/#/projects/{pid}/pane/{build}")
        fr = pg.frame_locator("#pj-frame")
        chip = fr.locator(".pj-file[data-view-path='wordcount/core.py']")
        await chip.wait_for()
        await pg.screenshot(path=OUT + "chips.png")
        await chip.click()
        view = pg.locator("#fileview.beside")
        await view.locator(".fv-code").wait_for()
        box, pane = await view.bounding_box(), await pg.locator("#pj-frame").bounding_box()
        assert abs(box["x"] + box["width"] - pane["x"]) < 12 and box["width"] > 480, (box, pane)
        assert await fr.locator("#chat-text").is_visible(), "the thread stays usable"
        await view.locator(".fv-find").fill("count")
        await pg.wait_for_function("() => /^1 of \\d/.test(document.querySelector('#fileview .fv-found').textContent)")
        await pg.keyboard.press("Enter")
        await pg.wait_for_function("() => /^2 of \\d/.test(document.querySelector('#fileview .fv-found').textContent)")
        await pg.screenshot(path=OUT + "beside.png")
        # a part of it, quoted in the thread's message
        await pg.evaluate("""() => { const c = document.querySelector('#fileview .fv-code'), ln = c.querySelectorAll('.ln'), r = document.createRange();
          r.setStartBefore(ln[0]); r.setEndBefore(ln[2]); const s = getSelection(); s.removeAllRanges(); s.addRange(r); }""")
        await view.locator(".fv-quote:has-text('Quote in thread')").click()
        await pg.wait_for_function("() => document.querySelector('#pj-frame').contentDocument.querySelector('#chat-text').value.includes('core.py`, lines 1 to 2:\\n> ')")
        await pg.screenshot(path=OUT + "quoted.png")
        # Esc in the thread closes the file first
        await fr.locator("#chat-text").focus(); await pg.keyboard.press("Escape")
        await view.wait_for(state="detached")
        assert await pg.evaluate("() => location.hash") == f"#/projects/{pid}/pane/{build}", "Esc left the thread"
        await fr.locator("#chat-text").fill("")

        # the owner's words in a thread: one line in the project chat, nothing to answer
        await say(fr, "Keep the output short, please")
        line = pg.locator("#chat-msgs .pj-heard")
        await line.wait_for()
        assert "Keep the output short, please" in await line.inner_text(), await line.inner_text()
        await pg.screenshot(path=OUT + "heard.png")

        # pinned, and the steps
        await pg.evaluate(POST, [f"/api/chats/{store}/meta", {"pinned": False}])
        await pg.evaluate(POST, [f"/api/chats/{readme}/meta", {"pinned": True}])
        await pg.goto(U + f"/#/projects/{pid}/pane/{readme}")
        await pg.click("#pj-pane-back")
        await pg.wait_for_function("() => [...document.querySelectorAll('#pj-threads .pj-sec, #pj-threads h3, #pj-threads summary')].some((x) => /Pinned/.test(x.textContent))")
        await pg.screenshot(path=OUT + "pinned.png")
        order = await pg.evaluate("() => [...document.querySelectorAll('#pj-threads .pj-conv-row')].filter((r) => r.offsetParent).map((r) => r.dataset.chat)")
        assert order[0] == readme, order
        await pg.click(f"#pj-threads .pj-conv-row[data-chat='{readme}'] .pj-row-main")
        await pg.wait_for_selector("#pj-step:not(.hidden)")
        assert await pg.locator("#pj-step [data-step='-1']").is_disabled()
        await pg.click("#pj-step [data-step='1']")
        await pg.wait_for_function(f"() => location.hash.endsWith('/pane/{order[1]}')")
        await pg.wait_for_function(f"() => pjOpenThread() === '{order[1]}'")  # the address changes before the page does
        await pg.locator("#pj-panel-close").focus(); await pg.keyboard.press("Alt+ArrowUp")
        await pg.wait_for_function(f"() => location.hash.endsWith('/pane/{readme}')")
        await pg.evaluate(POST, [f"/api/chats/{readme}/meta", {"resolved": True}])
        assert not (await threads())["Review the README"].get("pinned"), "resolving lets go of the pin"

        # in the middle, the file takes the right side; on a narrow window the page
        await pg.goto(U + f"/#/projects/{pid}/chats/{build}")
        await pg.locator("#chat-msgs .pj-file[data-view-path='wordcount/core.py']").click()
        await view.locator(".fv-code").wait_for()
        await pg.screenshot(path=OUT + "middle.png")
        assert (await view.bounding_box())["x"] > 400 and await pg.locator("#chat-text").is_visible()
        await pg.keyboard.press("Escape"); await pg.locator("#fileview").wait_for(state="detached")
        for name, w, h in (("narrow", 900, 800), ("phone", 390, 844)):
            q = await page(w, h, "light")
            await q.goto(U + f"/#/projects/{pid}/chats/{build}")
            await q.locator("#chat-msgs .pj-file[data-view-path='wordcount/core.py']").click()
            await q.locator("#fileview .fv-code").wait_for()
            assert (await q.locator("#fileview").bounding_box())["width"] == w
            await q.screenshot(path=OUT + name + ".png")
            await q.context.close()
        assert not errors, errors
        await pg.evaluate("(u) => fetch(u, {method: 'DELETE'})", "/api/projects/" + pid)
        await b.close()
        print("threadfile ok")
asyncio.run(main())
