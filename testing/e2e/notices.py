# Notices around a chat: a banner at the top (safe mode, a damaged file, a full disk) takes its room from the page, so the
# message box stays on the screen, on a desktop and a phone; the line under a paid model's answer that says the project's
# Artifacts were not sent to it; and the form that mounts a share, whose address box is wide enough to read on a phone.
# Run after `sh testing/e2e/run.sh up`.
import asyncio, json, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
POST = "([p, b]) => fetch(p, {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(b)}).then(r => r.json())"
NOTES = ["Safe mode: the controller started 3 times in 5 minutes, so automatic resume and scheduled tasks are off for this run. Look at the log for the cause, then restart.",
         'Task "Add a login page": task.json was damaged; loaded the previous save, so the last few events may be missing.']
FITS = """() => { const t = document.getElementById('chat-text').getBoundingClientRect();
  return { page: document.documentElement.scrollHeight, screen: innerHeight, box: Math.round(t.bottom), shows: t.height > 0 }; }"""


async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        async def opened(w, h):
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": w, "height": h})
            pg = await ctx.new_page(); pg.set_default_timeout(15000)
            # "ResizeObserver loop": WebKit's note that a size change waits for the next frame, not a fault of the page
            pg.on("pageerror", lambda e: None if console_noise(str(e)) or "ResizeObserver loop" in str(e) else errs.append(str(e)))
            await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
            await pg.wait_for_function("() => !!state && !!me")
            return ctx, pg

        ctx, pg = await opened(1360, 860)
        pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Notices check", "planner": "auto"}]))["id"]
        try:
            up = await pg.evaluate("""(id) => { const f = new FormData(); f.append('files', new File(['a,b\\n1,2\\n'], 'prices.csv', { type: 'text/csv' }));
              return fetch('/api/projects/' + id + '/artifacts', { method: 'POST', body: f }).then((r) => r.status); }""", pid)
            assert up == 200, up
            chat = (await pg.evaluate(POST, ["/api/chats", {"project_id": pid, "text": "What do the uploaded files say?", "node": "cloud:claude:claude-opus-5-6", "once": True}]))["id"]
            for _ in range(100):
                c = await pg.evaluate("(i) => fetch('/api/chats/' + i).then((r) => r.json())", chat)
                if not c.get("busy") and len(c["messages"]) > 1: break
                await pg.wait_for_timeout(200)
            await pg.goto(U + f"/#/projects/{pid}/chats/{chat}")
            await pg.wait_for_function("() => document.getElementById('chat-msgs').innerText.includes('never sent to paid models')")
            await ctx.close()

            for w, h in ((1360, 860), (390, 844)):
                ctx, pg = await opened(w, h)
                async def state(r):
                    x = await r.fetch(); s = json.loads(await x.body())
                    if "nodes" in s: s["recovered"] = NOTES; s["disk_warning"] = "Only 1.2 GB is free on the controller."
                    await r.fulfill(response=x, body=json.dumps(s))
                await ctx.route("**/api/state", state); await ctx.route("**/api/state/events*", lambda r: r.abort())
                for page in ("chat", f"projects/{pid}/chats/{chat}"):
                    await pg.goto("about:blank"); await pg.goto(U + "/#/" + page)
                    await pg.wait_for_selector("#recovered-banner", state="visible"); await pg.wait_for_selector("#disk-banner", state="visible")
                    await pg.wait_for_selector("#chat-text", state="visible"); await pg.wait_for_timeout(600)
                    f = await pg.evaluate(FITS)
                    assert f["shows"] and f["page"] <= f["screen"] + 1 and f["box"] <= f["screen"], (w, page, f)
                head = await pg.inner_text("#recovered-banner b")
                assert "damaged" not in head, "the heading must be true for every kind of note: " + head
                await ctx.close()
        finally:
            ctx, pg = await opened(390, 844)
            await pg.evaluate("(p) => fetch(p, {method: 'DELETE'})", f"/api/projects/{pid}")
        await pg.goto(U + "/#/settings"); await pg.click('#set-nav a[data-sec="model"]')
        await pg.evaluate("() => { const d = document.getElementById('set-mount-form').closest('details'); if (d) d.open = true; }")
        box = await pg.locator("#set-mount-target").bounding_box()
        assert box and box["width"] > 200, f"the share's address box is too narrow on a phone: {box}"
        assert not errs, errs
        await b.close()
    print("notices OK")

asyncio.run(main())
