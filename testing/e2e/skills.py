"""Skills page: the two built-in skills, Files tab preview and code, a new skill written by hand (versions, restore,
rename, turn off), Duplicate of a built-in, the chat's ＋ menu and / list, picking a skill for one message, Delete.
Screenshots in light, dark and phone width go to $SKILLS_OUT when set. Run against the rig (sh testing/e2e/run.sh up)."""
import asyncio, os, sys
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
OUT = os.environ.get("SKILLS_OUT")
U = "https://127.0.0.1:18460"
if OUT: os.makedirs(OUT, exist_ok=True)

MD = """---
name: e2e-meeting-notes
description: Use when the person pastes a meeting transcript and wants notes.
---

# Meeting notes

1. List the decisions.
2. List who does what, by when.
"""

async def shot(pg, name):
    if OUT: await pg.screenshot(path=f"{OUT}/{name}.png")

async def login(b, scheme, w, h):
    ctx = await b.new_context(ignore_https_errors=True, viewport={"width": w, "height": h}, color_scheme=scheme)
    pg = await ctx.new_page()
    errs = []
    pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
    await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
    await pg.wait_for_selector("#chat-text", timeout=15000)
    return ctx, pg, errs

async def api(pg, method, path, body=None):
    return await pg.evaluate("""async ([m, p, b]) => { const r = await fetch(p, {method: m, credentials: 'same-origin', headers: {'Content-Type': 'application/json'}, body: b ? JSON.stringify(b) : undefined}); return [r.status, await r.text()]; }""", [method, path, body])

