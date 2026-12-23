# Nodes → Add node → Windows: the command is a PowerShell paste that ClickFix filters (uBlock Origin) do not flag
# (no powershell.exe prefix, -ExecutionPolicy Bypass, iex, DownloadString), Copy puts exactly it on the clipboard,
# and Other ways offers Download links that serve the program under its usual file name. Light, dark and phone.
# Shots in $OUTPOST_E2E_DIR/shots/addnode/.
import asyncio, json, os, re
from playwright.async_api import async_playwright
from pwlaunch import launch, grant_clipboard
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/addnode/"
os.makedirs(S, exist_ok=True)
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
FLAGGED = re.compile(r"(^|\\)powershell(\.exe)?\b|\biex\b|Invoke-Expression|DownloadString|-e(xecution)?p(olicy)? b|-NoP\b|Invoke-WebRequest", re.I | re.M)

def check(c, msg):
    if not c: raise SystemExit("FAIL: " + msg)

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None)
        for scheme, vp in [("light", {"width": 1280, "height": 900}), ("dark", {"width": 1280, "height": 900}), ("phone", {"width": 390, "height": 844})]:
            ctx = await b.new_context(viewport=vp, ignore_https_errors=True)
            await grant_clipboard(ctx)
            await ctx.add_init_script("localStorage.setItem('outpost.theme','%s')" % ("light" if scheme == "phone" else scheme))
            await ctx.request.post(U + "/api/login", data=json.dumps({"password": pw}), headers={"content-type": "application/json"})
            pg = await ctx.new_page()
            await pg.goto(U + "/#/nodes"); await pg.wait_for_timeout(1200)
            await pg.click("#btn-add")
            await pg.wait_for_function("() => document.getElementById('cmd-curlwin').textContent.length > 100")
            await pg.click("[data-addos=win]")
            cmd = await pg.inner_text("#cmd-curlwin")
            check(cmd.startswith("& {"), "Windows command is a PowerShell block: " + cmd[:40])
            check(not FLAGGED.search(cmd), "Windows command has a ClickFix shape: " + str(FLAGGED.search(cmd)))
            check("Command Prompt" not in await pg.inner_text("#add-win"), "label still offers Command Prompt")
            unix = await pg.inner_text("#cmd-curl")
            check(not re.match(r"curl -s\b", unix), "Linux command starts curl -s, which the filter flags with | sh")
            await pg.click("[data-copy=cmd-curlwin]")
            got = await pg.evaluate("navigator.clipboard.readText()")
            check(got.strip() == cmd.strip(), "Copy put something else on the clipboard")
            await pg.screenshot(path=S + "windows-" + scheme + ".png")
            await pg.click("#modal-add details summary")
            await pg.wait_for_timeout(200)
            plats = await pg.evaluate("addToken.platforms || []")
            a = pg.locator("#dl-win")
            if "windows-amd64" in plats:
                check(await a.is_visible(), "Download link hidden though the Windows program is on the controller")
                r = await ctx.request.get(U + await a.get_attribute("href"))
                check(r.status == 200, "download %d" % r.status)
                check('filename="outpost-windows-amd64.exe"' in r.headers.get("content-disposition", ""), "file name " + r.headers.get("content-disposition", ""))
            else:
                check(not await a.is_visible(), "Download link shown with no Windows program on the controller")
            await pg.locator("#dl-win").scroll_into_view_if_needed() if "windows-amd64" in plats else None
            await pg.screenshot(path=S + "other-ways-" + scheme + ".png")
            await ctx.close()
        await b.close()
    print("addnode ok")

asyncio.run(main())
