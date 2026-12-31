# A messaging app from end to end: connect a Telegram bot in Settings, link an account with the code, then from the phone
# answer the planner, approve the plan, get the zip, chat, and unlink. Telegram's servers are stood in for here
# (OUTPOST_TELEGRAM_URL, set by run.sh); the real ones are not reached.
import asyncio, json, os, re, threading, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
TOKEN = "123456789:AAe2eStandInTokenForTheRig_01234567"
ME = 4242  # the phone's account number
sent, updates, lock, tasks = [], [], threading.Condition(), []


class Telegram(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def do_POST(self):
        raw = self.rfile.read(int(self.headers["Content-Length"])) if self.headers.get("Content-Length") else self.chunks()
        _, tok, method = self.path.split("/")
        if tok != "bot" + TOKEN:
            return self.reply(401, {"ok": False, "error_code": 401, "description": "Unauthorized"})
        body = {"file": raw} if method == "sendDocument" else json.loads(raw or b"{}")
        res = True
        if method == "getMe":
            res = {"id": 123456789, "username": "example_outpost_bot"}
        elif method == "getUpdates":
            with lock:
                lock.wait_for(lambda: any(u["update_id"] >= body["offset"] for u in updates), timeout=3)
                res = [u for u in updates if u["update_id"] >= body["offset"]]
        elif method in ("sendMessage", "sendDocument", "editMessageReplyMarkup"):
            with lock:
                sent.append({"method": method, "id": len(sent) + 1, **body})
                res = {"message_id": len(sent)}
        self.reply(200, {"ok": True, "result": res})

    def chunks(self):
        out = b""
        while n := int(self.rfile.readline(), 16):
            out += self.rfile.read(n); self.rfile.readline()
        self.rfile.readline()
        return out

    def reply(self, code, v):
        b = json.dumps(v).encode()
        self.send_response(code); self.send_header("Content-Length", str(len(b))); self.end_headers()
        try: self.wfile.write(b)
        except OSError: pass

    def log_message(self, *a): pass


def push(u):
    with lock:
        updates.append({"update_id": 1000 + len(updates), **u}); lock.notify_all()


def say(text, who=ME, name="Dana Example"):
    push({"message": {"message_id": 9000 + len(updates), "date": int(time.time()), "text": text, "from": {"id": who, "first_name": name, "username": "dana_example"}, "chat": {"id": who, "type": "private"}}})


def press(m, label):
    data = next((b["callback_data"] for row in m["reply_markup"]["inline_keyboard"] for b in row if b["text"].startswith(label)), None)
    assert data, f"no button {label} on {m}"
    assert len(data.encode()) <= 64, data
    push({"callback_query": {"id": "1", "data": data, "from": {"id": ME, "first_name": "Dana"}, "message": {"message_id": m["id"], "chat": {"id": ME, "type": "private"}}}})


async def hear(text, after=0, seconds=120):
    for _ in range(seconds * 5):
        for m in sent[after:]:
            if text in m.get("text", ""):
                return m
        await asyncio.sleep(0.2)
    raise AssertionError(f"nothing with {text!r} arrived: {sent[after:]}")


async def main():
    ThreadingHTTPServer.allow_reuse_address = True
    srv = ThreadingHTTPServer(("127.0.0.1", 18701), Telegram)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    os.makedirs(E + "chat", exist_ok=True)
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        pg = await b.new_page(ignore_https_errors=True, viewport={"width": 1360, "height": 900})
        errors = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text")
        await pg.evaluate("post('/api/messaging/telegram/bot', {token: ''})")
        await pg.goto(U + "/#/settings"); await pg.fill("#set-q", "telegram")
        await pg.locator("#mg-telegram label").wait_for()  # the search opens the closed card, and closes it again
        await pg.fill("#set-q", ""); assert not await pg.locator("#mg-telegram").is_visible()
        await pg.click("#set-nav [data-sec=integrations]"); await pg.click("#ig-telegram > summary")
        card = pg.locator("#ig-telegram")
        shot = lambda n: card.screenshot(path=E + f"chat/messaging-{n}.png")
        # 1. a wrong token is refused in words, a right one connects and is never shown again
        await card.locator("input").fill("123456789:" + "x" * 35); await card.get_by_role("button", name="Connect").click()
        await pg.wait_for_selector("text=does not accept this bot token")
        await shot("setup")
        await card.locator("input").fill(TOKEN); await card.locator("input").press("Enter")
        await card.get_by_text("@example_outpost_bot").wait_for()
        await card.get_by_text("Connected", exact=True).wait_for()
        assert TOKEN not in json.dumps(await pg.evaluate("api('/api/messaging')")) + await pg.content()
        # 2. linking: a stranger hears nothing; the code, then the confirmation
        say("hello"); say("/start NOTACODE22")
        await card.get_by_role("button", name="Link my account").click()
        code = (await card.locator(".mg-code").inner_text()).split()[1]
        assert re.fullmatch("[A-Z2-9]{10}", code), code
        await shot("code")
        assert not sent, sent
        say("/start " + code)
        await card.get_by_text("sent your code. Is this you?").wait_for()
        await shot("confirm")
        await card.get_by_role("button", name="Link this account").click()
        await hear("Linked to Outpost")
        await card.get_by_text("dana_example").first.wait_for()
        await shot("linked")
        n = len(sent)
        await card.get_by_role("button", name="Send test").click(); await hear("Test message", n)
        # the choice of what is sent unasked: the default, then saved, and still there after the card is drawn again
        choose = card.get_by_label("Send me")
        assert await choose.input_value() == "needs"
        await choose.select_option("replies")
        await card.get_by_text("Nothing else.").wait_for()
        assert (await pg.evaluate("api('/api/messaging')"))["apps"][0]["me"]["send"] == "replies"
        await shot("only-replies")
        await choose.select_option("needs")
        await pg.get_by_text("only questions, plans to approve").wait_for()
        # 3. a task from the phone: the question, the plan, the approval, the zip
        n = len(sent); say("/task Build a word counter CLI. ask me first about the details.")
        await hear("The planner is working on it", n)
        q = await hear("Which language should it use?", n); press(q, "Go")
        n = len(sent)
        while True:  # the stand-in planner may ask more than one thing
            await asyncio.sleep(0.5)
            new = [m for m in sent[n:] if "Answered:" in m.get("text", "")]
            if new and "The planner is working" in new[-1]["text"]: break
            if new: n = len(sent); press(new[-1], "Let the planner decide")
        plan = await hear("Plan ready", n)
        tasks.append((await pg.evaluate("api('/api/tasks')"))[0]["id"])
        press(plan, "Approve"); await hear("Approved:", n)
        press(plan, "Approve"); await hear("no longer waiting", n)
        done = await hear("Done:", n, 240)
        press(done, "Send the zip")
        for _ in range(100):
            z = next((m for m in sent if m["method"] == "sendDocument"), None)
            if z: break
            await asyncio.sleep(0.2)
        assert z and b"PK\x03\x04" in z["file"] and b".zip" in z["file"], "no zip arrived"
        # 4. chat: an answer comes back, and the chat is there in Outpost
        n = len(sent); say("What is a good name for a cat?")
        for _ in range(300):
            if len(sent) > n: break
            await asyncio.sleep(0.2)
        assert sent[n]["text"] and sent[n]["link_preview_options"] == {"is_disabled": True}, sent[n:]
        assert any("good name for a cat" in c["title"] for c in (await pg.evaluate("api('/api/chats')"))), "the chat is not in Outpost"
        # 5. narrow and dark, then unlink from the page; the phone gets nothing more
        await pg.set_viewport_size({"width": 390, "height": 800}); await pg.emulate_media(color_scheme="dark")
        assert await pg.evaluate("document.documentElement.scrollWidth <= window.innerWidth"), "Settings is wider than the phone"
        await shot("phone-dark")
        await card.get_by_role("button", name="Unlink…").click(); await pg.get_by_role("button", name="Unlink", exact=True).click()
        await card.get_by_role("button", name="Link my account").wait_for()
        n = len(sent); say("/tasks"); await asyncio.sleep(1)
        assert len(sent) == n, sent[n:]
        await card.get_by_role("button", name="Disconnect…").click(); await pg.get_by_role("button", name="Disconnect", exact=True).click()
        await card.locator("input").wait_for()
        print("page errors:", errors)
        assert not errors
        await b.close()


def put_back():
    import http.cookiejar, ssl, urllib.request
    op = urllib.request.build_opener(urllib.request.HTTPSHandler(context=ssl._create_unverified_context()), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
    def post(path, body): op.open(urllib.request.Request(U + path, json.dumps(body).encode(), {"Content-Type": "application/json"})).read()
    post("/api/login", {"password": open(E + "pw.txt").read().strip()})
    post("/api/messaging/telegram/bot", {"token": ""})
    for t in tasks:
        try: post(f"/api/tasks/{t}/cancel", {})
        except urllib.request.HTTPError: pass  # it ended by itself


try: asyncio.run(main())
finally: put_back()
print("messaging ok")
