# Per-person defaults: Settings → Mine → Defaults saves the person's own planner and instructions, empty goes back to
# the cluster's value, and a new chat starts with the person's instructions. Screenshots: $OUTPOST_E2E_DIR/userprefs/.
import asyncio, os, sys
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
os.makedirs(E + "userprefs", exist_ok=True)
U = "https://127.0.0.1:18460"
SCHEME = sys.argv[1] if len(sys.argv) > 1 else "light"
POST = "(a) => fetch(a[0], {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(a[1])}).then(r => r.json())"

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1360, "height": 860}, color_scheme=SCHEME)
        pg = await ctx.new_page()
        errors = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text")
        await pg.evaluate(POST, ["/api/settings", {"chat_instructions": "Cluster chat rule.", "instructions": "Cluster task rule."}])
        await pg.evaluate(POST, ["/api/me/prefs", {"chat_instructions": "", "task_instructions": "", "default_planner": ""}])
        await pg.goto(U + "/#/settings")
        await pg.click("#set-nav a[data-sec=defaults]")
        await pg.wait_for_selector("#pref-chat", state="visible")
        assert "Cluster chat rule." in await pg.get_attribute("#pref-chat", "placeholder")
        assert (await pg.input_value("#pref-chat")) == ""
        assert "Cluster default" in await pg.inner_text("#pref-planner option:first-child")
        await pg.fill("#pref-chat", "Answer in British English.")
        await pg.fill("#pref-task", "Prefer small files.")
        await pg.click(".sb-bar [data-sb=save]")  # one save bar for Settings (SaveBar)
        await pg.get_by_text("Defaults saved").first.wait_for()
        await pg.screenshot(path=E + f"userprefs/{SCHEME}-defaults.png")
        me = await pg.evaluate("() => fetch('/api/me').then(r => r.json())")
        assert me["prefs"]["chat_instructions"] == "Answer in British English." and me["prefs"]["task_instructions"] == "Prefer small files.", me
        # the cluster's own values did not change
        st = await pg.evaluate("() => fetch('/api/settings').then(r => r.json())")
        assert st["chat_instructions"] == "Cluster chat rule." and st["instructions"] == "Cluster task rule."
        # a new chat does not copy the person's instructions: they are read when each prompt is built
        # (chatSystemPromptIn), so a later change reaches old chats too; the Go side checks the prompt (chat_versions_test.go)
        ch = await pg.evaluate(POST, ["/api/chats", {"text": "hello"}])
        chat = await pg.evaluate("(id) => fetch('/api/chats/' + id).then(r => r.json())", ch["id"])
        assert not chat.get("instructions"), chat.get("instructions")
        # empty goes back to the cluster's
        await pg.evaluate(POST, ["/api/me/prefs", {"chat_instructions": "", "task_instructions": "", "default_planner": ""}])
        me = await pg.evaluate("() => fetch('/api/me').then(r => r.json())")
        assert me["prefs"]["chat_instructions"] == "" and me["prefs"]["task_instructions"] == ""
        await pg.evaluate(POST, ["/api/settings", {"chat_instructions": "", "instructions": ""}])
        assert not errors, errors
        print("ok userprefs", SCHEME)
        await b.close()
asyncio.run(main())
