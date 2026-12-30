# Review a pull request, from a GitHub project's menu: draft, edit, confirm, post. The project's git address and the two API calls
# are patched in the browser (a real GitHub clone is not possible on the rig); the controller's own handlers are covered by pr_review_test.go.
import asyncio, json, os
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/prreview/"
os.makedirs(S, exist_ok=True)
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs, posted = [], []
        for scheme, vp in [("light", (1360, 900)), ("dark", (1360, 900)), ("light", (390, 800))]:
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": vp[0], "height": vp[1]}, color_scheme=scheme)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            await pg.add_init_script("new MutationObserver(() => { const b = document.querySelector('#modal-ask:not(.hidden) #ask-yes'); if (b) b.click(); }).observe(document, {subtree: true, childList: true, attributes: true, attributeFilter: ['class']})")
            await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]")
            await pg.wait_for_selector("#tile-nodes, #side-tasks"); await pg.wait_for_timeout(1200)
            pid = await pg.evaluate("() => fetch('/api/projects', {method:'POST', headers:{'Content-Type':'application/json'}, body: JSON.stringify({name:'Review demo'})}).then(r => r.json()).then(r => r.id)")

            async def projects(route):
                r = await route.fetch(); data = await r.json()
                for q in data:
                    if q["id"] == pid: q["git_url"], q["git_branch"] = "https://github.com/example/demo.git", "outpost"
                await route.fulfill(response=r, json=data)
            async def review(route):
                await route.fulfill(json={"draft": "**Summary**\nAdds a parser.\n\n**Concerns**\n- `parse.go`: the error from `Atoi` is ignored.\n\n**Suggestions**\n- Add a test for empty input.", "title": "Add a parser", "files": 3, "cut": False})
            async def post(route):
                posted.append(json.loads(route.request.post_data)); await route.fulfill(json={"url": "https://github.com/example/demo/pull/5#c1"})
            await pg.route("**/api/projects", projects)
            await pg.route(f"**/api/projects/{pid}/pr-review", review)
            await pg.route(f"**/api/projects/{pid}/pr-review/post", post)
            await pg.goto(U + "/#/projects"); await pg.wait_for_selector(f".pj-card-wrap[data-proj='{pid}']")
            await pg.locator(f".pj-card-wrap[data-proj='{pid}']").click(button="right")
            # The state stream also sends the project list (without the faked git_url) and can land between the
            # list fetch and the click, which left the dialog without its pull request box on some nightly runs.
            # So the fields are set, the menu opened and its item clicked in one step in the page.
            await pg.locator("[data-pctx=settings]").wait_for()
            await pg.evaluate("""(pid) => { const p = projectById(pid); p.git_url = 'https://github.com/example/demo.git'; p.git_branch = 'outpost';
              closeProjMenu(false); openProjMenu(pid, 100, 100); document.querySelector('[data-pctx=review]').click(); }""", pid)
            await pg.wait_for_selector("#modal-pj-pr:not(.hidden)")
            box = pg.locator("#modal-pj-pr [data-pf=pr_url]")
            await box.scroll_into_view_if_needed()
            assert await pg.locator("#modal-pj-pr [data-prbox]").is_hidden(), "no draft yet"
            await box.fill("https://github.com/example/demo/pull/5")
            await pg.click("[data-act=pr-review-draft]")
            await pg.wait_for_selector("#modal-pj-pr [data-prbox]:not(.hidden)")
            assert "ignored" in await pg.input_value("#modal-pj-pr [data-pf=pr_text]")
            await pg.fill("#modal-pj-pr [data-pf=pr_text]", "Edited draft. LGTM with one note.")
            await pg.locator("[data-act=pr-review-post]").scroll_into_view_if_needed()
            await pg.screenshot(path=S + f"draft-{scheme}-{vp[0]}.png")
            n = len(posted)
            await pg.click("[data-act=pr-review-post]"); await pg.wait_for_timeout(700)
            assert len(posted) == n + 1 and posted[-1]["body"] == "Edited draft. LGTM with one note." and posted[-1]["url"].endswith("/pull/5"), posted
            await ctx.close()
        assert not errs, errs
        await b.close()
    print("prreview ok")
asyncio.run(main())
