# Discord from end to end: connect a bot in Settings, link an account with the code, then from the phone start a task, approve
# its plan, chat, lose the connection and unlink. Discord's API and gateway are stood in for here (OUTPOST_DISCORD_URL, set by
# run.sh); the real ones are not reached.
import asyncio, base64, hashlib, json, os, re, struct, threading, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
TOKEN = ".".join(("MTIzNDU2Nzg5MDEyMzQ1Njc4", "GabcdE", "standInTokenForTheRig_0123456789abcd"))  # made up; in parts, or secret scanners take it for a real one
ME, CHAT = "4242", "94242"
sent, history, acks, waits, tasks, lock = [], [], [], {}, [], threading.Lock()
gate = {"ws": None, "seq": 0, "id": 0}


def new_id():
    with lock:
        gate["id"] += 1
        return str(((int(time.time() * 1000) - 1420070400000) << 22) + gate["id"] % 4096)


class Discord(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def frame(self, v, op=1):
        b = json.dumps(v).encode() if op == 1 else v
        n = len(b)
        with lock:
            self.wfile.write(bytes([0x80 | op]) + (bytes([n]) if n < 126 else b"\x7e" + struct.pack(">H", n)) + b)

    def read_frame(self):
        a, n = self.rfile.read(2)
        n &= 127
        if n == 126: n = struct.unpack(">H", self.rfile.read(2))[0]
        key = self.rfile.read(4)
        return a & 15, bytes(c ^ key[i % 4] for i, c in enumerate(self.rfile.read(n)))

    def gateway(self):
        self.send_response(101)
        self.send_header("Upgrade", "websocket"); self.send_header("Connection", "Upgrade")
        self.send_header("Sec-WebSocket-Accept", base64.b64encode(hashlib.sha1((self.headers["Sec-WebSocket-Key"] + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").encode()).digest()).decode())
        self.end_headers()
        self.close_connection = True
        try:
            self.frame({"op": 10, "d": {"heartbeat_interval": 2000}})
            while True:
                op, b = self.read_frame()
                if op == 8: return
                if op != 1: continue
                m = json.loads(b)
                if m["op"] == 1: self.frame({"op": 11})
                if m["op"] == 2:
                    assert m["d"]["token"] == TOKEN
                    gate["ws"] = self
                    event("READY", {"user": {"id": "555"}})
        except (OSError, ValueError):
            pass
        finally:
            if gate["ws"] is self: gate["ws"] = None

    def any(self):
        if self.path.startswith("/gw"): return self.gateway()
        raw = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        path = self.path.removeprefix("/api")
        if self.headers["Authorization"] != "Bot " + TOKEN: return self.reply(401, {"code": 0, "message": "401: Unauthorized"})
        if path == "/users/@me": return self.reply(200, {"id": "555", "username": "example-outpost", "bot": True})
        if path == "/applications/@me": return self.reply(200, {"id": "555"})
        if path == "/gateway/bot": return self.reply(200, {"url": "ws://127.0.0.1:18703/gw/", "session_start_limit": {"remaining": 1000, "reset_after": 0}})
        if path.startswith("/interactions/"):
            acks.append((path.split("/")[2], time.time())); return self.reply(204, None)
        if self.command == "GET" and "/messages?" in path:
            after = int(re.search(r"after=(\d+)", path)[1])
            return self.reply(200, [m for m in history if int(m["id"]) > after])
        if path.endswith("/messages") or self.command == "PATCH":
            body = json.loads(raw) if raw[:1] == b"{" else {"file": raw}
            assert len(body.get("content", "")) <= 2000
            sent.append({"id": new_id(), "how": self.command, **body})
            return self.reply(200, {"id": sent[-1]["id"]})
        self.reply(200, [])
    do_GET = do_POST = do_PUT = do_PATCH = any

    def reply(self, code, v):
        b = b"" if v is None else json.dumps(v).encode()
        self.send_response(code)
        if code != 204: self.send_header("Content-Length", str(len(b)))
        self.end_headers()
        try: self.wfile.write(b)
        except OSError: pass

    def log_message(self, *a): pass


def event(kind, d):
    gate["seq"] += 1
    gate["ws"].frame({"op": 0, "t": kind, "s": gate["seq"], "d": d})


def say(text, who=ME, live=True):
    m = {"id": new_id(), "channel_id": "9" + who, "type": 0, "content": text, "author": {"id": who, "username": "dana_example", "global_name": "Dana Example"}}
    if who == ME: history.append(m)
    if live: event("MESSAGE_CREATE", m)


def press(m, label):
    data = next((b["custom_id"] for row in m["components"] for b in row["components"] if b["label"].startswith(label)), None)
    assert data and len(data) <= 100, f"no button {label} on {m}"
    i = new_id(); waits[i] = time.time()
    event("INTERACTION_CREATE", {"id": i, "token": "tok", "type": 3, "channel_id": CHAT, "context": 1, "user": {"id": ME, "username": "dana_example"}, "message": {"id": m["id"]}, "data": {"custom_id": data}})


async def until(what, ok, seconds=120):
    for _ in range(seconds * 5):
        if v := ok(): return v
        await asyncio.sleep(0.2)
    raise AssertionError(f"{what}: did not happen; the last messages: {sent[-5:]}")


async def hear(text, after=0, seconds=120):
    return await until(f"a message with {text!r}", lambda: next((m for m in sent[after:] if text in m.get("content", "")), None), seconds)


async def main():
    ThreadingHTTPServer.allow_reuse_address = True
    srv = ThreadingHTTPServer(("127.0.0.1", 18703), Discord)
    srv.daemon_threads = True
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    os.makedirs(E + "chat", exist_ok=True)
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        pg = await b.new_page(ignore_https_errors=True, viewport={"width": 1360, "height": 900})
        errors = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text")
        await pg.evaluate("post('/api/messaging/discord/bot', {token: ''})")
        await pg.goto(U + "/#/settings"); await pg.click("#set-nav [data-sec=integrations]"); await pg.click("#ig-discord > summary")
        card = pg.locator("#ig-discord")
        shot = lambda n: card.screenshot(path=E + f"chat/discord-{n}.png")
        # 1. a wrong token is refused in words, a right one connects and is never shown again
        await card.locator("input").fill(TOKEN[:-3] + "xyz"); await card.get_by_role("button", name="Connect").click()
        await pg.wait_for_selector("text=does not accept this bot token")
        await shot("setup")
        await card.locator("input").fill(TOKEN); await card.locator("input").press("Enter")
        await card.get_by_text("Connected", exact=True).wait_for()
        assert "client_id=555&scope=bot" in await card.get_by_role("link", name="Add the bot to a server").get_attribute("href")
        assert TOKEN not in json.dumps(await pg.evaluate("api('/api/messaging')")) + await pg.content()
        # 2. linking: a stranger hears nothing; the code alone, then the confirmation
        say("hello", "77"); say("ABCDEFGH22", "77")
        await card.get_by_role("button", name="Link my account").click()
        code = await card.locator(".mg-code").inner_text()
        assert re.fullmatch("[A-Z2-9]{10}", code), code
        assert await card.get_by_role("link", name="Open the bot in Discord").get_attribute("href") == "https://discord.com/users/555"
        await shot("code")
        assert not sent, sent
        say(code)
        await card.get_by_role("button", name="Link this account").click()
        await hear("Linked to Outpost")
        await card.get_by_text("dana_example").first.wait_for()
        await shot("linked")
        # 3. a task from the phone, its plan and the approval
        n = len(sent); say("/task Build a word counter CLI")
        plan = await hear("Plan ready", n)
        tasks.append((await pg.evaluate("api('/api/tasks')"))[0]["id"])
        press(plan, "Approve"); await hear("Approved:", n)
        done = await hear("Done:", n, 240)
        press(done, "Send the zip")
        z = await until("the zip", lambda: next((m for m in sent if "file" in m), None), 30)
        assert b"PK\x03\x04" in z["file"] and b".zip" in z["file"]
        assert all(any(a == i and t - at < 2.5 for a, t in acks) for i, at in waits.items()), "Discord would have said that the button failed"
        # 4. the connection drops; what was written meanwhile is answered after it, once
        n = len(sent); ws = gate["ws"]
        say("What is a good name for a dog?", live=False)
        ws.frame({"op": 7, "d": None})
        a = await until("the answer", lambda: next((m for m in sent[n:] if m.get("content")), None))
        assert a["flags"] == 4 and a["allowed_mentions"] == {"parse": []}, a
        assert sum("good name for a dog" in c["title"] for c in (await pg.evaluate("api('/api/chats')"))) == 1, "the chat is not in Outpost once"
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
    post("/api/messaging/discord/bot", {"token": ""})
    for t in tasks:
        try: post(f"/api/tasks/{t}/cancel", {})
        except urllib.request.HTTPError: pass  # it ended by itself


try: asyncio.run(main())
finally: put_back()
print("discord ok")
