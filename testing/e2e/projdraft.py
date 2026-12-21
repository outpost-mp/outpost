# "Draft from the files" in a project's settings: a project with no files says so; with a README and go.mod the
# planner (the stub) reads them and the draft lands in the Instructions box, added under any rules already there,
# and nothing is saved until Save. Shots are not taken (a small dialog, no layout change).
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
POST = "(a) => fetch(a[0], {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(a[1] || {})}).then(r => r.json())"
GET = "(u) => fetch(u).then(r => r.json())"

async def until(pg, expr, timeout=15000):
    for _ in range(timeout // 100):
        if await pg.evaluate(f"() => !!({expr})"):
            return
        await pg.wait_for_timeout(100)
    raise AssertionError("timed out: " + expr)

async def open_settings(pg, pid):
    await pg.goto(U + "/#/projects"); await pg.wait_for_selector(f".pj-card-wrap[data-proj='{pid}']")
    await pg.locator(f".pj-card-wrap[data-proj='{pid}']").click(button="right")
    await pg.locator("[data-pctx=settings]").wait_for()
    await pg.evaluate("() => document.querySelector('[data-pctx=settings]').click()")
    await pg.wait_for_selector("#modal-pj-settings:not(.hidden) #pj-edit-draft")

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        errors = []
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1400, "height": 900})
        pg = await ctx.new_page()
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#tile-nodes, #side-tasks"); await pg.wait_for_timeout(1200)
        pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Draft demo"}]))["id"]

        # no files yet: the button says so and the box stays empty
        await open_settings(pg, pid)
        await pg.click("#pj-edit-draft")
        await until(pg, "document.getElementById('pj-edit-draft-note').textContent.includes('no files yet')")
        assert await pg.input_value("#pj-edit-instr") == ""
        assert await pg.locator("#pj-edit-draft").is_enabled(), "the button must come back after an error"
        await pg.click("#modal-pj-settings [data-close]")

        # with files: the draft is added under what is already typed, then Save stores it
        for path, text in [("README.md", "# Demo\nA small demo.\n"), ("go.mod", "module demo\n\ngo 1.22\n"), ("main.go", "package main\n")]:
            r = await pg.evaluate(POST, [f"/api/projects/{pid}/file", {"path": path, "content": text}])
            assert not r.get("error"), r
        await open_settings(pg, pid)
        await pg.fill("#pj-edit-instr", "Keep it short.")
        await pg.click("#pj-edit-draft")
        await until(pg, "document.getElementById('pj-edit-draft-note').textContent.startsWith('Draft added')")
        v = await pg.input_value("#pj-edit-instr")
        assert v.startswith("Keep it short.\n\n") and "README.md" in v and "go.mod" in v and "go test" in v, v
        assert await pg.locator("#pj-edit-draft").is_enabled()
        # nothing is saved until Save
        got = await pg.evaluate(GET, "/api/projects")
        assert "go test" not in (next(q for q in got if q["id"] == pid).get("instructions") or ""), "saved before Save"
        await pg.click("#pj-set-body [data-act=project-save]")
        await pg.wait_for_selector("#modal-pj-settings", state="hidden")
        await until(pg, f"(projectById('{pid}') || {{}}).instructions && projectById('{pid}').instructions.includes('go test')")
        got = await pg.evaluate(GET, "/api/projects")
        assert "go test" in next(q for q in got if q["id"] == pid)["instructions"]
        assert not errors, errors
        await b.close()
        print("projdraft ok")
asyncio.run(main())
