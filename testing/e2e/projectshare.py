# Project sharing: the owner shares a project with a second person through the Share dialog; that person sees it with
# their role, cannot change owner-only things, has their own project conversation, and loses access when unshared.
# Screenshots: $OUTPOST_E2E_DIR/projectshare/.
import asyncio, os, sys
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
os.makedirs(E + "projectshare", exist_ok=True)
U = "https://127.0.0.1:18460"
SCHEME = sys.argv[1] if len(sys.argv) > 1 else "light"
POST = "(a) => fetch(a[0], {method: a[2] || 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(a[1] || {})}).then(async r => ({code: r.status, body: await r.json().catch(() => ({}))}))"
GET = "(u) => fetch(u).then(async r => ({code: r.status, body: await r.json().catch(() => ({}))}))"

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        mk = lambda: b.new_context(ignore_https_errors=True, viewport={"width": 1360, "height": 860}, color_scheme=SCHEME)
        owner_ctx, sam_ctx = await mk(), await mk()
        errors = []
        pg, sp = await owner_ctx.new_page(), await sam_ctx.new_page()
        for x in (pg, sp):
            x.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text")
        name = "sam" + str(os.getpid())
        r = await pg.evaluate(POST, ["/api/users", {"name": name, "role": "user"}])
        assert r["code"] == 200, r
        inv = r["body"]["invite"].split("/invite/")[1]
        await sp.goto(U + "/")
        r = await sp.evaluate(POST, ["/api/invite/" + inv, {"password": "sam-password-1"}]); assert r["code"] == 200, r
        pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Shared demo", "instructions": "Be brief."}]))["body"]["id"]

        # the owner shares it from the project menu
        await pg.goto(U + f"/#/projects/{pid}")
        await pg.wait_for_selector("#pj-name")
        await pg.click("#pj-name-btn")
        await pg.locator("[data-pctx=share]").click()
        await pg.wait_for_selector("#modal-pj-share:not(.hidden)")
        await pg.select_option("#pj-share-who", label=name)
        await pg.click("#pj-share-add")
        await pg.wait_for_selector("[data-share-role]")
        await pg.screenshot(path=E + f"projectshare/{SCHEME}-share-dialog.png")
        await pg.click("#pj-share-done")
        await pg.wait_for_selector(".share-pill")

        # Sam sees it with the role and cannot change owner-only things
        await sp.goto(U + "/#/projects"); await sp.reload()
        await sp.wait_for_selector(f".pj-card-wrap[data-proj='{pid}']")
        assert "shared by" in (await sp.inner_text(f".pj-card-wrap[data-proj='{pid}']")).lower()
        await sp.goto(U + f"/#/projects/{pid}"); await sp.wait_for_selector("#pj-name")
        await sp.wait_for_selector(".share-pill")
        assert "can use" in await sp.inner_text(".share-pill")
        await sp.click("#pj-name-btn"); await sp.wait_for_selector("#proj-ctx:not(.hidden)")
        assert await sp.locator("#proj-ctx [data-pctx=settings-all], #proj-ctx [data-pctx=rename], #proj-ctx [data-pctx=share]").count() == 0
        await sp.keyboard.press("Escape")
        await sp.screenshot(path=E + f"projectshare/{SCHEME}-member.png")
        r = await sp.evaluate(POST, [f"/api/projects/{pid}", {"instructions": "x"}]); assert r["code"] == 403, r
        r = await sp.evaluate(POST, [f"/api/projects/{pid}", {"name": "mine now"}]); assert r["code"] == 403, r
        r = await sp.evaluate(POST, [f"/api/projects/{pid}/share", {"user_id": "x", "role": "use"}]); assert r["code"] == 403, r
        r = await sp.evaluate(POST, [f"/api/projects/{pid}", {}, "DELETE"]); assert r["code"] == 403, r

        # their own conversation: neither sees the other's messages
        r = await sp.evaluate(POST, [f"/api/projects/{pid}/chat", {"text": "hello from sam"}]); assert r["code"] == 200, r
        ov = (await sp.evaluate(GET, f"/api/projects/{pid}/overview"))["body"]
        assert any("hello from sam" in (m.get("text") or "") for m in ov["chat"]["messages"]), ov["chat"]
        r = await pg.evaluate(POST, [f"/api/projects/{pid}/chat", {"text": "hello from the owner"}]); assert r["code"] == 200, r
        ov_o = (await pg.evaluate(GET, f"/api/projects/{pid}/overview"))["body"]
        texts_o = " ".join(m.get("text") or "" for m in ov_o["chat"]["messages"])
        assert "hello from the owner" in texts_o and "hello from sam" not in texts_o, texts_o
        ov_s = (await sp.evaluate(GET, f"/api/projects/{pid}/overview"))["body"]
        assert "hello from the owner" not in " ".join(m.get("text") or "" for m in ov_s["chat"]["messages"])

        # as an editor Sam saves the settings, but sees the owner's commands read-only
        r = await pg.evaluate(POST, [f"/api/projects/{pid}", {"test_command": "make test"}]); assert r["code"] == 200, r
        uid = (await pg.evaluate(GET, f"/api/projects/{pid}/share"))["body"][0]["user_id"]
        r = await pg.evaluate(POST, [f"/api/projects/{pid}/share", {"user_id": uid, "role": "edit"}]); assert r["code"] == 200, r
        await sp.reload(); await sp.wait_for_selector("#pj-name")
        await sp.click("#pj-name-btn"); await sp.locator("#proj-ctx [data-pctx=settings-all]").click()
        await sp.wait_for_selector("#modal-pj-settings:not(.hidden)")
        await sp.click("#pj-set-body [data-psec=checks]")
        assert await sp.input_value("[data-pf=test_command]") == "make test"
        for k in ("test_command", "format_command"):
            assert await sp.locator(f"[data-pf={k}]").get_attribute("readonly") is not None, k
        assert await sp.locator("[data-pf=agent_commands]").is_disabled()
        await sp.click("#pj-set-body [data-psec=general]"); await sp.fill("#pj-edit-instr", "Be very brief.")
        await sp.locator("[data-act=project-save]").click()
        await sp.wait_for_selector("#modal-pj-settings", state="hidden")
        got = [p for p in (await pg.evaluate(GET, "/api/projects"))["body"] if p["id"] == pid][0]
        assert got["instructions"] == "Be very brief." and got["test_command"] == "make test", got
        r = await sp.evaluate(POST, [f"/api/projects/{pid}", {"format_command": "true"}]); assert r["code"] == 403, r

        # unshare: access ends at once
        uid = (await pg.evaluate(GET, f"/api/projects/{pid}/share"))["body"][0]["user_id"]
        r = await pg.evaluate(POST, [f"/api/projects/{pid}/share/{uid}", {}, "DELETE"]); assert r["code"] == 200, r
        assert (await sp.evaluate(GET, f"/api/projects/{pid}/overview"))["code"] == 404
        assert not errors, errors
        print("ok projectshare", SCHEME)
        await b.close()
asyncio.run(main())
