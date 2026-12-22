# OAuth sign-in for connectors: switch it on in Settings -> Connections -> Connectors, add a connector whose server
# wants OAuth (a stub MCP server with its own sign-in service runs in this script), press Sign in with OAuth, go
# through the stub's sign-in page and come back signed in. An access token
# that ran out is renewed once with the refresh token, a sign-in the service has ended asks for a new one, a declined
# sign-in says so and saves nothing; then sign out. Run after `sh testing/e2e/run.sh up`.
import asyncio, base64, hashlib, json, os, threading, urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/connoauth/"
os.makedirs(S, exist_ok=True)
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
seen = {"challenge": "", "state": "", "redirect": "", "token_ok": 0, "bearer": 0, "access": "e2e-access-token", "refresh": "e2e-refresh-token", "renewed": 0, "ended": False, "decline": False}

class Stub(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def base(self): return f"http://127.0.0.1:{self.server.server_port}"
    def send_json(self, obj, code=200, extra=()):
        b = json.dumps(obj).encode()
        self.send_response(code); self.send_header("Content-Type", "application/json")
        for k, v in extra: self.send_header(k, v)
        self.end_headers(); self.wfile.write(b)
    def do_GET(self):
        u = urllib.parse.urlparse(self.path); q = urllib.parse.parse_qs(u.query)
        if u.path == "/.well-known/oauth-protected-resource/mcp":
            self.send_json({"resource": self.base() + "/mcp", "authorization_servers": [self.base()]})
        elif u.path == "/.well-known/oauth-authorization-server":
            self.send_json({"issuer": self.base(), "authorization_endpoint": self.base() + "/authorize", "token_endpoint": self.base() + "/token",
                            "registration_endpoint": self.base() + "/register", "code_challenge_methods_supported": ["S256"]})
        elif u.path == "/authorize":  # the "sign-in page": agrees at once and sends the browser back
            seen["challenge"] = q["code_challenge"][0]; seen["state"] = q["state"][0]; seen["redirect"] = q["redirect_uri"][0]
            assert q["code_challenge_method"] == ["S256"] and q["resource"] == [self.base() + "/mcp"] and q["client_id"] == ["e2e-client"], q
            back = {"error": "access_denied", "error_description": "The person said no"} if seen["decline"] else {"code": "e2e-code"}
            self.send_response(302); self.send_header("Location", seen["redirect"] + "?" + urllib.parse.urlencode({**back, "state": seen["state"]})); self.end_headers()
        else:
            self.send_response(404); self.end_headers()
    def do_POST(self):
        body = self.rfile.read(int(self.headers.get("Content-Length", 0)) or 0)
        if self.path == "/register":
            self.send_json({"client_id": "e2e-client", "token_endpoint_auth_method": "none"}, 201)
        elif self.path == "/token":
            f = urllib.parse.parse_qs(body.decode())
            if f.get("grant_type") == ["refresh_token"]:  # each refresh token is good for one use, as strict services do
                if seen["ended"] or f["refresh_token"] != [seen["refresh"]]:
                    return self.send_json({"error": "invalid_grant"}, 400)
                seen["renewed"] += 1
                seen["access"], seen["refresh"] = f"e2e-access-token-{seen['renewed']}", f"e2e-refresh-token-{seen['renewed']}"
                return self.send_json({"access_token": seen["access"], "token_type": "Bearer", "expires_in": 3600, "refresh_token": seen["refresh"]})
            want = base64.urlsafe_b64encode(hashlib.sha256(f["code_verifier"][0].encode()).digest()).rstrip(b"=").decode()
            if f.get("code") != ["e2e-code"] or want != seen["challenge"] or f.get("redirect_uri") != [seen["redirect"]]:
                return self.send_json({"error": "invalid_grant"}, 400)
            seen["token_ok"] += 1
            self.send_json({"access_token": "e2e-access-token", "token_type": "Bearer", "expires_in": 3600, "refresh_token": "e2e-refresh-token"})
        elif self.path == "/mcp":
            if self.headers.get("Authorization") != "Bearer " + seen["access"]:
                return self.send_json({"error": "sign in"}, 401, [("WWW-Authenticate", f'Bearer resource_metadata="{self.base()}/.well-known/oauth-protected-resource/mcp"')])
            seen["bearer"] += 1
            req = json.loads(body or b"{}"); m = req.get("method")
            if m == "initialize": self.send_json({"jsonrpc": "2.0", "id": req.get("id"), "result": {"protocolVersion": "2025-06-18", "capabilities": {}}})
            elif m == "tools/list": self.send_json({"jsonrpc": "2.0", "id": req.get("id"), "result": {"tools": [{"name": "list_notes", "description": "List notes", "annotations": {"readOnlyHint": True}}]}})
            else: self.send_response(202); self.end_headers()
        else:
            self.send_response(404); self.end_headers()

async def login(pg):
    await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]"); await pg.wait_for_selector("#side-tasks"); await pg.wait_for_timeout(1200)

