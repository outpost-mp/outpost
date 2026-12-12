# Task mode of the chat replaces the old New task page: the options, project choice, starters and Save for later
# live under the chat box, #/new redirects into it, and the options reach the task. Run on a fresh rig.
import asyncio, os, json
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
S = E + "shots/taskmode/"; os.makedirs(S, exist_ok=True)

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1360, "height": 860})
        pg = await ctx.new_page(); errs = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#side", state="attached"); await pg.wait_for_timeout(1500)
        await pg.goto(U + "/#/new"); await pg.wait_for_selector(".chat-pick-h")
        await pg.wait_for_timeout(600)
        assert pg.url.endswith("#/chat"), pg.url
        assert await pg.locator("#chat-taskopts").is_visible(), "options show in Task mode"
        assert await pg.locator("#nt-starters .starter").count() == 3, "three starters"
        await pg.screenshot(path=S + "task-mode.png")
        await pg.click("#nt-starters .starter >> nth=0")
        assert len(await pg.input_value("#chat-text")) > 20, "starter fills the box"
        await pg.click("#nt-opt-toggle")
        await pg.fill("#nt-fix", "3") if False else await pg.select_option("#nt-fix", "3")
        await pg.uncheck("#nt-review")
        line = await pg.inner_text("#nt-optline")
        assert "3 fix rounds" in line and "peer review off" in line, line
        # Save for later keeps the options
        await pg.fill("#chat-text", "Make a hello script")
        await pg.click("#nt-save-tpl")
        await pg.wait_for_selector("#ask-input:visible", timeout=5000)
        await pg.click("#ask-yes"); await pg.wait_for_timeout(800)
        tpls = await pg.evaluate("() => api('/api/templates')")
        tpls = tpls if isinstance(tpls, list) else tpls.get("templates", [])
        assert any((t["request"].get("fix_rounds") == 3 and t["request"].get("review") is False) for t in tpls), tpls
        # Start the task: it lands in a chat and carries the options
        await pg.click("#chat-send")
        await pg.wait_for_function("() => /#\\/chat\\/[\\w-]+/.test(location.hash)", timeout=15000)
        await pg.wait_for_timeout(1000)
        ts = await pg.evaluate("() => api('/api/tasks')")
        ts = ts if isinstance(ts, list) else ts.get("tasks", [])
        t = [x for x in ts if "hello script" in (x.get("prompt") or x.get("title") or "")] or ts
        d = await pg.evaluate("(id) => api('/api/tasks/' + id)", t[0]["id"])
        assert d.get("max_fix_rounds") == 3 and d.get("review") is False, {k: d.get(k) for k in ("max_fix_rounds", "review")}
        await pg.screenshot(path=S + "started.png")
        assert not errs, errs
        print("taskmode ok")
        await b.close()
asyncio.run(main())