async def cleanup(pg):
    import json
    st, body = await api(pg, "GET", "/api/skills")
    for s in json.loads(body)["skills"]:
        if s.get("mine"): await api(pg, "DELETE", "/api/skills/" + s["id"])
        elif not s.get("enabled"): await api(pg, "POST", f"/api/skills/{s['id']}/enabled", {"on": True})

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None)
        ctx, pg, errs = await login(b, "light", 1360, 850)
        await cleanup(pg)
        await pg.goto(U + "/#/skills"); await pg.wait_for_selector("#sk-root .sk-item")
        lst = await pg.inner_text("#sk-root .sk-list")
        assert "image-generation" in lst and "3d-modeling" in lst and "built in" in lst.lower(), lst
        await pg.click("#sk-root .sk-item:has-text('image-generation')")
        await pg.wait_for_selector("#sk-root .sk-head h2:has-text('image-generation')")
        det = await pg.inner_text("#sk-root .sk-detail")
        assert "make_image" in det and "Try in chat" in det, det
        await shot(pg, "overview-light")
        await pg.click("[data-sk-tab=files]"); await pg.wait_for_selector("#sk-root .sk-md")
        assert await pg.locator("#sk-root [data-sk-act=edit]").count() == 0, "a built-in skill has no Edit"
        await shot(pg, "files-light")
        await pg.click("[data-sk-view=code]"); await pg.wait_for_selector("#sk-root pre.sk-code")
        assert "name: image-generation" in await pg.inner_text("#sk-root pre.sk-code")

        # Write a new skill by hand, then a second version, then restore the first.
        await pg.click(".sk-new > summary"); await pg.click("[data-sk-new=write]")
        await pg.wait_for_selector("#sk-text")
        await shot(pg, "new-light")
        await pg.fill("#sk-text", MD)
        await pg.click("[data-sk-act=save]")
        await pg.wait_for_selector("#sk-root .sk-head h2:has-text('e2e-meeting-notes')")
        assert "yours" in (await pg.inner_text("#sk-root .sk-list")).lower()
        await pg.click("[data-sk-tab=files]"); await pg.click("[data-sk-act=edit]")
        await pg.click("[data-sk-act=addfile]")
        await pg.wait_for_selector("#ask-input:visible"); await pg.fill("#ask-input", "templates/notes.md"); await pg.click("#ask-yes")
        await pg.wait_for_selector("#sk-text"); await pg.fill("#sk-text", "# Notes\n\n## Decisions\n")
        await pg.click("[data-sk-act=save]")
        await pg.wait_for_selector("#sk-ver")
        assert "v2 · current" in await pg.text_content("#sk-ver")  # Firefox gives no inner text for a select
        await shot(pg, "versions-light")
        await pg.select_option("#sk-ver", "1"); await pg.wait_for_selector("[data-sk-act=restore]")
        assert await pg.locator("[data-sk-file='templates/notes.md']").count() == 0
        await pg.click("[data-sk-act=restore]")
        await pg.wait_for_function("() => document.querySelector('#sk-ver') && document.querySelector('#sk-ver').textContent.includes('v3 · current')")

        # Duplicate a built-in; turn one off; the chat's ＋ menu and / list follow.
        await pg.click("#sk-root .sk-item:has-text('3d-modeling')")
        await pg.wait_for_selector("#sk-root .sk-head h2:has-text('3d-modeling')")
        await pg.click("#sk-root .sk-head details.menu > summary"); await pg.click("[data-sk-act=dup]")
        await pg.wait_for_selector("#sk-root .sk-head h2:has-text('3d-modeling-copy')")
        await pg.click("#sk-root .sk-head [data-sk-act=toggle]")
        await pg.wait_for_selector("#sk-root .sk-item.on .sk-off")
        await pg.goto(U + "/#/chat"); await pg.wait_for_selector("#chat-text")
        await pg.click("#chat-plus"); await pg.wait_for_selector("#chat-plus-menu:not(.hidden) [data-sk-menu=manage]")
        menu = await pg.inner_text("#chat-plus-menu")
        assert "e2e-meeting-notes" in menu and "3d-modeling-copy" not in menu, menu
        await shot(pg, "plus-menu-light")
        await pg.keyboard.press("Escape")
        await pg.fill("#chat-text", "/e2e-me"); await pg.wait_for_selector("#chat-cmd-menu:not(.hidden) [data-cmd='e2e-meeting-notes']")
        await pg.keyboard.press("Tab")
        await pg.fill("#chat-text", "")
        await pg.click("#chat-plus"); await pg.click("#chat-plus-menu [data-sk-menu^='u:']")
        await pg.wait_for_selector("#chat-chips [data-sk-chip=uskill]")
        await pg.fill("#chat-text", "We agreed to ship on Friday; Sam writes the notes.")
        await pg.keyboard.press("Enter")
        await pg.wait_for_selector(".bubble-skill:has-text('e2e-meeting-notes')", timeout=15000)
        assert await pg.locator("#chat-chips [data-sk-chip=uskill]").count() == 0, "the skill is for one message"
        await shot(pg, "chat-picked-light")
        assert not errs, errs
        await ctx.close()

        # Layout in dark and phone width.
        for name, scheme, w, h in [("dark", "dark", 1360, 850), ("phone", "dark", 390, 844)]:
            ctx, pg, errs = await login(b, scheme, w, h)
            await pg.goto(U + "/#/skills"); await pg.wait_for_selector("#sk-root .sk-item")
            await shot(pg, f"list-{name}")
            await pg.click("#sk-root .sk-item:has-text('e2e-meeting-notes')")
            await pg.wait_for_selector("#sk-root .sk-head h2:has-text('e2e-meeting-notes')")
            await shot(pg, f"overview-{name}")
            await pg.click("[data-sk-tab=files]"); await pg.wait_for_selector("#sk-root .sk-files")
            await shot(pg, f"files-{name}")
            if name == "phone":
                assert await pg.locator("#sk-root .sk-list").is_hidden(), "a phone shows one column"
                await pg.click("#sk-root .sk-back"); await pg.wait_for_selector("#sk-root .sk-list:visible")
            assert not errs, errs
            await ctx.close()

        # Delete through the menu.
        ctx, pg, errs = await login(b, "light", 1360, 850)
        await pg.goto(U + "/#/skills"); await pg.wait_for_selector("#sk-root .sk-item")
        await pg.click("#sk-root .sk-item:has-text('e2e-meeting-notes')")
        await pg.wait_for_selector("#sk-root .sk-head h2:has-text('e2e-meeting-notes')")
        await pg.click("#sk-root .sk-head details.menu > summary"); await pg.click("[data-sk-act=delete]")
        await pg.wait_for_selector("#ask-yes:visible"); await pg.click("#ask-yes")
        await pg.wait_for_function("() => !document.querySelector('#sk-root .sk-list').textContent.includes('e2e-meeting-notes')")
        await cleanup(pg)
        assert not errs, errs
        await ctx.close()
        await b.close()
    print("skills: ok")

asyncio.run(main())
