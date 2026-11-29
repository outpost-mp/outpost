# Inbox project, the ＋ New menu, the #/tasks/<id> redirect, the New task form's Project field, the task page built like
# Chat (bubble, cards, docked composer, ⋯ menu) and "Start a project from these files". Shots in $OUTPOST_E2E_DIR/shots/inbox/.
import asyncio, os
from playwright.async_api import async_playwright
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
OUT = E + "shots/inbox/"
os.makedirs(OUT, exist_ok=True)
U = "https://127.0.0.1:18460"
POST = "(a) => fetch(a[0], {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(a[1] || {})}).then(r => r.json())"
GET = "(u) => fetch(u).then(r => r.json())"

async def until(pg, expr, timeout=20000):
    for _ in range(timeout // 100):
        if await pg.evaluate(f"() => !!({expr})"):
            return
        await pg.wait_for_timeout(100)
    raise AssertionError("timed out: " + expr)

async def main():
    async with async_playwright() as p:
        b = await p.chromium.launch(executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1500, "height": 900})
        pg = await ctx.new_page()
        errors = []
        pg.on("pageerror", lambda e: errors.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#nt-prompt")

        # the API lists the Inbox first and refuses to change it
        tid = (await pg.evaluate(POST, ["/api/tasks", {"prompt": "Write a hello script in Python"}]))["id"]
        lst = await pg.evaluate(GET, "/api/projects")
        assert lst[0]["id"] == "inbox" and lst[0]["name"] == "Inbox" and lst[0]["virtual"], lst
        assert lst[0]["tasks"] >= 1
        for method, path in (("POST", "/api/projects/inbox"), ("DELETE", "/api/projects/inbox"), ("POST", "/api/projects/inbox/duplicate")):
            code = await pg.evaluate("([m, u]) => fetch(u, {method: m, headers: {'Content-Type': 'application/json'}, body: m === 'POST' ? '{\"name\":\"x\"}' : undefined}).then(r => r.status)", [method, path])
            assert code == 400, (method, path, code)

        # the Inbox page lists the unfiled task; no conversation; a composer that starts tasks
        await pg.goto(U + "/#/projects/inbox")
        await pg.wait_for_selector("#pj-inbox:not(.hidden)")
        await until(pg, f"document.querySelector('#pj-threads .pj-row a[href=\"#/tasks/{tid}\"]')")
        assert await pg.locator("#pj-conv.hidden").count() == 1, "no conversation in the Inbox"
        assert await pg.locator("#side-pins .side-pin >> text=Inbox").count() == 1, "Inbox first in the sidebar"
        assert not await pg.locator("#pj-files-btn").is_visible() and not await pg.locator("#pj-ctx-btn").is_visible()
        await pg.screenshot(path=OUT + "inbox.png")

        # the ＋ New menu replaces the New task button
        assert await pg.locator(".new-task").count() == 1
        await pg.click("#new-btn")
        items = await pg.locator("#new-menu button").all_inner_texts()
        for want in ("New chat", "New task", "New project"):
            assert any(want in i for i in items), (want, items)
        await pg.screenshot(path=OUT + "new-menu.png")
        await pg.click("#new-menu [data-new=project]")
        await pg.wait_for_selector("#modal-newproj:not(.hidden)")
        await pg.fill("#np-name", "Seeded from the inbox")
        await pg.keyboard.press("Escape")
        await pg.evaluate("document.querySelectorAll('.overlay').forEach(o => o.classList.add('hidden'))")
        await pg.click("#new-btn"); await pg.click("#new-menu [data-new=task]")
        await pg.wait_for_selector("#nt-prompt")
        assert await pg.locator("#nt-project").input_value() == "", "New task from nowhere files into the Inbox"
        assert "Inbox" in await pg.locator("#nt-project option:checked").inner_text()

        # a New task opened from a project page defaults to that project, and posts it
        pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Field check"}]))["id"]
        await pg.goto(U + "/#/projects/" + pid); await pg.wait_for_selector("#pj-name"); await pg.wait_for_timeout(800)
        await pg.click("#new-btn"); await pg.click("#new-menu [data-new=task]")
        await pg.wait_for_selector("#nt-prompt"); await pg.wait_for_timeout(500)
        assert await pg.locator("#nt-project").input_value() == pid
        await pg.fill("#nt-prompt", "Write a tiny script that prints its arguments")
        await pg.click("#nt-go")
        await until(pg, "location.hash.startsWith('#/projects/" + pid + "/tasks/')")
        t2 = pg.url.rsplit("/", 1)[1]
        assert (await pg.evaluate(GET, "/api/tasks/" + t2)).get("project_id") == pid

        # #/tasks/<id> goes to the project page, the Inbox for an unfiled task; /full keeps the task's own page
        await pg.goto(U + "/#/tasks/" + tid)
        await until(pg, f"location.hash === '#/projects/inbox/tasks/{tid}'")
        await pg.goto(U + f"/#/tasks/{tid}/full"); await pg.wait_for_timeout(800)
        assert (await pg.evaluate("location.hash")) == f"#/tasks/{tid}/full"
        await pg.wait_for_selector("section.page-task:not(.hidden):not(.in-pane)")

        # the task page looks like Chat: bubble on the right, cards on the left, composer docked at the bottom
        for _ in range(240):
            if (await pg.evaluate(GET, "/api/tasks/" + tid))["status"] in ("awaiting_approval", "awaiting_answers", "done"): break
            await pg.wait_for_timeout(250)
        await pg.wait_for_selector("#thread .from-user .bubble")
        await pg.wait_for_selector("#thread .card-msg")
        bub = await pg.locator("#thread .from-user .bubble").first.bounding_box()
        card = await pg.locator("#thread .card-msg").first.bounding_box()
        comp = await pg.locator(".page-task .chat-compose").bounding_box()
        assert bub["x"] + bub["width"] > card["x"] + card["width"] - 40, "bubble sits on the right edge of the column"
        assert comp["y"] + comp["height"] > 850, "composer is docked at the bottom"
        assert abs(comp["width"] - card["width"]) < 4, "composer and cards share the column"
        await pg.screenshot(path=OUT + "task-page.png")
        if await pg.locator("[data-act=task-approve]").count():
            await pg.click("[data-act=task-approve]")
        for _ in range(480):
            if (await pg.evaluate(GET, "/api/tasks/" + tid))["status"] == "done": break
            await pg.wait_for_timeout(250)
        await until(pg, "taskDetail && taskDetail.status === 'done' && document.querySelector('#tv-files-btn') && !document.querySelector('#tv-files-btn').classList.contains('hidden')")

        # Files opens as a pane on the right
        await pg.click("#tv-files-btn")
        await pg.wait_for_selector("#modal-files.drawer:not(.hidden) #tv-files .fb-row, #modal-files.drawer:not(.hidden) #tv-files a")
        box = await pg.locator("#modal-files .modal").bounding_box()
        assert box["x"] + box["width"] > 1490 and box["height"] > 880, box
        await pg.evaluate("document.querySelectorAll('.overlay').forEach(o => o.classList.add('hidden'))")

        # the ⋯ menu keeps every action, and "Start a project from these files" makes a project and leaves the task
        await pg.click("#tv-more")
        menu = await pg.locator("#task-ctx button").all_inner_texts()
        for want in ("Files", "Activity", "Download .zip", "Start a project", "Copy link", "Duplicate", "Delete"):
            assert any(want in m for m in menu), (want, menu)
        before = len((await pg.evaluate(GET, "/api/projects")))
        await pg.click("#task-ctx [data-ctx=start-project]")
        await pg.wait_for_selector("#modal-ask:not(.hidden)")
        await pg.click("#ask-yes")
        await until(pg, "/^#\\/projects\\/proj_/.test(location.hash)")
        assert len(await pg.evaluate(GET, "/api/projects")) == before + 1
        assert not (await pg.evaluate("(u) => fetch(u).then(r => r.json())", "/api/tasks/" + tid) or {}).get("project_id"), "the task stays in the Inbox"
        pj = (await pg.evaluate(GET, "/api/projects"))[1:]
        assert any(x["files"] >= 1 for x in pj if x["id"] in pg.url), pj

        print("page errors:", errors or "none")
        await b.close()
        assert not errors, errors
asyncio.run(main())
