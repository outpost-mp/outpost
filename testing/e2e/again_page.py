# What the second line-by-line read found in the page around everything else (docs/roadmap/web-read-again.md): the sidebar, the lists that are pushed, the notes on top.
import asyncio, os, sys
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"

async def until(pg, expr, ms=8000):
    for _ in range(ms // 100):
        if await pg.evaluate(expr):
            return
        await pg.wait_for_timeout(100)
    raise AssertionError("timed out: " + expr)

def late(ms):
    async def handler(r):
        got = await r.fetch()  # what the controller says now, delivered later
        await asyncio.sleep(ms / 1000)
        try: await r.fulfill(response=got)
        except Exception: pass  # the page went away
    return handler

async def rename_focus(pg):
    # A task was renamed and the chat box clicked: the focus jumped to the sidebar once the name was saved, in the middle of a word.
    await pg.evaluate("() => { tasks = [{ id: 'again1', title: 'Again one', status: 'done', updated: new Date().toISOString() }, ...tasks]; tasksSeq++; renderSideTasks(true); }")
    async def slow(r): await asyncio.sleep(0.6); await r.fulfill(json={"id": "again1", "title": "Again two"})
    await pg.route("**/api/tasks/again1/meta", slow)
    await pg.evaluate("startRename('again1')"); await pg.fill("#side-rename", "Again two")
    await pg.click("#chat-text"); await pg.keyboard.type("one ")
    await pg.wait_for_timeout(1000); await pg.keyboard.type("two")
    got = await pg.input_value("#chat-text"); assert got == "one two", f"the box holds {got!r}"
    await pg.fill("#chat-text", "")
    # With Enter the focus still goes back to the row.
    await pg.evaluate("() => { tasks = [{ id: 'again1', title: 'Again one', status: 'done', updated: new Date().toISOString() }, ...tasks.filter((t) => t.id !== 'again1')]; tasksSeq++; startRename('again1'); }")
    await pg.fill("#side-rename", "Again two"); await pg.keyboard.press("Enter")
    await until(pg, "document.activeElement.classList.contains('side-task-link')")
    await pg.unroute("**/api/tasks/again1/meta"); await pg.evaluate("() => { tasks = tasks.filter((t) => t.id !== 'again1'); renderSideTasks(true); }")

async def group_focus(pg):
    # The same after renaming a group.
    g = await pg.evaluate("post('/api/groups', { name: 'Again group' }).then((g) => g.id)")
    await until(pg, f"!!groupById('{g}')")
    await pg.evaluate("() => { const b = document.querySelector('[data-view=group]'); if (b) b.click(); }")
    try:
        async def slow(r): await asyncio.sleep(0.6); await r.continue_()
        await pg.route(f"**/api/groups/{g}", slow)
        await pg.evaluate(f"startRenameGroup('{g}')")
        await pg.fill("#group-rename", "Again renamed"); await pg.click("#chat-text"); await pg.keyboard.type("one ")
        await pg.wait_for_timeout(1000); await pg.keyboard.type("two")
        got = await pg.input_value("#chat-text"); assert got == "one two", f"the box holds {got!r}"
    finally:
        await pg.fill("#chat-text", ""); await pg.unroute(f"**/api/groups/{g}")
        await pg.evaluate(f"api('/api/groups/{g}', {{ method: 'DELETE' }})")

async def pushed_lists(pg):
    # On a slow link the answer to a page change came after newer lists had been pushed: a new project or group was gone again until something else changed.
    for path in ("projects", "tasks", "groups", "chats"): await pg.route("**/api/" + path, late(1500))
    made = []
    try:
        await pg.evaluate("() => { refresh(); refreshGroups(true); }"); await pg.wait_for_timeout(500)
        p, g = await pg.evaluate("""() => Promise.all(['projects', 'groups'].map((kind) => post('/api/' + kind + '?x', { name: 'Again pushed' }).then((r) => r.id)))""")
        made = [("projects", p), ("groups", g)]
        await until(pg, f"projects.some((x) => x.id === '{p}') && groups.some((x) => x.id === '{g}')", 3000)
        await pg.wait_for_timeout(1800)
        got = await pg.evaluate(f"[projects.some((x) => x.id === '{p}'), groups.some((x) => x.id === '{g}')]")
        assert got == [True, True], f"project and group still listed: {got}"
        # Only the chats were pushed meanwhile: the groups that were asked for are still the newest.
        got = await pg.evaluate("""async (id) => { groups = groups.filter((g) => g.id !== id); const p = refreshGroups(true); await new Promise((r) => setTimeout(r, 300));
          await applyPushed({ state, chats: sideChats }); await p; return !!groupById(id); }""", g)
        assert got, "the groups were thrown away because chats were pushed"
    finally:
        for path in ("projects", "tasks", "groups", "chats"): await pg.unroute("**/api/" + path)
        for kind, i in made: await pg.evaluate(f"api('/api/{kind}/{i}', {{ method: 'DELETE' }})")

async def dismiss_error(pg):
    # Dismiss on the notes at the top did nothing at all when the controller refused.
    await pg.route("**/api/recovered/dismiss", lambda r: r.fulfill(status=500, json={"error": "again: no room to save"}))
    await pg.evaluate("() => { state.notices = ['Again a note.']; renderRecovered(); }")
    await pg.click("#recovered-dismiss"); await until(pg, "$('toast').textContent.includes('no room to save') && !$('toast').classList.contains('hidden')")
    await pg.unroute("**/api/recovered/dismiss"); await pg.evaluate("() => { state.notices = []; renderRecovered(); }")

async def local_only(pg):
    # "Local only" beside the account was missing until Settings had been opened, and stayed after somebody else switched it off.
    try:
        await pg.evaluate("post('/api/settings', { local_only: true })"); await pg.goto("about:blank"); await pg.goto(U + "/"); await pg.wait_for_selector("#chat-text")
        await until(pg, "!!state && $('acct-sub').textContent.includes('Local only')", 4000)
    finally:
        await pg.evaluate("post('/api/settings', { local_only: false })")
    await until(pg, "!$('acct-sub').textContent.includes('Local only')")

async def reload_typed(pg):
    # The page loads again by itself after an update. Text pasted for an Artifacts folder went with it once the box was left.
    s = await pg.evaluate("post('/api/stash', { name: 'Again paste' }).then((r) => (r.stash || r).id)")
    try:
        await pg.goto(U + "/#/artifacts/" + s); await until(pg, "!!$('sh-paste-text') && page === 'stash'")
        await pg.evaluate("() => { $('sh-paste').open = true; }"); await pg.fill("#sh-paste-text", "a long text"); await pg.evaluate("() => { document.activeElement.blur(); window.notReloaded = true; bootVersion = '0.0.1'; versionWatch(); }")
        await pg.wait_for_timeout(1500)
        assert await pg.evaluate("window.notReloaded === true && $('sh-paste-text').value === 'a long text'"), "the page loaded again over the pasted text"
        await pg.evaluate("() => { $('sh-paste-text').value = ''; bootVersion = state.version; }")
    finally:
        await pg.wait_for_selector("#chat-text", state="attached"); await until(pg, "!!state"); await pg.evaluate(f"api('/api/stash/{s}', {{ method: 'DELETE' }})")
        await pg.goto(U + "/#/chat"); await until(pg, "page === 'chat'")

STEPS = [rename_focus, group_focus, pushed_lists, dismiss_error, local_only, reload_typed]

async def main():
    bad = []
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None, args=["--no-sandbox"])
        pg = await (await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 860})).new_page()
        errs = []; pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text"); await until(pg, "!!state")
        for step in STEPS:
            if sys.argv[1:] and step.__name__ not in sys.argv[1:]: continue
            try: await step(pg)
            except Exception as e: bad.append(step.__name__); print("FAIL", step.__name__ + ":", str(e)[:300])
        await b.close()
    assert not bad and not errs, (bad, errs)
    print("again_page ok")

if __name__ == "__main__":
    asyncio.run(main())
