# Project settings: five sections, one at a time; a dot on a section with something not saved; a saved token is
# never shown and can be replaced or removed; "Review a pull request" is in the project's menu. Needs the rig.
# Screenshots (light, dark, phone) go to run/projsettings/.
import asyncio, os, json
from playwright.async_api import async_playwright
from pwlaunch import launch

U = "https://127.0.0.1:18460"
E = os.environ["OUTPOST_E2E_DIR"] + "/"
S = E + "projsettings/"
CALL = "([u, b, m]) => fetch(u, {method: m || (b ? 'POST' : 'GET'), headers: {'Content-Type': 'application/json'}, body: b ? JSON.stringify(b) : undefined}).then((r) => r.json())"

async def main():
    os.makedirs(S, exist_ok=True)
    pw = open(E + "pw.txt").read().strip()
    async with async_playwright() as p:
        b = await launch(p)
        errs = []
        for scheme, vp in (("light", (1280, 800)), ("dark", (1280, 800)), ("dark", (390, 760))):
            ctx = await b.new_context(ignore_https_errors=True, color_scheme=scheme, viewport={"width": vp[0], "height": vp[1]})
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: errs.append(str(e)))
            await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]")
            await pg.wait_for_selector("#tile-nodes, #side-tasks"); await pg.wait_for_timeout(1000)
            pid = (await pg.evaluate(CALL, ["/api/projects", {"name": "Settings demo", "instructions": "Be brief."}, None]))["id"]
            sent = []

            async def fake(route):  # a repository project with a saved token, without a real clone
                if route.request.method == "POST":
                    sent.append(json.loads(route.request.post_data)); await route.fulfill(json={"ok": True}); return
                await route.continue_()
            await pg.route(f"**/api/projects/{pid}", fake)
            await pg.goto(U + "/#/projects/" + pid); await pg.wait_for_function("(p) => !!projectById(p)", arg=pid)
            await pg.evaluate("(p) => openPjSettings(p)", pid)
            await pg.wait_for_selector("#modal-pj-settings:not(.hidden) #pj-edit-instr")
            assert await pg.locator("#pj-set-body [data-sec]:not(.hidden)").count() == 1
            assert await pg.locator("#pj-set-body [data-act=project-save]").is_visible()
            await pg.wait_for_timeout(400); await pg.screenshot(path=S + f"general-{scheme}-{vp[0]}.png")
            for sec in ("repo", "models", "checks", "nodes"):
                await pg.click(f"#pj-set-body [data-psec={sec}]")
                assert await pg.locator(f"#pj-set-body [data-sec={sec}]").is_visible()
                assert await pg.locator("#pj-set-body [data-act=project-save]").is_visible()
                await pg.wait_for_timeout(400); await pg.screenshot(path=S + f"{sec}-{scheme}-{vp[0]}.png")
            assert await pg.evaluate("document.documentElement.scrollWidth <= window.innerWidth"), "the page scrolls sideways"
            await pg.click("#pj-set-body [data-psec=checks]"); await pg.fill("#pj-set-test_command", "make test")
            await pg.click("#pj-set-body [data-psec=general]")
            assert await pg.locator("#pj-set-body [data-psec=checks].chg").count() == 1
            assert "Checks" in await pg.inner_text("#pj-set-note")
            await pg.click("#pj-set-body [data-close]")

            # A repository with a saved token: never shown, Remove can be taken back, and is sent on Save.
            await pg.evaluate("""(p) => { Object.assign(projectById(p), {git_url: 'https://github.com/example/demo.git', git_branch: 'outpost', git_token_set: true}); openPjSettings(p); }""", pid)
            await pg.click("#pj-set-body [data-psec=repo]")
            assert not await pg.locator("#pj-set-token").is_visible()
            await pg.wait_for_timeout(400); await pg.screenshot(path=S + f"token-{scheme}-{vp[0]}.png")
            await pg.click("[data-secret=git_token] [data-sdo=remove]")
            assert await pg.locator("#pj-set-body [data-psec=repo].chg").count() == 1
            await pg.click("[data-secret=git_token] [data-sdo=undo]")
            assert await pg.locator("#pj-set-body [data-psec=repo].chg").count() == 0
            await pg.click("[data-secret=git_token] [data-sdo=replace]")
            assert await pg.locator("#pj-set-token").is_visible()
            await pg.click("[data-secret=git_token] [data-sdo=undo]")
            await pg.click("[data-secret=git_token] [data-sdo=remove]"); await pg.click("#pj-set-body [data-act=project-save]")
            await pg.wait_for_selector("#modal-pj-settings", state="hidden")
            assert sent[-1] == {"git_token": "-"}, sent
            assert not await pg.evaluate("(p) => projectById(p).git_token_set", pid)

            # "Review a pull request" is in the menu of a GitHub project, in its own window.
            await pg.evaluate("""(p) => { projectById(p).git_url = 'https://github.com/example/demo.git'; openProjMenu(p, 60, 60); document.querySelector('[data-pctx=review]').click(); }""", pid)
            await pg.wait_for_selector("#modal-pj-pr:not(.hidden) [data-pf=pr_url]")
            await pg.wait_for_timeout(400); await pg.screenshot(path=S + f"review-{scheme}-{vp[0]}.png")
            await pg.evaluate("() => closeModal('modal-pj-pr')")
            await pg.evaluate(CALL, [f"/api/projects/{pid}", None, "DELETE"])
            await ctx.close()
        assert not errs, errs
        await b.close()
    print("projsettings ok")
asyncio.run(main())
