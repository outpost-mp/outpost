# Answer the planner and approve the plan from the ntfy notification's buttons: the single-use page that needs no sign-in (notify_actions.go).
import asyncio, json, os, threading
from http.server import BaseHTTPRequestHandler, HTTPServer
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
posts = []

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
        await pg.evaluate(f"post('/api/settings', {{notify: {{ntfy_url: 'http://127.0.0.1:{srv.server_port}/e2e-topic', public_url: '{U}'}}}})")
        await pg.goto(U + "/#/settings"); await pg.wait_for_timeout(1200)
        box = pg.locator("#nf-actions")
        assert not await box.is_checked(), "the option must be off by default"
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
        await pg.wait_for_function("document.querySelector('#thread') && document.querySelector('#thread').innerText.includes('from a notification')", timeout=30000)
        await pg.evaluate("post('/api/settings', {notify: {ntfy_url: '', public_url: '', actions: false}})")
        print("page errors:", errors)
        assert not errors
        await b.close()
asyncio.run(main())
