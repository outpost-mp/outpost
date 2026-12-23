# Answer the planner and approve the plan from the ntfy notification's buttons: the single-use page that needs no sign-in (notify_actions.go).
# Then: a plan approved in Outpost itself ends its link, switching the option off ends every link, and with it off (or with
# a link address that is not https) the message has no Approve button. The settings are put back even when a step fails.
import asyncio, json, os, threading
from http.server import BaseHTTPRequestHandler, HTTPServer
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
posts = []
tasks = []  # the extra tasks, cancelled at the end

class Ntfy(BaseHTTPRequestHandler):  # stands in for an ntfy server: keeps what the controller publishes
    def do_POST(self):
        posts.append(json.loads(self.rfile.read(int(self.headers.get("Content-Length", 0))) or b"{}"))
        self.send_response(200); self.end_headers()
    def log_message(self, *a): pass

async def main():
    srv = HTTPServer(("127.0.0.1", 0), Ntfy)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    os.makedirs(E + "chat", exist_ok=True)
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        pg = await b.new_page(ignore_https_errors=True, viewport={"width": 1360, "height": 900})
        errors = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text"); await pg.wait_for_timeout(1500)
        # 1. the checkbox is off until ticked; tick it in Settings and save
        await pg.evaluate("post('/api/settings', {notify: {actions: false}})")  # what an earlier run may have left on
        await pg.evaluate(f"post('/api/settings', {{notify: {{ntfy_url: 'http://127.0.0.1:{srv.server_port}/e2e-topic', public_url: '{U}'}}}})")
        await pg.goto(U + "/#/settings"); await pg.wait_for_timeout(1200)
        box = pg.locator("#nf-actions")
        assert not await box.is_checked(), "the box shows the saved setting (off)"
        await box.evaluate("b => { b.checked = true; }")
        await pg.evaluate("document.getElementById('nf-save').click()"); await pg.wait_for_timeout(1000)
        assert (await pg.evaluate("api('/api/settings')"))["notify_actions"] is True
        # 2. a task whose planner asks first: the ntfy post carries an Answer button, then (after the answers) an Approve button
        await pg.goto(U + "/#/"); await pg.wait_for_selector("#chat-text"); await pg.wait_for_timeout(800)
        await pg.click("#pj-mode [data-mode=task]"); await pg.fill("#chat-text", "Build a word counter CLI. ask me first about the details.")
        await pg.click("#chat-send")
        async def button(label):
            for _ in range(240):
                for m in posts:
                    for a in m.get("actions", []):
                        if a["label"] == label:
                            return a["url"]
                await pg.wait_for_timeout(500)
            raise SystemExit(f"no {label} button in {posts}")
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 390, "height": 800})
        ph = await ctx.new_page()
        ph.on("pageerror", lambda e: errors.append(str(e)))
        ask = await button("Answer")
        assert ask.startswith(U + "/act/ota_"), ask
        assert {m.get("topic") for m in posts} == {"e2e-topic"}, f"published to the saved topic: {posts}"
        await ph.goto(ask)
        txt = await ph.inner_text("body")
        assert "The planner has questions" in txt and "Which language should it use?" in txt, txt
        assert await ph.locator("textarea").count() == 0, "no free text from a link"
        assert await ph.evaluate("document.documentElement.scrollWidth <= window.innerWidth"), "the page is wider than the phone"
        await ph.screenshot(path=E + "chat/notifyact-answer.png")
        await ph.check("input[name=q0][value=Go]")
        await ph.click("button:has-text('Send answers')")
        await ph.wait_for_selector("text=Answers sent")
        link = await button("Approve")
        assert link.startswith(U + "/act/ota_") and link != ask, link
        # 3. a browser that is not signed in opens the page; nothing happens until the button is pressed
        await ph.goto(link); await ph.reload()
        txt = await ph.inner_text("body")
        assert "Plan waiting for approval" in txt and "This link works once" in txt, txt
        assert await ph.evaluate("document.documentElement.scrollWidth <= window.innerWidth"), "the page is wider than the phone"
        await ph.screenshot(path=E + "chat/notifyact.png")
        await ph.click("button:has-text('Approve plan')")
        await ph.wait_for_selector("text=Plan approved")
        # 4. used up; the task says where the approval came from
        r = await ph.goto(link)
        assert r.status == 404 and "already used" in await ph.inner_text("body")
        for _ in range(300):  # not wait_for_function with a string: the page's CSP refuses it
            if "from a notification" in await pg.evaluate("(document.querySelector('#thread') || {}).innerText || ''"): break
            await pg.wait_for_timeout(100)
        else: raise AssertionError("the task does not say it was approved from a notification")
        # 5. another way to the same end: the plan is approved in Outpost, so its unused link is dead
        async def plan(prompt):
            """Starts a task and waits for its plan's ntfy message: (task id, Approve link or "")."""
            seen = len(posts)
            tid = (await pg.evaluate("p => post('/api/tasks', {prompt: p, planner: 'claude'})", prompt))["id"]
            tasks.append(tid)
            for _ in range(240):
                for m in posts[seen:]:
                    if (await pg.evaluate("i => api('/api/tasks/' + i)", tid))["status"] == "awaiting_approval" and tid in json.dumps(m):
                        return tid, next((a["url"] for a in m.get("actions", []) if a["label"] == "Approve"), "")
                await pg.wait_for_timeout(250)
            raise AssertionError(f"no message about the plan of {tid}: {posts[seen:]}")
        async def dead(url):
            r = await ph.goto(url)
            return r.status == 404 and "already used" in await ph.inner_text("body")
        tid, link = await plan("Build a word counter CLI, second one.")
        assert link and not await dead(link), "a fresh link opens"
        await pg.evaluate("i => post('/api/tasks/' + i + '/approve', {})", tid)
        assert await dead(link), "the link of a plan approved in Outpost still works"
        # 6. switching the option off ends the links already sent, and later messages have no button
        tid, link = await plan("Build a word counter CLI, third one.")
        assert link and not await dead(link), "a fresh link opens"
        await pg.evaluate("post('/api/settings', {notify: {actions: false}})")
        assert await dead(link), "a link still works with the option off"
        await pg.evaluate("post('/api/settings', {notify: {actions: true}})")
        assert await dead(link), "switching the option on again revived a link"
        # 7. a link address that is not https would send the code in the clear: no button
        await pg.evaluate(f"post('/api/settings', {{notify: {{public_url: '{U.replace('https', 'http')}'}}}})")
        tid, link = await plan("Build a word counter CLI, fourth one.")
        assert not link, "an Approve button with a plain http address"
        print("page errors:", errors)
        assert not errors
        await b.close()

def put_back():
    """Signs in by itself, so a browser that died does not leave the option on or tasks running."""
    import http.cookiejar, ssl, urllib.request
    op = urllib.request.build_opener(urllib.request.HTTPSHandler(context=ssl._create_unverified_context()), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
    def post(path, body): op.open(urllib.request.Request(U + path, json.dumps(body).encode(), {"Content-Type": "application/json"})).read()
    post("/api/login", {"password": open(E + "pw.txt").read().strip()})
    post("/api/settings", {"notify": {"ntfy_url": "", "public_url": "", "actions": False}})
    for t in tasks:
        try: post(f"/api/tasks/{t}/cancel", {})
        except urllib.request.HTTPError: pass  # it ended by itself

try: asyncio.run(main())
finally: put_back()
print("notifyact ok")
