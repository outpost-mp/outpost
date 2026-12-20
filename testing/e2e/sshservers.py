# SSH servers: add one in Settings -> API keys -> SSH servers (a pretend SSH server from testing/e2e/sshstub runs
# beside this script), compare and trust its host key, test the sign-in, then run a command on it from a chat with
# the typed /ssh command. The private key never reaches the page. Run after `sh testing/e2e/run.sh up`; needs `go`.
import asyncio, os, subprocess
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/sshservers/"
os.makedirs(S, exist_ok=True)
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

async def login(pg):
    await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]"); await pg.wait_for_selector("#side-tasks"); await pg.wait_for_timeout(1200)

async def main():
    exe = E + "sshstub"
    subprocess.run(["go", "build", "-tags", "e2e", "-o", exe, "./testing/e2e/sshstub"], cwd=ROOT, check=True)
    stub = subprocess.Popen([exe], stdout=subprocess.PIPE, text=True)
    try:
        port, fp = stub.stdout.readline().split()
        async with async_playwright() as p:
            b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
            errs = []
            for scheme, vw, vh, tag in (("light", 1440, 900, "desktop-light"), ("dark", 1440, 900, "desktop-dark"), ("dark", 390, 844, "phone")):
                ctx = await b.new_context(ignore_https_errors=True, viewport={"width": vw, "height": vh}, color_scheme=scheme, device_scale_factor=2)
                pg = await ctx.new_page()
                pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
                await login(pg)
                # remove leftovers of an earlier run
                for s in await pg.evaluate("fetch('/api/ssh-servers').then(r=>r.json())"):
                    await pg.evaluate("id=>fetch('/api/ssh-servers/'+id,{method:'DELETE'})", s["id"])
                await pg.goto(U + "/#/settings"); await pg.wait_for_selector("#set-q"); await pg.wait_for_timeout(500)
                await pg.locator("#set-nav a[data-sec=conn]").click(); await pg.click("#ss-card details.cn-add > summary"); await pg.wait_for_selector("#ss-add")
                await pg.fill("#ss-name", "nas"); await pg.fill("#ss-host", "127.0.0.1"); await pg.fill("#ss-user", "admin"); await pg.fill("#ss-port", port)
                await pg.click("#ss-add"); await pg.wait_for_selector("[data-ss-act=trust]")
                row = pg.locator("[data-ss-row]")
                assert "host key not trusted yet" in await row.inner_text(), "a new server starts untrusted"
                assert fp in await row.inner_text(), "the fingerprint the server showed is on the page"
                assert await pg.locator("[data-ss-act=test]").count() == 0, "no test before the key is trusted"
                await pg.locator("#ss-card").scroll_into_view_if_needed()
                await pg.screenshot(path=S + tag + "-untrusted.png")
                # nothing runs before the key is trusted
                r = await pg.evaluate("fetch('/api/ssh-servers/nas/run',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({command:'id'})}).then(r=>r.status)")
                assert r == 400, r
                await pg.click("[data-ss-act=trust]"); await pg.wait_for_selector("[data-ss-act=test]")
                await pg.click("[data-ss-act=test]"); await pg.wait_for_timeout(1500)
                text = await row.inner_text()
                assert "ready" in text and "Host key (pinned)" in text and "ssh-ed25519" in text, text
                box, card = await pg.locator("[data-ss-act=remove]").bounding_box(), await row.bounding_box()
                assert box["x"] + box["width"] <= card["x"] + card["width"] + 1, "the Remove button stays inside the card"
                html = await pg.content()
                assert "PRIVATE KEY" not in html and "key_enc" not in html, "the private key never reaches the page"
                await pg.locator("#ss-card").scroll_into_view_if_needed()
                await pg.screenshot(path=S + tag + "-ready.png")
                # a typed /ssh in a chat runs at once and shows what the server printed
                await pg.goto(U + "/"); await pg.wait_for_selector("#chat-text"); await pg.wait_for_timeout(500)
                await pg.fill("#chat-text", "/ssh nas uptime"); await pg.keyboard.press("Enter")
                await pg.get_by_text("stub ran: uptime").first.wait_for(timeout=15000)
                await pg.screenshot(path=S + tag + "-chat.png")
                await ctx.close()
            await b.close()
            assert not errs, errs
    finally:
        stub.terminate()
    print("sshservers ok")

asyncio.run(main())
