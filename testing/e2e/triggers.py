# Event triggers on saved tasks: the Start when section of Edit saved task (add, change the event,
# remove, save), the On event label on the Scheduled page, and a real run started by an upload to a
# project's Artifacts (30 s debounce, so this script takes about a minute).
# Screenshots go to $OUTPOST_E2E_DIR/triggers/.
import asyncio, os, sys, time
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
OUT = E + "triggers/"
os.makedirs(OUT, exist_ok=True)
U = "https://127.0.0.1:18460"
SCHEME = sys.argv[1] if len(sys.argv) > 1 else "dark"
POST = "(a) => fetch(a[0], {method: a[2] || 'POST', headers: {'Content-Type': 'application/json'}, body: a[1] ? JSON.stringify(a[1]) : undefined}).then(r => r.json())"
GET = "(u) => fetch(u).then(r => r.json())"
UPLOAD = """(a) => { const f = new FormData(); f.append('files', new File(['x,y\\n1,2\\n'], a[1])); return fetch(a[0], {method: 'POST', body: f}).then(r => r.json()); }"""

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1360, "height": 860}, color_scheme=SCHEME)
        pg = await ctx.new_page()
        errors = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text")
        for old in await pg.evaluate(GET, "/api/templates"):  # left over from an earlier run
            await pg.evaluate(POST, [f"/api/templates/{old['id']}", None, "DELETE"])
        proj = await pg.evaluate(POST, ["/api/projects", {"name": "Sales data"}])
        pid = proj["id"]
        tpl = await pg.evaluate(POST, ["/api/templates", {"name": "Summarise new sales files", "request": {"prompt": "Summarise the newest CSV in Artifacts", "planner": "auto", "project": pid}}])
        other = await pg.evaluate(POST, ["/api/templates", {"name": "Nightly dependency bump", "request": {"prompt": "Bump dependencies", "planner": "auto"}, "schedule": {"every": "daily", "at": "02:30"}}])
        await pg.goto(U + "/#/scheduled"); await pg.wait_for_selector(f"[data-sc-row='{tpl['id']}']")

        # Open the saved task and add two triggers through the dialog.
        await pg.click(f"[data-act=sc-toggle][data-id='{tpl['id']}']")
        await pg.click(f".sc-detail [data-act=sc-edit][data-id='{tpl['id']}']")
        await pg.wait_for_selector("#tpl-edit-trig-add")
        assert await pg.locator("#tpl-edit-trigs .trig-row").count() == 0
        await pg.click("#tpl-edit-trig-add")
        row = pg.locator("#tpl-edit-trigs .trig-row").nth(0)
        await row.locator(".trig-event").select_option("artifact_added")
        row = pg.locator("#tpl-edit-trigs .trig-row").nth(0)  # redrawn for the new event
        await row.locator(".trig-scope").select_option(pid)
        await row.locator(".trig-match").fill("*.csv")
        await pg.click("#tpl-edit-trig-add")
        await pg.locator("#tpl-edit-trigs .trig-row").nth(1).locator(".trig-event").select_option("node_offline")
        await pg.click("#tpl-edit-trig-add")
        assert await pg.locator("#tpl-edit-trigs .trig-row").count() == 3
        await pg.locator("#tpl-edit-trigs .trig-del").nth(2).click()  # remove the third again
        assert await pg.locator("#tpl-edit-trigs .trig-row").count() == 2
        await pg.locator("#modal-tpl-edit .modal").screenshot(path=OUT + f"dialog-{SCHEME}.png")
        await pg.click("#tpl-edit-go")
        await pg.wait_for_selector("#modal-tpl-edit.hidden", state="attached")
        t = [x for x in await pg.evaluate(GET, "/api/templates") if x["id"] == tpl["id"]][0]
        assert t["triggers"] == [{"event": "artifact_added", "project": pid, "match": "*.csv"}, {"event": "node_offline"}], t["triggers"]

        # The list: it moves up next to the scheduled one, with an On event label and its first trigger.
        await pg.wait_for_selector(f"[data-sc-row='{tpl['id']}'] .pill:has-text('On event')")
        assert "on event" in (await pg.text_content(f"[data-sc-row='{tpl['id']}'] .sc-when")).lower()
        assert await pg.locator(".sc-group").count() == 0, "a triggered saved task is still under Saved, not scheduled"
        await pg.wait_for_selector(".sc-detail:has-text('Starts on its own when')")
        await pg.screenshot(path=OUT + f"list-{SCHEME}.png")

        # A bad pattern is refused with a message in the dialog.
        await pg.click(f".sc-detail [data-act=sc-edit][data-id='{tpl['id']}']")
        await pg.locator("#tpl-edit-trigs .trig-match").fill("[x")
        await pg.click("#tpl-edit-go")
        await pg.wait_for_selector("#tpl-edit-err:has-text('not a usable name pattern')")
        await pg.click("#modal-tpl-edit [data-close]")

        # A real event: a CSV uploaded to the project's Artifacts starts one run after the debounce;
        # a .txt does not count, and two uploads close together start one run.
        await pg.evaluate(UPLOAD, [f"/api/projects/{pid}/artifacts", "notes.txt"])
        await pg.evaluate(UPLOAD, [f"/api/projects/{pid}/artifacts", "week49.csv"])
        await pg.evaluate(UPLOAD, [f"/api/projects/{pid}/artifacts", "week50.csv"])
        deadline = time.time() + 75
        runs = []
        while time.time() < deadline:
            t = [x for x in await pg.evaluate(GET, "/api/templates") if x["id"] == tpl["id"]][0]
            runs = t.get("runs") or []
            if runs:
                break
            await asyncio.sleep(2)
        assert len(runs) == 1 and runs[0]["kind"] == "event" and runs[0]["task"], runs
        assert "week49.csv" in runs[0]["note"] and "1 more event" in runs[0]["note"], runs[0]["note"]
        await pg.reload(); await pg.wait_for_selector(f"[data-sc-row='{tpl['id']}']")
        if not await pg.is_visible(".sc-detail"):
            await pg.click(f"[data-act=sc-toggle][data-id='{tpl['id']}']")
        await pg.wait_for_selector(".sc-hist")
        await pg.screenshot(path=OUT + f"run-{SCHEME}.png")
        await pg.evaluate(POST, [f"/api/tasks/{runs[0]['task']}/cancel", None])

        # Phone width: the dialog rows wrap.
        await pg.set_viewport_size({"width": 390, "height": 844})
        await pg.click(f".sc-detail [data-act=sc-edit][data-id='{tpl['id']}']")
        await pg.wait_for_selector("#tpl-edit-trigs .trig-row")
        await pg.screenshot(path=OUT + f"phone-dialog-{SCHEME}.png")
        await pg.click("#modal-tpl-edit [data-close]")

        for x in (tpl, other):
            await pg.evaluate(POST, [f"/api/templates/{x['id']}", None, "DELETE"])
        assert not errors, errors
        await b.close()
        print("triggers ok", SCHEME)

asyncio.run(main())
