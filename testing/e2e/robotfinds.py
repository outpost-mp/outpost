# What the robot (robot.py) found on 2026-12-24, one check each, so a fix that breaks again is named at once: a plain
# user cannot work the greyed-out controls with the keyboard or a label and is not offered what is refused, Claude is no
# choice for someone who may not spend money, Back closes a dialog with its page, a task's bar fits a narrow pane, a
# saved task has no "undefined" in it, there is nothing to export without a chat, the plan editor keeps what is typed, and a
# file that has only just begun to be indexed says 0%. Run after `sh testing/e2e/run.sh up`.
import asyncio, http.cookiejar, json, os, re, ssl, sys, time, urllib.request
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
NAME = "Rob" + str(int(time.time()) % 100000)


def client():
    return urllib.request.build_opener(urllib.request.HTTPSHandler(context=ssl._create_unverified_context()), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))


def call(op, path, body=None):
    with op.open(urllib.request.Request(U + path, json.dumps(body).encode() if body is not None else None, {"Content-Type": "application/json"}), timeout=30) as f:
        return json.loads(f.read() or b"null")


adm = client(); call(adm, "/api/login", {"name": "admin", "password": pw})
call(client(), "/api/invite/" + call(adm, "/api/users", {"name": NAME})["invite"].split("/")[-1], {"password": "robs password"})
proj = call(adm, "/api/projects", {"name": "Robot finds " + NAME})["id"]
call(adm, "/api/templates", {"name": "Robot saved " + NAME, "request": {"prompt": "Write a file"}})
stash = call(adm, "/api/stash", {"name": "Robot finds " + NAME})
stash = stash.get("id") or stash["stash"]["id"]
nid = call(adm, "/api/state")["nodes"][0]["id"]