async def open_card(pg):
    await pg.goto(U + "/#/settings"); await pg.wait_for_selector("#set-q"); await pg.wait_for_timeout(500)
    await pg.locator("#set-nav a[data-sec=conn]").click(); await pg.wait_for_selector("#cn-oauth-on")

async def main():
    srv = ThreadingHTTPServer(("127.0.0.1", 0), Stub)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    stub = f"http://127.0.0.1:{srv.server_port}"
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900}, color_scheme="dark", device_scale_factor=2)
        pg = await ctx.new_page()
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await login(pg)
        for c in await pg.evaluate("fetch('/api/connectors').then(r=>r.json())"):
            await pg.evaluate("id=>fetch('/api/connectors/'+id,{method:'DELETE'})", c["id"])
        await pg.evaluate("fetch('/api/settings',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({connector_oauth:false})})")
        await open_card(pg)
        assert not await pg.locator("#cn-oauth-on").is_checked(), "off unless switched on"
        await pg.click("#cn-card details.cn-add > summary"); await pg.wait_for_selector("#cn-add")
        await pg.fill("#cn-name", "Notes"); await pg.fill("#cn-url", stub + "/mcp")
        await pg.click("#cn-add"); await pg.wait_for_selector(".cn-row")
        await pg.locator(".cn-row > summary").click(); await pg.wait_for_timeout(300)
        assert await pg.locator("[data-cn-act=oauth-in]").count() == 0, "no Sign in button while the switch is off"
        r = await pg.evaluate("id=>fetch('/api/connectors/'+id+'/oauth/start',{method:'POST',body:'{}'}).then(r=>r.status)", (await pg.evaluate("fetch('/api/connectors').then(r=>r.json())"))[0]["id"])
        assert r == 400, f"start is refused while off: {r}"
        r = await pg.evaluate("fetch('/api/connectors/oauth/callback?code=x&state=y').then(r=>r.status)")
        assert r == 400, f"the return address refuses while off: {r}"
        # switch it on: the button appears
        await pg.locator("#cn-oauth-on").check(); await pg.wait_for_timeout(600)
        await pg.locator(".cn-row > summary").click(); await pg.wait_for_selector("[data-cn-act=oauth-in]")
        await pg.screenshot(path=S + "signed-out.png")
        await pg.click("[data-cn-act=oauth-in]"); await pg.wait_for_selector("#modal-ask:not(.hidden)")
        assert f"127.0.0.1:{srv.server_port}" in await pg.locator("#ask-title").inner_text() + await pg.locator("#ask-body").inner_text(), "the question names the sign-in address"
        await pg.screenshot(path=S + "confirm.png")
        await pg.click("#ask-yes")
        # stub sign-in page -> the controller's return address -> Settings, still signed in to Outpost
        await pg.wait_for_url("**/#/settings", timeout=20000); await pg.wait_for_selector("#set-q"); await pg.wait_for_selector(".cn-row")
        assert seen["token_ok"] == 1 and seen["bearer"] >= 2, seen
        assert seen["redirect"] == U + "/api/connectors/oauth/callback", seen
        await pg.locator(".cn-row > summary").click(); await pg.wait_for_selector("[data-cn-act=oauth-out]")
        assert "Signed in with OAuth" in await pg.locator(".cn-oauth").inner_text()
        assert await pg.locator(".cn-tool").count() == 1, "the tool list was read with the sign-in"
        api = json.dumps(await pg.evaluate("fetch('/api/connectors').then(r=>r.json())"))
        assert "e2e-access-token" not in api and "e2e-refresh-token" not in api and "e2e-access-token" not in await pg.content(), "tokens never reach the browser"
        await pg.locator("#cn-card").scroll_into_view_if_needed()
        await pg.screenshot(path=S + "signed-in.png")
        # the same state does not work a second time
        r = await pg.evaluate("s=>fetch('/api/connectors/oauth/callback?code=e2e-code&state='+s).then(r=>r.status)", seen["state"])
        assert r == 400, f"a used state is refused: {r}"
        # the service no longer takes the access token: one renewal, and the tools are read again without anyone noticing
        cid = (await pg.evaluate("fetch('/api/connectors').then(r=>r.json())"))[0]["id"]
        refresh = lambda: pg.evaluate("id=>fetch('/api/connectors/'+id+'/refresh',{method:'POST',body:'{}'}).then(r=>r.json())", cid)
        for n in (1, 2):  # twice: the second time only works if the new refresh token was kept
            seen["access"] = "revoked at the service"
            v = await refresh()
            assert seen["renewed"] == n and not v.get("error") and len(v["tools"]) == 1 and v["oauth"]["signed_in"], (seen, v)
        # the service ended the sign-in: Outpost says so and offers a new one
        seen["access"], seen["ended"] = "revoked at the service", True
        v = await refresh()
        assert not v["oauth"]["signed_in"] and v["error"], v
        await open_card(pg); await pg.reload(); await open_card(pg)
        await pg.locator(".cn-row > summary").click(); await pg.wait_for_selector("[data-cn-act=oauth-in]")
        # a declined sign-in: a page that says so, nothing saved
        seen["decline"] = True
        await pg.click("[data-cn-act=oauth-in]"); await pg.wait_for_selector("#modal-ask:not(.hidden)"); await pg.click("#ask-yes")
        await pg.wait_for_selector("text=Sign-in did not finish")
        assert "access_denied" in await pg.inner_text("body") and "The person said no" in await pg.inner_text("body")
        await pg.click("text=Back to Outpost Settings"); await pg.wait_for_selector("#set-q")
        assert not (await pg.evaluate("fetch('/api/connectors').then(r=>r.json())"))[0]["oauth"]["signed_in"]
        # and once more for real
        seen.update(decline=False, ended=False, access="e2e-access-token", refresh="e2e-refresh-token")
        await open_card(pg); await pg.locator(".cn-row > summary").click()
        await pg.click("[data-cn-act=oauth-in]"); await pg.wait_for_selector("#modal-ask:not(.hidden)"); await pg.click("#ask-yes")
        await pg.wait_for_url("**/#/settings", timeout=20000); await pg.wait_for_selector("#set-q"); await open_card(pg)
        await pg.locator(".cn-row > summary").click(); await pg.wait_for_selector("[data-cn-act=oauth-out]")
        # sign out
        await pg.click("[data-cn-act=oauth-out]"); await pg.wait_for_selector("#modal-ask:not(.hidden)"); await pg.click("#ask-yes"); await pg.wait_for_timeout(800)
        v = (await pg.evaluate("fetch('/api/connectors').then(r=>r.json())"))[0]
        assert not v["oauth"]["signed_in"] and v["error"], v
        await pg.evaluate("id=>fetch('/api/connectors/'+id,{method:'DELETE'})", v["id"])
        await pg.evaluate("fetch('/api/settings',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({connector_oauth:false})})")
        await ctx.close(); await b.close()
        assert not errs, errs
    print("connoauth ok")

asyncio.run(main())
