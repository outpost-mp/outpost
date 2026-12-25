# Project menu: right-click a project card, the ⋯ buttons, keyboard (Shift+F10, F2),
# Settings (name and instructions), Pin to sidebar, the pinned row's own menu, copy link,
# delete, and a long press on the phone. Screenshots go to $OUTPOST_E2E_DIR/projmenu/.
import asyncio, os, sys
from playwright.async_api import async_playwright
from pwlaunch import BROWSER, launch, grant_clipboard, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
os.makedirs(E + "projmenu", exist_ok=True)
U = "https://127.0.0.1:18460"
SCHEME = sys.argv[1] if len(sys.argv) > 1 else "dark"
POST = "(a) => fetch(a[0], {method: a[2] || 'POST', headers: {'Content-Type': 'application/json'}, body: a[1] ? JSON.stringify(a[1]) : undefined}).then(r => r.json())"

async def login(pg):
    await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
    await pg.wait_for_selector("#chat-text")

async def proj(pg, pid):
    return next(p for p in await pg.evaluate("() => fetch('/api/projects').then(r => r.json())") if p["id"] == pid)

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1360, "height": 860}, color_scheme=SCHEME)
        await grant_clipboard(ctx, origin=U)
        pg = await ctx.new_page()
        errors = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        pg.on("console", lambda m: m.type == "error" and not console_noise(m.text) and "Failed to load resource" not in m.text and errors.append(m.text))
        # The UI's own confirm dialog (confirm.js) replaced the native one: accept it as it appears.
        await pg.add_init_script("new MutationObserver(() => { const b = document.querySelector('#modal-ask:not(.hidden) #ask-yes'); if (b) b.click(); }).observe(document, {subtree: true, childList: true, attributes: true, attributeFilter: ['class']})")
        await login(pg)
        pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Dice roller", "test_command": "pytest"}]))["id"]
        other = (await pg.evaluate(POST, ["/api/projects", {"name": "Scratch"}]))["id"]
        await pg.goto(U + "/#/projects")
        card = pg.locator(f".pj-card-wrap[data-proj='{pid}']")
        await card.wait_for()

        # right-click a card opens the menu at the pointer, first item focused
        await card.click(button="right")
        menu = pg.locator("#proj-ctx")
        await menu.wait_for(state="visible")
        items = await menu.locator("button").all_inner_texts()
        assert items[0].startswith("Pin") and any(i.startswith("Rename") for i in items) and any(i.startswith("Delete") for i in items), items
        assert await pg.evaluate("document.activeElement.dataset.pctx") == "pin"
        await pg.keyboard.press("ArrowDown")
        assert await pg.evaluate("document.activeElement.dataset.pctx") == "rename"
        await pg.screenshot(path=E + f"projmenu/{SCHEME}-card-menu.png", clip={"x": 0, "y": 0, "width": 900, "height": 520})
        await pg.keyboard.press("Escape")
        await menu.wait_for(state="hidden")

        # Settings: name, instructions and defaults in one dialog
        await card.click(button="right")
        await menu.locator("[data-pctx=settings]").click()
        await pg.wait_for_selector("#modal-pj-settings:not(.hidden)")
        assert await pg.evaluate("document.activeElement.id") == "pj-edit-instr"
        await pg.fill("#pj-edit-instr", "Use pytest. Keep Python 3.9 compatible.")
        await pg.screenshot(path=E + f"projmenu/{SCHEME}-edit.png")
        await pg.click("#modal-pj-settings [data-act=project-save]")
        await pg.wait_for_selector("#modal-pj-settings", state="hidden")
        assert (await proj(pg, pid))["instructions"] == "Use pytest. Keep Python 3.9 compatible."

        # Pin to sidebar: a pinned row appears under Projects
        await card.click(button="right")
        await menu.locator("[data-pctx=pin]").click()
        pin = pg.locator(f"#side-pins .side-pin[data-proj='{pid}']")
        await pin.wait_for()
        assert (await proj(pg, pid))["pinned"] is True
        await pg.wait_for_timeout(2500)  # a poll must keep it
        assert await pin.is_visible()

        # F2 on the focused card opens the same Settings dialog; the sidebar follows
        await card.locator(".pj-card-link").focus()
        await pg.keyboard.press("F2")
        await pg.wait_for_selector("#modal-pj-settings:not(.hidden)")
        assert await pg.evaluate("document.activeElement.id") == "pj-edit-name"
        await pg.fill("#pj-edit-name", "Dice roller CLI")
        await pg.keyboard.press("Enter")
        await pg.wait_for_selector("#modal-pj-settings", state="hidden")
        await pg.wait_for_selector(f"#side-pins .side-pin[data-proj='{pid}'] .side-pin-name:text-is('Dice roller CLI')")

        # the pinned row's ⋯ opens the same menu, with Unpin; copy link
        await pin.hover()
        await pin.locator("[data-proj-menu]").click()
        await menu.wait_for(state="visible")
        assert any(i.startswith("Unpin") for i in await menu.locator("button").all_inner_texts())
        await pg.screenshot(path=E + f"projmenu/{SCHEME}-sidebar-menu.png", clip={"x": 0, "y": 0, "width": 620, "height": 520})
        await menu.locator("[data-pctx=copy-link]").click()
        await pg.wait_for_timeout(300)
        assert (await pg.evaluate("navigator.clipboard.readText()")).endswith("#/projects/" + pid)

        # the pinned row opens the project page, marked active; ⋯ in the page header and right-click on its title
        async def slow(route):
            await asyncio.sleep(2)
            try: await route.continue_()
            except Exception: pass  # let through by unroute below
        await pg.route("**/api/state", slow)  # the mark must not wait for the controller's next answer
        await pin.locator(".side-pin-link").click()
        await pg.wait_for_selector("section[data-page=project]:not(.hidden)")
        assert "active" in (await pin.get_attribute("class"))
        await pg.wait_for_timeout(2200); await pg.unroute("**/api/state", slow)
        # With room in the header the whole project name shows (it was cut to a few letters with the row empty).
        assert await pg.evaluate("() => { const e = document.getElementById('pj-name'); return e.scrollWidth <= e.clientWidth; }"), "project name cut short"
        await pg.click("#pj-name-btn")
        await menu.wait_for(state="visible")
        here = await menu.locator("button").all_inner_texts()
        assert any(i.startswith("Files") for i in here) and "All projects" in here, here
        await pg.screenshot(path=E + f"projmenu/{SCHEME}-page-menu.png")
        await pg.keyboard.press("Escape")
        await menu.wait_for(state="hidden")
        assert await pg.evaluate("document.activeElement.id") == "pj-name-btn"
        # the letter beside an item runs it while the menu is open
        await pg.click("#pj-name-btn"); await menu.wait_for(state="visible")
        await pg.keyboard.press("r")
        await pg.wait_for_selector("#modal-pj-settings:not(.hidden)")
        assert await pg.evaluate("document.activeElement.id") == "pj-edit-name"
        await pg.keyboard.press("Escape")
        await pg.locator("#pj-name").click(button="right")
        await menu.wait_for(state="visible")
        await menu.locator("[data-pctx=settings]").click()
        await pg.wait_for_selector("#modal-pj-settings:not(.hidden)")
        await pg.keyboard.press("Escape")

        # Files no longer holds the instructions box
        await pg.click("#pj-name-btn"); await menu.locator("[data-pctx=files]").click()
        await pg.wait_for_selector("#modal-pj-files:not(.hidden)")
        assert await pg.locator("#modal-pj-files textarea").count() == 0
        await pg.keyboard.press("Escape")

        # Shift+F10 on a focused pinned row, then unpin
        await pin.locator(".side-pin-link").focus()
        await pg.keyboard.press("Shift+F10")
        await menu.wait_for(state="visible")
        await menu.locator("[data-pctx=pin]").click()
        await pin.wait_for(state="detached")
        assert (await proj(pg, pid))["pinned"] is False

        # Duplicate from the card menu: a new card "… (copy)" with the instructions
        await pg.goto(U + "/#/projects")
        await card.click(button="right")
        await menu.locator("[data-pctx=duplicate]").click()
        dupcard = pg.locator(".pj-card-wrap:has(.pj-card-name:text-is('▤ Dice roller CLI (copy)'))")
        await dupcard.wait_for()
        dup = await dupcard.get_attribute("data-proj")
        d = await proj(pg, dup)
        assert d["instructions"] == "Use pytest. Keep Python 3.9 compatible." and d["test_command"] == "pytest" and not d["pinned"], d
        await pg.evaluate(POST, [f"/api/projects/{dup}", None, "DELETE"])

        # a git project asks first: keep the repository or disconnect the copy. The rig cannot
        # clone, so the page is told this project has a repository.
        # The page's poll replaces `projects` every few seconds, so the field is set and the menu
        # item clicked in one step; set earlier, a poll in between wiped it and no dialog opened.
        dup_git = f"() => {{ const p = projects.find((q) => q.id === '{pid}'); p.git_url = 'https://example.local/dice.git'; p.git_branch = 'outpost'; document.querySelector('#proj-ctx [data-pctx=duplicate]').click(); }}"
        await card.click(button="right")
        await menu.wait_for(state="visible")
        await pg.evaluate(dup_git)
        await pg.wait_for_selector("#modal-pj-dup:not(.hidden)")
        assert "example.local/dice.git" in await pg.inner_text("#pj-dup-body")
        await pg.screenshot(path=E + f"projmenu/{SCHEME}-dup-git.png")
        await pg.click("#pj-dup-body [data-dup=cancel]")
        await pg.wait_for_selector("#modal-pj-dup", state="hidden")
        await pg.wait_for_timeout(500)
        names = lambda: pg.evaluate("() => fetch('/api/projects').then(r => r.json()).then(l => l.map(p => p.name))")
        assert "Dice roller CLI (copy)" not in await names(), "cancel made a copy"
        await card.click(button="right")
        await menu.wait_for(state="visible")
        await pg.evaluate(dup_git)
        await pg.wait_for_selector("#modal-pj-dup:not(.hidden)")
        await pg.click("#pj-dup-body [data-dup=detach]")
        for _ in range(50):  # wait_for_function took fetch's promise as truthy and went on before the copy existed
            if "Dice roller CLI (copy)" in await names():
                break
            await pg.wait_for_timeout(200)
        d = next(p for p in await pg.evaluate("() => fetch('/api/projects').then(r => r.json())") if p["name"] == "Dice roller CLI (copy)")
        dup = d["id"]
        assert d["git_url"] == "", d
        await pg.evaluate(POST, [f"/api/projects/{dup}", None, "DELETE"])

        # Delete from the menu (empty project)
        await pg.goto(U + "/#/projects")
        oc = pg.locator(f".pj-card-wrap[data-proj='{other}']")
        await oc.click(button="right")
        await menu.locator("[data-pctx=delete]").click()
        await oc.wait_for(state="detached")

        # Clear project chat… on the open project empties its chat and keeps it (it used to offer to delete it)
        sent = await pg.evaluate(POST, [f"/api/projects/{pid}/chat", {"text": "Hello there"}])
        assert not sent.get("error"), sent
        LIST = "(p) => fetch('/api/chats?project=' + p).then(r => r.json())"
        for _ in range(60):
            chat = next((c for c in await pg.evaluate(LIST, pid) if c.get("main")), None)
            if chat and not chat["busy"] and chat["messages"] >= 2: break
            await pg.wait_for_timeout(500)
        assert chat and chat["messages"] >= 2, chat
        await pg.goto(U + "/#/projects"); await pg.goto(U + "/#/projects/" + pid)
        await pg.wait_for_function("(id) => page === 'project' && chatCur && chatCur.id === id && pjMainChat() === id", arg=chat["id"])
        await pg.evaluate("(id) => { window.__cleared = pjClearConv(id); }", pid)
        await pg.evaluate("() => window.__cleared")
        left = [c for c in await pg.evaluate(LIST, pid) if c["id"] == chat["id"]]
        assert left and left[0]["messages"] == 0, left
        await pg.wait_for_function("(id) => chatCur && chatCur.id === id && !(chatCur.messages || []).length", arg=chat["id"])

        # phone: a long press on a pinned row opens the menu, and the press does not open the project
        await pg.evaluate(POST, [f"/api/projects/{pid}", {"pinned": True}])
        # a touch long press needs a CDP session, so it runs in Chromium only
        if BROWSER == "chromium":
            mctx = await b.new_context(ignore_https_errors=True, viewport={"width": 390, "height": 844}, is_mobile=True, has_touch=True, color_scheme=SCHEME)
            mp = await mctx.new_page()
            mp.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
            await login(mp)
            await mp.click("#side-open"); await mp.wait_for_timeout(600)  # the drawer slides in
            mpin = mp.locator(f"#side-pins .side-pin[data-proj='{pid}'] .side-pin-link")
            await mpin.wait_for()
            bb = await mpin.bounding_box()
            cdp = await mctx.new_cdp_session(mp)
            x, y = bb["x"] + 40, bb["y"] + bb["height"] / 2
            await cdp.send("Input.dispatchTouchEvent", {"type": "touchStart", "touchPoints": [{"x": x, "y": y}]})
            await mp.wait_for_timeout(750)
            await cdp.send("Input.dispatchTouchEvent", {"type": "touchEnd", "touchPoints": []})
            await mp.locator("#proj-ctx").wait_for(state="visible")
            await mp.wait_for_timeout(300)
            assert not mp.url.endswith("#/projects/" + pid), mp.url
            await mp.screenshot(path=E + f"projmenu/{SCHEME}-phone-longpress.png")
            await mctx.close()

        await pg.evaluate(POST, [f"/api/projects/{pid}", None, "DELETE"])
        assert not errors, errors
        print("projmenu ok", SCHEME)
        await b.close()

asyncio.run(main())
