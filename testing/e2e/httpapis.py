# HTTP APIs: add a Proxmox-style API in Settings -> API keys -> HTTP APIs against a small HTTPS stub with a
# self-signed certificate that runs in this script. The certificate starts untrusted and nothing is sent until it
# is trusted; Test connection then reaches the stub with the token; the token never reaches the page. Light, dark,
# phone. Run after `sh testing/e2e/run.sh up`; needs `openssl`.
import asyncio, hashlib, os, ssl, subprocess, tempfile, threading
from http.server import BaseHTTPRequestHandler, HTTPServer
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/httpapis/"
os.makedirs(S, exist_ok=True)
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
TOKEN = "e2e@pam!outpost=9f1c2b7e-token-secret"
seen = []

class Stub(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        seen.append((self.path, self.headers.get("Authorization", "")))
        b = b'{"data":{"version":"9.1"}}'
        self.send_response(200); self.send_header("Content-Type", "application/json"); self.send_header("Content-Length", str(len(b))); self.end_headers(); self.wfile.write(b)

def stub_server():
    d = tempfile.mkdtemp()
    subprocess.run(["openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:P-256", "-nodes", "-days", "2", "-subj", "/CN=pve.example.local",
                    "-keyout", d + "/k.pem", "-out", d + "/c.pem"], check=True, capture_output=True)
    der = ssl.PEM_cert_to_DER_cert(open(d + "/c.pem").read())
    fp = ":".join("%02x" % x for x in hashlib.sha256(der).digest())
    srv = HTTPServer(("127.0.0.1", 0), Stub)
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER); ctx.load_cert_chain(d + "/c.pem", d + "/k.pem")
    srv.socket = ctx.wrap_socket(srv.socket, server_side=True)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv, fp

async def login(pg):
    await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]"); await pg.wait_for_selector("#side-tasks"); await pg.wait_for_timeout(1200)

async def main():
    srv, fp = stub_server()
    addr = "https://127.0.0.1:%d" % srv.server_port
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        for scheme, vw, vh, tag in (("light", 1440, 900, "desktop-light"), ("dark", 1440, 900, "desktop-dark"), ("dark", 390, 844, "phone")):
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": vw, "height": vh}, color_scheme=scheme, device_scale_factor=2)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            await login(pg)
            for a in await pg.evaluate("fetch('/api/http-apis').then(r=>r.json())"):
                await pg.evaluate("id=>fetch('/api/http-apis/'+id,{method:'DELETE'})", a["id"])
            await pg.goto(U + "/#/settings"); await pg.wait_for_selector("#set-q"); await pg.wait_for_timeout(500)
            await pg.locator("#set-nav a[data-sec=conn]").click(); await pg.click("#ha-card details.cn-add > summary"); await pg.wait_for_selector("#ha-add")
            seen.clear()
            await pg.select_option("#ha-kind", "proxmox")
            assert "user@pam!tokenid=secret" in await pg.locator("#ha-kind-hint").inner_text(), "the Proxmox hint shows"
            await pg.fill("#ha-name", "pve"); await pg.fill("#ha-url", addr); await pg.fill("#ha-token", TOKEN)
            await pg.click("#ha-add"); await pg.wait_for_selector("[data-ha-act=trust]")
            row = pg.locator("[data-ha-row]")
            txt = await row.inner_text()
            assert "certificate not trusted yet" in txt and fp in txt, "a self-signed API starts untrusted, with its fingerprint"
            assert addr + "/api2/json" in txt, "Outpost adds the Proxmox API path"
            assert not seen, "nothing was sent before the certificate was trusted"
            await pg.locator("#ha-card").scroll_into_view_if_needed()
            await pg.locator("[data-ha-row]").scroll_into_view_if_needed()
            await pg.screenshot(path=S + tag + "-untrusted.png")
            await pg.click("[data-ha-act=trust]"); await pg.wait_for_selector("[data-ha-act=test]")
            await pg.click("[data-ha-act=test]"); await pg.wait_for_timeout(1500)
            assert seen and seen[-1] == ("/api2/json/version", "PVEAPIToken=" + TOKEN), seen
            await pg.evaluate("document.querySelector('[data-ha-row]').open = true"); await pg.wait_for_timeout(300)
            txt = await pg.locator("[data-ha-row]").inner_text()
            assert "ready" in txt and "Certificate (pinned)" in txt, txt
            assert TOKEN not in await pg.content() and "9f1c2b7e" not in await pg.content(), "the token never reaches the page"
            await pg.select_option("#ha-kind", "gitea")
            await pg.locator("[data-ha-row]").scroll_into_view_if_needed()
            await pg.screenshot(path=S + tag + "-trusted.png")
            await ctx.close()
        await b.close()
        assert not errs, errs
    print("httpapis ok")

asyncio.run(main())
