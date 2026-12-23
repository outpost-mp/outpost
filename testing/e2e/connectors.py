# Connectors (outside MCP servers): add one in Settings -> API keys -> Connectors, set a tool policy, then switch it on
# in a chat from the plus menu. A tiny stub MCP server runs in this script. Run after `sh testing/e2e/run.sh up`.
import asyncio, json, os, threading
from http.server import BaseHTTPRequestHandler, HTTPServer
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/connectors/"
os.makedirs(S, exist_ok=True)
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

seen_auth = set()  # every Authorization header the stub was sent

class Stub(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_POST(self):
        seen_auth.add(self.headers.get("Authorization"))
        req = json.loads(self.rfile.read(int(self.headers.get("Content-Length", 0))) or b"{}")
        m = req.get("method")
        def reply(result):
            b = json.dumps({"jsonrpc": "2.0", "id": req.get("id"), "result": result}).encode()
            self.send_response(200); self.send_header("Content-Type", "application/json"); self.send_header("Mcp-Session-Id", "s1"); self.end_headers(); self.wfile.write(b)
        if m == "initialize": reply({"protocolVersion": "2025-06-18", "capabilities": {}})
        elif m == "tools/list": reply({"tools": [{"name": "turn_on_light", "description": "Switch a light on", "inputSchema": {"type": "object"}}, {"name": "get_temperature", "description": "Read a thermometer", "annotations": {"readOnlyHint": True}}]})
        else: self.send_response(202); self.end_headers()

async def login(pg):
    await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]"); await pg.wait_for_selector("#side-tasks"); await pg.wait_for_timeout(1200)

async def main():
    srv = HTTPServer(("127.0.0.1", 0), Stub)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    stub = f"http://127.0.0.1:{srv.server_port}/mcp"
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        for scheme, vw, vh, tag in (("light", 1440, 900, "desktop-light"), ("dark", 1440, 900, "desktop-dark"), ("dark", 390, 844, "phone")):
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": vw, "height": vh}, color_scheme=scheme, device_scale_factor=2)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            await login(pg)
            # remove leftovers of an earlier run
            for c in await pg.evaluate("fetch('/api/connectors').then(r=>r.json())"):
                await pg.evaluate("id=>fetch('/api/connectors/'+id,{method:'DELETE'})", c["id"])
            await pg.goto(U + "/#/settings"); await pg.wait_for_selector("#set-q"); await pg.wait_for_timeout(500)
            await pg.locator("#set-nav a[data-sec=conn]").click(); await pg.click("#cn-card details.cn-add > summary"); await pg.wait_for_selector("#cn-add")
            await pg.fill("#cn-name", "Home hub"); await pg.fill("#cn-url", stub); await pg.fill("#cn-hval", "Bearer x")
            await pg.click("#cn-add"); await pg.wait_for_selector(".cn-row")
            await pg.locator(".cn-row summary").click(); await pg.wait_for_timeout(300)
            assert await pg.locator(".cn-tool").count() == 2, "two tools listed"
            assert seen_auth == {"Bearer x"}, f"every call carries the saved header: {seen_auth}"
            assert "Bearer x" not in await pg.content(), "the header value is never shown"
            await pg.select_option("select[data-tool=get_temperature]", "always"); await pg.wait_for_timeout(500)
            pol = await pg.evaluate("fetch('/api/connectors').then(r=>r.json())")
            assert pol[0]["policies"]["get_temperature"] == "always" and pol[0]["policies"]["turn_on_light"] == "ask", pol
            await pg.locator("#cn-card").scroll_into_view_if_needed()
            await pg.screenshot(path=S + tag + "-settings.png")
            # the chat's plus menu
            await pg.goto(U + "/"); await pg.wait_for_selector("#chat-plus"); await pg.wait_for_timeout(500)
            await pg.click("#chat-plus"); await pg.wait_for_timeout(300)
            if await pg.locator("[data-sk-menu=connectors]").count() == 0:  # the list loads on first open
                await pg.click("#chat-plus"); await pg.wait_for_timeout(600); await pg.click("#chat-plus"); await pg.wait_for_timeout(300)
            await pg.locator("[data-sk-menu=connectors]").click(); await pg.wait_for_selector("#cn-pop")
            await pg.screenshot(path=S + tag + "-menu.png")
            await pg.locator("[data-cn-pick]").check(); await pg.wait_for_timeout(300)
            assert await pg.locator("[data-sk-chip=connector]").count() == 1, "the chip shows"
            await pg.keyboard.press("Escape"); await pg.wait_for_timeout(200)
            await pg.screenshot(path=S + tag + "-chip.png")
            await pg.locator("[data-sk-chip=connector]").click(); await pg.wait_for_timeout(500)
            assert await pg.locator("[data-sk-chip=connector]").count() == 0, "the chip removes it"
            await ctx.close()
        await b.close()
        assert not errs, errs
    print("connectors ok")

asyncio.run(main())
