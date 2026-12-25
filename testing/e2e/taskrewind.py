# Rewind a finished task's files (#341) from the Changes dialog of an earlier request: "Rewind files only" puts the
# files back and leaves the thread alone; "Rewind to after this request" puts them back and dims the later requests.
# Request 1 is the task, request 2 a hand edit (Your edits), request 3 a follow-up, request 4 another hand edit, so
# rewinding to request 2 always changes a file. The Go side is cmd/outpost/tasks_rewind_test.go.
# Run after `sh testing/e2e/run.sh up`; takes about two task runs on the stub.
import asyncio, json, os, re
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
from whofixed import check_fixer
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

GET = "async (p) => { const r = await fetch(p, {credentials: 'same-origin'}); return [r.status, await r.text()]; }"
POST = "async ([p, b]) => { const r = await fetch(p, {method: 'POST', credentials: 'same-origin', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(b)}); return [r.status, await r.text()]; }"

async def wait_status(pg, words, timeout=180):
    t = ""
    for _ in range(timeout * 2):
        t = await pg.inner_text("#tv-status")
        if any(w in t for w in words):
            return t
        if "Done" in words and await pg.locator("[data-act=task-agent-answer][data-answer=Yes]").count():  # the stand-in fixer asks one thing and waits for it
            await pg.locator("[data-act=task-agent-answer][data-answer=Yes]").first.click()
        await pg.wait_for_timeout(500)
    raise SystemExit(f"timed out waiting for {words}; status {t!r}")

async def run_to_done(pg):
    st = await wait_status(pg, ["Plan ready", "Has questions"])
    await pg.wait_for_timeout(800)
    if "questions" in st and await pg.locator("[data-act=task-answer]").count():
        await pg.click("[data-act=task-answer]"); await wait_status(pg, ["Plan ready"]); await pg.wait_for_timeout(800)
    await pg.locator("[data-act=task-approve]").first.click()
    await wait_status(pg, ["Done"], 240)
    await pg.wait_for_timeout(1000)

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1360, "height": 900})
        pg = await ctx.new_page()
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        # the UI's own confirm dialog: accept it as it appears
        await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text"); await pg.wait_for_timeout(1500)
        await pg.evaluate("new MutationObserver(() => { const b = document.querySelector('#modal-ask:not(.hidden) #ask-yes'); if (b) b.click(); }).observe(document, {subtree: true, childList: true, attributes: true, attributeFilter: ['class']})")

        # request 1: the task
        await pg.click("#pj-mode [data-mode=task]"); await pg.fill("#chat-text", "Build a word counter CLI.")
        await pg.click("#chat-send")
        await run_to_done(pg)
        m = re.search(r"/tasks/(task_[0-9a-z]+)", pg.url)
        assert m, pg.url
        tid = m.group(1)
        await check_fixer(pg, tid, whole_task=False)
        code, body = await pg.evaluate(GET, f"/api/tasks/{tid}")
        t = json.loads(body)
        files = [f for f in (t.get("touched") or []) if not f.endswith(".zip")]
        assert files, f"the task wrote no files: {list(t)}"
        f = files[0]
        code, orig = await pg.evaluate(GET, f"/api/tasks/{tid}/file?path={f}")
        assert code == 200, (code, orig[:200])

        async def hand_edit(content):
            code, body = await pg.evaluate(POST, [f"/api/tasks/{tid}/file", {"path": f, "content": content}])
            assert code == 200, (code, body)
            return json.loads(body)["round"]

        async def current():
            code, body = await pg.evaluate(GET, f"/api/tasks/{tid}/file?path={f}")
            assert code == 200, (code, body[:200])
            return body

        # request 2: a hand edit; request 3: a follow-up; request 4: another hand edit
        v2 = orig + "\n# hand edit two\n"
        assert await hand_edit(v2) == 2
        await pg.reload(); await pg.wait_for_selector("#tm-text"); await pg.wait_for_timeout(1000)
        await pg.evaluate("new MutationObserver(() => { const b = document.querySelector('#modal-ask:not(.hidden) #ask-yes'); if (b) b.click(); }).observe(document, {subtree: true, childList: true, attributes: true, attributeFilter: ['class']})")
        await pg.fill("#tm-text", "Also count lines.")
        await pg.click("#tm-send")
        await run_to_done(pg)
        v4 = (await current()) + "\n# hand edit four\n"
        r4 = await hand_edit(v4)
        assert r4 >= 4, r4
        await pg.reload(); await pg.wait_for_selector("#tm-text"); await pg.wait_for_timeout(1200)
        await pg.evaluate("new MutationObserver(() => { const b = document.querySelector('#modal-ask:not(.hidden) #ask-yes'); if (b) b.click(); }).observe(document, {subtree: true, childList: true, attributes: true, attributeFilter: ['class']})")
        dimmed = await pg.locator(".superseded").count()

        # files only: the file is as after request 2, the thread is unchanged
        await pg.locator('[data-act=show-changes][data-round="2"]:visible').first.click()
        await pg.wait_for_selector("#modal-changes:not(.hidden)")
        await pg.wait_for_selector("#ch-rewind-files:not(.hidden)")
        assert f in await pg.inner_text("#ch-body"), "the hand-edited file is listed"
        await pg.click("#ch-rewind-files")
        await pg.wait_for_selector("#modal-changes", state="hidden")
        assert await current() == v2, "files only: the file should be as after request 2"
        await pg.wait_for_timeout(1500)
        assert await pg.locator(".superseded").count() == dimmed, "files only must not dim the thread"

        # a later change again, then the full rewind dims the later requests
        assert await hand_edit(v2 + "# hand edit five\n") > 2
        await pg.reload(); await pg.wait_for_selector("#tm-text"); await pg.wait_for_timeout(1200)
        await pg.evaluate("new MutationObserver(() => { const b = document.querySelector('#modal-ask:not(.hidden) #ask-yes'); if (b) b.click(); }).observe(document, {subtree: true, childList: true, attributes: true, attributeFilter: ['class']})")
        await pg.locator('[data-act=show-changes][data-round="2"]:visible').first.click()
        await pg.wait_for_selector("#ch-rewind:not(.hidden)")
        await pg.click("#ch-rewind")
        await pg.wait_for_selector("#modal-changes", state="hidden")
        assert await current() == v2, "rewind: the file should be as after request 2"
        await pg.wait_for_function(f"() => document.querySelectorAll('.superseded').length > {dimmed}", timeout=15000)
        assert "Also count lines" in await pg.inner_text("#thread"), "the later request stays in the thread, dimmed"
        assert not errs, errs
        await b.close()
    print("taskrewind ok")

asyncio.run(main())
