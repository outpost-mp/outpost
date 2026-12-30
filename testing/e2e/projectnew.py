# Projects page: "New task in this project" in a card's menu opens the new-task page with that project picked.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1360, "height": 860})
        pg = await ctx.new_page()
        errors = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text")
        r = await pg.evaluate("() => fetch('/api/projects', {method:'POST', headers:{'Content-Type':'application/json'}, body: JSON.stringify({name: 'e2e-newtask'})}).then(r => r.json())")
        pid = r.get("id") or r.get("project", {}).get("id")
        assert pid, r
        # A slow answer to the project's chat list must not put the switch back to Ask.
        async def slow(route):
            await asyncio.sleep(0.6); await route.continue_()
        await pg.route("**/api/chats?project=*", slow)
        await pg.goto(U + "/#/projects")
        # The card's own "New task here" button went with the project page redesign; the same
        # action is now "New task in this project" in the card's menu.
        card = pg.locator(f".pj-card-wrap[data-proj='{pid}']")
        await card.wait_for()
        await card.click(button="right")
        await pg.locator("#proj-ctx [data-pctx=new-task]").click()
        await pg.wait_for_function(f"() => location.hash.startsWith('#/projects/{pid}')", timeout=3000)
        await pg.wait_for_selector("#chat-taskopts:not(.hidden)")  # Task mode, in this project's own page
        await pg.wait_for_timeout(1200)
        assert await pg.get_attribute("#pj-mode [data-mode=task]", "aria-pressed") == "true"
        assert await pg.locator("#nt-project").is_hidden()
        # The base branch goes with a repository: from the new-project dialog, and from the settings, where the answer is shown.
        sent = []
        async def fake(route):
            r = route.request
            if r.method != "POST": return await route.continue_()
            sent.append(r.post_data_json)
            if r.url.endswith("/api/projects"): return await route.fulfill(status=400, json={"error": "the repository has no branch called nope to use as the base branch"})
            await route.fulfill(json={"ok": True, "git_base": "main", "note": "New work now starts from main, and pull requests go to it."})
        await pg.route("**/api/projects", fake); await pg.route(f"**/api/projects/{pid}", fake)
        await pg.goto(U + "/#/projects")
        await pg.evaluate("() => openModal('modal-newproj')")
        await pg.click("#np-git-show")
        await pg.fill("#np-name", "Shed"); await pg.fill("#np-url", "https://example.local/a.git"); await pg.fill("#np-base", " nope ")
        await pg.click("#np-go")
        await pg.wait_for_selector("#np-err:not(.hidden)")
        assert "no branch called nope" in await pg.inner_text("#np-err") and sent[-1]["git_base"] == "nope", sent
        await pg.evaluate("() => closeModal('modal-newproj')")
        await pg.evaluate("(p) => { Object.assign(projectById(p), {git_url: 'https://example.local/a.git', git_branch: 'outpost', git_base: 'dev'}); openPjSettings(p); }", pid)
        assert await pg.input_value("#pj-set-base") == "dev"
        await pg.click("#pj-set-body [data-psec=repo]")
        await pg.fill("#pj-set-base", "")
        await pg.click("#pj-set-body [data-act=project-save]")
        await pg.wait_for_selector("text=New work now starts from main")
        assert sent[-1] == {"git_base": ""}, sent[-1]
        await pg.unroute("**/api/projects"); await pg.unroute(f"**/api/projects/{pid}")
        await pg.evaluate(f"() => fetch('/api/projects/{pid}', {{method:'DELETE'}})")
        assert not errors, errors
        print("projectnew ok")
        await b.close()

asyncio.run(main())
