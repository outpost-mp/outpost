# Everyday jobs, start to end: find an old chat (dates, whole titles, Enter), edit a plan (Starts after by name), look at
# a finished task (Show changes, a file open at once), read why a task failed (one Try again, the reason named), update a
# node from its details, load a model over ones in use (asked first), and systems by their usual names.
# Lists and states the rig cannot make are put into the page's own copy, or into the answer on its way.
import asyncio, os, re
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        pg = await b.new_page(ignore_https_errors=True, viewport={"width": 1440, "height": 900})
        errs = []; pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text"); await pg.wait_for_timeout(1000)

        # find an old chat
        await pg.fill("#sf-q", "zebra crossing")
        await pg.wait_for_timeout(900)
        await pg.evaluate("""() => { const at = (d) => new Date(Date.now() - d * 864e5).toISOString();
          sideChats = [['a', 'Zebra crossing timing for the school road', 1], ['b', 'Zebra crossing timing for the high street', 40]]
            .map(([id, title, d]) => ({ id: 'chat_ev_' + id, title, created: at(d), updated: at(d), messages: 2 })); renderSideTasks(true); }""")
        rows = pg.locator("#side-tasks .side-chat")
        assert await rows.count() == 2 and await rows.locator(".side-when").count() == 2, "every result of a search has its date"
        assert "for the school road" in await rows.first.locator(".side-task-link").get_attribute("title"), "the tooltip has the whole title"
        assert await rows.first.locator(".side-task-title").evaluate("e => e.scrollHeight <= e.clientHeight + 1"), "a result's title is not cut off"
        await pg.evaluate("document.querySelector('#side-tasks').addEventListener('click', (e) => { e.preventDefault(); window.opened = e.target.closest('a').getAttribute('href'); }, { once: true, capture: true })")
        await pg.press("#sf-q", "Enter")
        assert await pg.evaluate("window.opened") == "#/chat/chat_ev_a", "Enter opens the first result"
        await pg.press("#sf-q", "Escape")

        # a task: the plan editor by names, the result
        await pg.click("#pj-mode [data-mode=task]"); await pg.fill("#chat-text", "Build a word counter CLI."); await pg.click("#chat-send")
        await pg.click("[data-act=task-pe-open]", timeout=60000)
        deps = pg.locator("#plan-edit .pe-sub").nth(1).locator(".pe-dep")
        first = await pg.input_value("#plan-edit .pe-s-title >> nth=0")
        assert first in await deps.first.inner_text(), "Starts after names the other subtasks"
        assert await pg.evaluate("document.activeElement.classList.contains('pe-title')"), "the editor opens at its top"
        was = await deps.first.locator("input").is_checked()
        await deps.first.locator("input").set_checked(not was)
        got = await pg.evaluate("planFromEditor().subtasks.map((s) => [s.id, s.depends_on || []])")
        assert (got[0][0] in got[1][1]) is not was, got
        await pg.click("[data-act=task-pe-cancel]"); await pg.click("[data-act=task-approve]")
        for _ in range(240):
            if await pg.locator(".card-msg.result").count(): break
            yes = pg.locator("[data-act=task-agent-answer][data-answer=Yes]")
            if await yes.count(): await yes.first.click()
            await pg.wait_for_timeout(500)
        await pg.locator(".card-msg.result .card-actions > [data-act=show-changes]").wait_for(timeout=10000)
        assert await pg.locator(".card-actions .primary:visible, .card-actions .btn.primary:visible").count() == 1, "one main button on a finished task"
        await pg.evaluate("openTaskFiles(taskDetail)")
        await pg.wait_for_function("document.getElementById('fb-title').textContent === 'README.md'")
        await pg.keyboard.press("Escape")

        # the same task as if it had failed twice
        tid = await pg.evaluate("curTask()")
        async def failed(route):
            r = await route.fetch(); t = await r.json()
            t["status"] = "failed"
            t["messages"] = [m for m in t["messages"] if m["kind"] != "result"] + [
                {"id": f"ev{i}", "role": "planner", "kind": "error", "round": t.get("round") or 1, "text": "1 subtask could not be completed"} for i in (1, 2)]
            t["subtasks"][0].update(status="failed", node_name="vm", error="the model server stopped: out of memory")
            for s in t["subtasks"][1:]: s["status"] = "pending"
            await route.fulfill(response=r, json=t)
        await pg.route(re.compile(rf"/api/tasks/{tid}(\?.*)?$"), failed)
        await pg.reload(); await pg.locator("[data-act=task-resume]").first.wait_for()
        assert await pg.locator("[data-act=task-resume]").count() == 1, "only the newest failure has Try again"
        assert await pg.locator("[data-act=task-rerun][data-mode=failed]").count() == 0, "no second button for the same thing"
        text = await pg.locator(".card-msg.bad").last.inner_text()
        assert first in text and "out of memory" in text and "not started" in text, text
        assert first in await pg.locator(".progress .p-pending .p-who").first.inner_text(), "a subtask waits for another by its title"
        await pg.unroute(re.compile(rf"/api/tasks/{tid}(\?.*)?$"))

        # nodes: usual names, the update button in the details, a question before models in use are replaced
        await pg.goto(U + "/#/nodes"); await pg.wait_for_selector("#nodes .nv-row"); await pg.wait_for_timeout(500)
        names = await pg.evaluate("[sysName('darwin', 'arm64'), sysName('linux-amd64'), sysName('linux', 'arm64'), sysName('windows-amd64'), sysName('darwin', '', true)]")
        assert names == ["Mac (Apple Silicon)", "Linux", "Linux (ARM)", "Windows", "macOS"], names
        await pg.route("**/api/nodes/*/update*", lambda r: r.fulfill(json={"ok": True}))
        await pg.evaluate("""() => { const n = state.nodes[0]; n.update_to = '9.9.9'; n.update = null; n.running_jobs = 0; state.rollout = null; state.update_everything = null; nodeDrawer = n.id; renderNodes(); }""")
        assert await pg.locator("#node-drawer button.upd-chip[data-act=node-update]").count() == 1, "the update chip in the details is a button"
        # the model comes first in the details, a failure right under it, and the charts are one line until opened
        await pg.evaluate("() => { const n = state.nodes[0]; state.ops = { ...state.ops, [n.id]: { op: 'model.load', state: 'failed', target: 'big', updated: new Date().toISOString(), last_failure: { op: 'model.load', at: new Date().toISOString(), count: 1, error: 'out of graphics memory' } } }; renderNodes(); }")
        y = await pg.evaluate("['.model-box > .row', '.model-box > .note.bad', '.metric', '.hist-fold'].map((s) => { const e = document.querySelector('#node-drawer ' + s); return e ? e.getBoundingClientRect().top : -1; })")
        assert -1 not in y and y == sorted(y), f"model, failure, meters, charts: {y}"
        assert not await pg.locator("#node-drawer .hist-box").is_visible(), "the charts start folded"
        await pg.click("#node-drawer .hist-fold > summary"); await pg.evaluate("renderNodes()")
        assert await pg.locator("#node-drawer .hist-box").is_visible() and await pg.evaluate("localStorage.getItem('outpost.nodeCharts')") == "1", "opened charts stay open"
        await pg.click("#node-drawer .hist-fold > summary")
        calls = []
        await pg.route("**/api/nodes/*/load", lambda r: (calls.append(r.request.url), r.fulfill(json={"ok": True}))[1])
        await pg.evaluate("""() => { const n = state.nodes[0]; n.heartbeat = { ...n.heartbeat, loaded_model: 'in-use' };
          models.fits = { ...models.fits, 'new-one': [{ node_id: n.id, name: nodeName(n), fit: 'vram', can_load: true }] };
          const b = document.createElement('button'); b.dataset.act = 'model-load-fit'; b.dataset.name = 'new-one'; b.id = 'ev-load'; b.textContent = 'x'; document.querySelector('[data-page=nodes]').append(b); b.click(); }""")
        dlg = pg.locator(".overlay:not(.hidden)").last
        await dlg.wait_for(); assert "in-use" in await dlg.inner_text(), "the model that would be replaced is named"
        await pg.keyboard.press("Escape"); await pg.wait_for_timeout(300)
        assert not calls, "nothing is loaded without a yes"
        assert not errs, errs
        await b.close()
    print("everyday ok")
asyncio.run(main())
