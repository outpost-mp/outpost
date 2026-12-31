# The model picker of the message box: a paid model for just the plan (the task goes on with a node once approved), "Plan
# again with…" on the plan card, Claude for one message in a project's chat, keyboard, and the sheet on a phone.
# Shots: run/shots/plannerpick/.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise, pick_mode
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
S = E + "shots/plannerpick/"; os.makedirs(S, exist_ok=True)
POST = "([p, b]) => fetch(p, {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(b)}).then(r => r.json())"

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        errs = []
        async def opened(scheme, w, h):
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": w, "height": h}, device_scale_factor=2, color_scheme=scheme)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
            await pg.wait_for_function("() => !!state && !!me")
            return pg
        async def task_mode(pg):
            await pg.goto(U + "/#/chat"); await pg.wait_for_function("() => page === 'chat' && !chatProject")
            await pick_mode(pg, "task"); await pg.wait_for_selector("#pick-btn", state="visible")
        label = lambda pg: pg.evaluate("() => document.getElementById('pick-btn').getAttribute('aria-label')")
        async def pick_paid(pg, key="claude:claude-sonnet-5-6"):
            await pg.click("#pick-btn"); await pg.wait_for_selector("#pick-menu [data-pick]")
            if not await pg.locator(f'[data-pick="{key}"]').count(): await pg.click("[data-pick-all]")
            await pg.click(f'[data-pick="{key}"]'); await pg.wait_for_selector(".pick-foot")
        task = lambda pg, i: pg.evaluate("(i) => fetch('/api/tasks/' + i).then((r) => r.json())", i)

        pg = await opened("light", 1360, 900)
        ready = "() => (state.nodes || []).some((n) => n.online && n.heartbeat && n.heartbeat.loaded_model)"
        await pg.wait_for_function(ready, timeout=30000)
        await task_mode(pg)
        # keyboard: arrows move, Esc closes and gives the focus back; pressing elsewhere closes; a local model closes at once
        await pg.focus("#pick-btn"); await pg.keyboard.press("Enter"); await pg.wait_for_selector("#pick-menu", state="visible")
        await pg.keyboard.press("Home"); await pg.keyboard.press("ArrowDown")
        assert await pg.evaluate("() => !!document.activeElement.closest('#pick-menu')")
        await pg.keyboard.press("Escape"); await pg.wait_for_selector("#pick-menu", state="hidden")
        assert await pg.evaluate("() => document.activeElement.id") == "pick-btn", "Esc gives the focus back"
        await pg.click("#pick-btn"); await pg.mouse.click(700, 5); await pg.wait_for_selector("#pick-menu", state="hidden")
        await pg.click("#pick-btn"); await pg.click('#pick-menu [data-pick="auto"]'); await pg.wait_for_selector("#pick-menu", state="hidden")
        assert await label(pg) == "Who plans: Auto", await label(pg)
        assert "cap" not in await pg.inner_text("#nt-optline"), "no cap when nothing is paid"

        assert not await pg.locator(".chat-pick").count() and await pg.locator(".starter").count(), "Task mode offers examples, not who answers in Ask"
        # opened with the mouse (Safari gives a clicked button no focus): the search keeps the caret while typing, Esc closes
        await pg.click("#pick-btn"); await pg.click("[data-pick-all]")
        if await pg.locator("#pick-q").count():
            await pg.click("#pick-q"); await pg.keyboard.type("sont"); await pg.keyboard.press("ArrowLeft"); await pg.keyboard.type("ne")
            assert await pg.input_value("#pick-q") == "sonnet", await pg.input_value("#pick-q")
            await pg.fill("#pick-q", "")
        await pg.keyboard.press("Escape"); await pg.wait_for_selector("#pick-menu", state="hidden")
        await pg.click("#pick-btn"); await pg.wait_for_selector("#pick-menu", state="visible")
        await pg.keyboard.press("Escape"); await pg.wait_for_selector("#pick-menu", state="hidden")

        # a paid model: just the plan, unless the person says the whole task
        await pick_paid(pg)
        assert "Sonnet 5.6" in await label(pg) and "plans, then local" in await label(pg), await label(pg)
        await pg.screenshot(path=S + "task-light.png")
        await pg.click('[data-pick-for="more"]'); assert "whole task" in await label(pg), await label(pg)
        await pg.click('[data-pick-for="less"]'); await pg.keyboard.press("Escape")
        await pg.fill("#chat-text", "A small word counter in Python with tests."); await pg.click("#chat-send")
        await pg.wait_for_selector(".pj-tline", timeout=30000)
        assert "whole task" not in await label(pg) and "Sonnet 5.6" not in await label(pg), "the next task starts from the default: " + await label(pg)
        tid = await pg.evaluate("() => fetch('/api/tasks').then((r) => r.json()).then((l) => (l.tasks || l)[0].id)")
        await pg.goto(U + "/#/tasks/" + tid); await pg.wait_for_selector("[data-act=task-approve]", timeout=60000)
        line = await pg.inner_text(".plan-by")
        assert "Planned by Claude Sonnet 5.6" in line and "Your nodes take over when you approve" in line, line
        assert not await pg.locator(".tl-plan >> text=Spending cap").count()
        await pg.screenshot(path=S + "plan-light.png")

        # "Plan again with…": a node makes the plan again, then Claude for the whole task
        async def again(key, more):
            await pg.click("[data-act=task-replan-with]"); await pg.wait_for_selector("[data-pick-go]")
            if not await pg.locator(f'[data-pick="{key}"]').count(): await pg.click("[data-pick-all]")
            await pg.click(f'[data-pick="{key}"]')
            if more: await pg.click('[data-pick-for="more"]')
            if more: await pg.screenshot(path=S + "again-light.png")
            seen = (await task(pg, tid))["messages"][-1]["id"]
            await pg.click("[data-pick-go]")
            for _ in range(150):
                t = await task(pg, tid)
                if t["status"] == "awaiting_approval" and t["messages"][-1]["id"] != seen: return t
                await pg.wait_for_timeout(200)
            raise AssertionError(f"no new plan: {t['status']}")
        t = await again("claude:claude-opus-5-6", True)
        assert t["planner"] == "claude" and t["claude_model"] == "claude-opus-5-6" and not t.get("after_plan"), (t["planner"], t["claude_model"], t.get("after_plan"))
        await pg.wait_for_function("() => (document.querySelector('.plan-by') || {textContent: ''}).textContent.includes('It stays on')")
        # and in the adjustments a node takes over after all
        await pg.click("[data-act=task-adjust]"); await pg.focus("#ta-after"); await pg.select_option("#ta-after", "auto")
        await pg.wait_for_timeout(1500)  # a redraw meanwhile keeps the choice
        assert await pg.input_value("#ta-after") == "auto"
        assert not await pg.locator("#ta-cap").count() and "take over" in await pg.inner_text(".plan-by"), "the card follows the choice"
        await pg.focus("#ta-after"); await pg.select_option("#ta-after", "same"); await pg.wait_for_selector("#ta-cap")
        await pg.focus("#ta-after"); await pg.select_option("#ta-after", "auto"); await pg.click("[data-act=task-adjust]")  # hidden again: the choice stays
        await pg.click("[data-act=task-approve]")
        for _ in range(100):
            t = await task(pg, tid)
            if t["planner"].startswith("node:"): break
            await pg.wait_for_timeout(200)
        assert t["planner"].startswith("node:") and "Opus 5.6" in t["planned_by"] and not t.get("after_plan"), (t["planner"], t.get("planned_by"))
        spent = t["cost_usd"]
        for _ in range(100):
            t = await task(pg, tid)
            if t["status"] in ("done", "failed"): break
            await pg.wait_for_timeout(200)
        assert t["cost_usd"] == spent, "nothing more is paid for after the plan"
        await pg.evaluate(POST, [f"/api/tasks/{tid}/cancel", {}])

        # a project's chat: Claude for one message, then the project's own choice again
        pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Picker check", "planner": "auto"}]))["id"]
        try:
            await pg.goto(U + f"/#/projects/{pid}"); await pg.wait_for_selector("#pick-btn", state="visible"); await pick_mode(pg, "ask")
            await pg.wait_for_function("() => chatProject && projectById(chatProject)")
            assert "Claude" not in await label(pg), await label(pg)
            await pick_paid(pg)
            assert "this message" in await label(pg), await label(pg)
            await pg.screenshot(path=S + "ask-light.png")
            await pg.keyboard.press("Escape"); await pg.fill("#chat-text", "How many tasks are there?"); await pg.keyboard.press("Enter")
            await pg.wait_for_function("() => chatCur && !chatCur.busy && chatCur.messages.length >= 2", timeout=30000)
            c = await pg.evaluate("() => ({ node: chatCur.node, last: chatCur.messages[chatCur.messages.length - 1] })")
            assert "Sonnet 5.6" in c["last"]["node"] and c["node"] == "planner", c
            assert "Claude" not in await label(pg), "after the message: " + await label(pg)
            # a paid model picked for a task stays in the place where it was picked
            await pick_mode(pg, "task"); await pick_paid(pg); await pg.click('[data-pick-for="more"]'); await pg.keyboard.press("Escape")
            assert "whole task" in await label(pg), await label(pg)
            await task_mode(pg); await pg.wait_for_function("() => !chatProject")
            assert "Sonnet 5.6" not in await label(pg), "picked in the project, still set in a new chat: " + await label(pg)
        finally:
            await pg.evaluate("(p) => fetch(p, {method: 'DELETE'})", f"/api/projects/{pid}")
        await pg.context.close()

        for scheme, w, h in (("dark", 1360, 900), ("light", 390, 844)):
            pg = await opened(scheme, w, h); await task_mode(pg); await pick_paid(pg)
            box = await pg.locator("#pick-menu").bounding_box()
            assert box["x"] >= 0 and box["y"] >= 0 and box["x"] + box["width"] <= w and box["y"] + box["height"] <= h + 1, box
            await pg.screenshot(path=S + ("phone" if w < 400 else "task-dark") + ".png")
            await pg.click("[data-pick-all]") if await pg.locator("[data-pick-all]").count() else None
            box = await pg.locator("#pick-menu").bounding_box()
            assert box["y"] >= 0 and box["y"] + box["height"] <= h + 1, box
            await pg.context.close()
        assert not errs, errs
        await b.close()
    print("plannerpick OK")

asyncio.run(main())