async def main():
    refused, errs = [], []
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)

        async def opened(name, word, at="", width=1280):
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": width, "height": 800})
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            pg.on("response", lambda r: refused.append(f"{name}: {r.request.method} {r.url[len(U):]}") if r.status == 403 else None)
            await pg.goto(U + "/" + at)
            if await pg.locator("#login-name").is_visible(): await pg.fill("#login-name", name)
            else:
                await pg.wait_for_selector("#pw", state="visible")
                if await pg.locator("#login-name").is_visible(): await pg.fill("#login-name", name)
            await pg.fill("#pw", word); await pg.click("#login-form button[type=submit]")
            await pg.wait_for_selector("#app:not(.hidden)"); await pg.wait_for_timeout(1200)
            return pg

        async def go(pg, h, sel):
            await pg.evaluate("(h) => { location.hash = h; }", h); await pg.wait_for_selector(sel); await pg.wait_for_timeout(300)

        # ---- a plain user ----
        pg = await opened(NAME, "robs password", "#/settings")
        await go(pg, f"#/nodes/{nid}/settings", "#nset-body .nset-row")
        await pg.locator("#nset-body label.nset-sw").first.click()  # the label of a greyed-out switch
        live = await pg.evaluate("() => [...document.querySelectorAll('#nset-body :is(button, a[data-act], input, select, summary)')].filter((e) => getComputedStyle(e).pointerEvents !== 'none').map((e) => e.dataset.act || e.tagName)")
        assert not set(live) - {"SUMMARY"}, f"controls of a node's settings that a plain user can press: {sorted(set(live))}"
        sw = pg.locator("#nset-body :is(input, button, select):not([data-act^='nset-'])").first
        await sw.focus(); await pg.keyboard.press("Space"); await pg.keyboard.press("Enter"); await pg.keyboard.press("ArrowDown")
        await pg.wait_for_timeout(500)
        await go(pg, "#/nodes", "#nodes button[data-act=node-detail]")
        if not await pg.locator("#node-drawer").is_visible(): await pg.locator("#nodes button[data-act=node-detail]").first.click()
        await pg.wait_for_timeout(700)
        assert await pg.locator("#node-drawer").is_visible(), "a plain user can still open a node's details"
        await go(pg, "#/scheduled", "section[data-page=scheduled]:not(.hidden)")
        assert not await pg.locator("#sc-pause-all").is_visible(), "Pause all is an admin's"
        await go(pg, "#/settings", "#set-nav"); await pg.click("#set-nav a[data-sec=sec]"); await pg.click("#ct-tabs [data-ct=mcp]"); await pg.wait_for_timeout(300)
        assert not await pg.locator("#ct-mcp-paid, #ct-mcp-approve").locator("visible=true").count(), "what MCP may do is an admin's"
        await go(pg, "#/spending", "#sp-tiles")
        assert not await pg.locator("#sp-cap-card").is_visible(), "the monthly cap is an admin's"
        await go(pg, "#/chat", "#chat-text"); await pg.click("#pj-mode [data-mode=task]"); await pg.wait_for_timeout(400)
        await pg.click("#pick-btn"); await pg.wait_for_selector("#pick-menu [data-pick]")
        if await pg.locator("[data-pick-all]").count(): await pg.click("[data-pick-all]")
        opts = await pg.eval_on_selector_all("#pick-menu [data-pick]", "(l) => l.map((b) => b.dataset.pick)")
        assert "auto" in opts and not [o for o in opts if not o.startswith(("auto", "node:", "model:")) or o == "auto_api"], f"paid planners for someone who may not pay: {opts}"
        assert "admin can allow" in await pg.inner_text("#pick-menu"); await pg.keyboard.press("Escape")
        assert not refused, f"a plain user is offered what is refused: {refused}"
        await pg.context.close()

        # ---- the admin ----
        pg = await opened("admin", pw, "#/settings")
        assert await pg.locator("#ss-list").inner_text() is not None
        await go(pg, f"#/projects/{proj}", "#pj-name, .pj-bar"); await go(pg, "#/nodes", "#nodes")
        await pg.evaluate("() => openModal('modal-pj-arts')"); await pg.go_back(); await pg.wait_for_timeout(700)
        assert not await pg.locator(".overlay:not(.hidden)").count(), "Back closes the dialog of the page it leaves"
        await go(pg, "#/nodes", "#nodes")
        await pg.evaluate("() => { window.asked = 'open'; askConfirm('Delete this?').then((v) => { window.asked = v; }); }")
        await pg.go_back(); await pg.wait_for_timeout(700)
        assert await pg.evaluate("() => window.asked") is False, "Back answers a question with no"

        await go(pg, "#/scheduled", "#sc-list .sc-main")
        await pg.locator("#sc-list .sc-main", has_text="Robot saved " + NAME).click()
        t = await pg.locator("#sc-list .sc-detail").first.inner_text()
        assert "undefined" not in t and "Peer review" in t, t
        async def slow(r):
            await asyncio.sleep(1.5)
            try: await r.continue_()
            except Exception: pass
        await pg.route("**/api/chats?project=*", slow)
        await go(pg, f"#/projects/{proj}", "#chat-text"); await pg.fill("#chat-text", "typed before the chat was known")
        await pg.evaluate("() => { location.hash = '#/chat'; }"); await pg.wait_for_timeout(600)
        assert await pg.input_value("#chat-text") == "", "a project's text went along to another chat"
        await pg.go_back(); await pg.wait_for_timeout(2500)
        assert await pg.input_value("#chat-text") == "typed before the chat was known", "text typed while a project opens is gone after leaving it"
        await pg.fill("#chat-text", ""); await pg.unroute("**/api/chats?project=*", slow)
        await go(pg, "#/chat", "#chat-text"); await pg.evaluate("() => { chatCur = null; openModal('modal-chat-export'); }")
        await pg.click("#exp-md"); await pg.wait_for_timeout(300)
        assert "nothing to export" in await pg.locator("#toast").inner_text() and not await pg.locator("#modal-chat-export").is_visible(), "export of no chat"

        real = await pg.evaluate("(id) => api('/api/stash/' + id)", stash)
        async def fake(r):
            await r.fulfill(json={**real, "resources": [{"id": "res1", "name": "a.txt", "bytes": 10, "status": "indexing", "total": 9}]})
        await pg.route(re.compile(rf".*/api/stash/{stash}$"), fake)
        await go(pg, f"#/artifacts/{stash}", "#sh-d-docs table")
        t = await pg.locator("#sh-d-docs").inner_text()
        assert "Indexing 0%" in t, t

        await pg.set_viewport_size({"width": 1024, "height": 700})
        task = {"id": "task_wide", "title": "A task with a name that is long enough to fill the bar", "status": "done", "prompt": "x", "project_id": proj, "planner": "claude", "cost_usd": 0.12, "cap_usd": 2, "claude_calls": 4,
                "created": "2026-12-24T01:00:00Z", "messages": [], "events": [], "subtasks": [], "files": ["a.py"], "result_bytes": 100, "round": 1}
        await pg.route(re.compile(r".*/api/tasks/task_wide$"), lambda r: r.fulfill(json=task))
        await pg.route(re.compile(r".*/api/tasks/task_wide/events$"), lambda r: r.abort())
        await go(pg, f"#/projects/{proj}/tasks/task_wide", "#tv-more"); await pg.wait_for_timeout(700)
        # In a pane the bar is two rows (spending and buttons, then the title), so spend and status may be one above the other.
        m = await pg.evaluate("""() => { const r = (id) => document.getElementById(id).getBoundingClientRect(), s = r('tv-spend'), c = r('tv-status'), k = r('tv-more');
          return { on: s.left < c.right - 1 && c.left < s.right - 1 && s.top < c.bottom - 1 && c.top < s.bottom - 1, spend: s.right, more: k.left, end: k.right, status: c.right, w: innerWidth }; }""")
        assert not m["on"] and m["spend"] <= m["more"] + 1 and max(m["end"], m["status"]) <= m["w"], f"the task's bar does not fit the pane: {m}"

        plan = {"title": "A plan", "summary": "x", "language": "go", "subtasks": [{"id": "s1", "title": "One", "files": ["a.go"], "instructions": "do"}, {"id": "s2", "title": "Two", "files": ["b.go"], "instructions": "do"}]}
        task.update(status="awaiting_approval", plan=plan, result_bytes=0, files=[], messages=[{"id": "m1", "role": "assistant", "kind": "plan", "plan": plan, "at": task["created"], "pending": True}])
        await pg.evaluate("(t) => { taskDetail = t; renderTask(t); }", task); await pg.wait_for_timeout(300)
        await pg.click("[data-act=task-pe-open]"); await pg.fill("#plan-edit .pe-s-files >> nth=0", "typed.go")
        await pg.evaluate("(t) => { taskDetail = t; renderTask(t); }", {**task, "cost_usd": 0.5})
        assert await pg.input_value("#plan-edit .pe-s-files >> nth=0") == "typed.go", "news about the task empties the plan editor"
        await pg.click("#plan-edit [data-act=task-pe-down][data-i='0']")
        assert await pg.input_value("#plan-edit .pe-s-files >> nth=1") == "typed.go", "moving a subtask takes what was typed along"
        await b.close()
    assert not errs, errs
    print("robotfinds: ok")


asyncio.run(main())
