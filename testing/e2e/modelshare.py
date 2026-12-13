# Settings → Models → Model folders on the network: add a folder (a local temp folder standing in for a mounted
# share), see its models under Found on a disk, add one to the library (no copy), turn on Add new models.
import asyncio, os, shutil, tempfile
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/modelshare/"
os.makedirs(S, exist_ok=True)
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

def fake(path, n):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "wb") as f:
        f.write(b"GGUF" + os.urandom(n - 4))

async def shot(ctx_args, p, b, name, url, sel):
    ctx = await b.new_context(ignore_https_errors=True, **ctx_args)
    pg = await ctx.new_page()
    await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]")
    await pg.wait_for_selector("#tile-nodes, #side-tasks"); await pg.goto(U + url)
    await pg.wait_for_selector(sel, state="attached"); await pg.wait_for_timeout(1500)
    if "settings" in url:
        await pg.evaluate("document.querySelector('#set-nav a[data-sec=model]').click()"); await pg.wait_for_timeout(600)
    await pg.locator(sel).scroll_into_view_if_needed()
    await pg.screenshot(path=S + name)
    await ctx.close()

async def main():
    share = tempfile.mkdtemp(prefix="nas-")
    fake(share + "/qwen/Share-Qwen-Q4_K_M.gguf", 3 << 20)
    fake(share + "/gemma/Share-Gemma-Q4_K_M.gguf", 2 << 20)
    fake(share + "/gemma/mmproj-F16.gguf", 1 << 20)
    try:
        async with async_playwright() as p:
            b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
            errs = []
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 1000}, color_scheme="light", device_scale_factor=2)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            await pg.goto(U + "/")
            await pg.fill("#pw", pw); await pg.click("button[type=submit]")
            await pg.wait_for_selector("#tile-nodes, #side-tasks"); await pg.wait_for_timeout(1000)
            await pg.goto(U + "/#/settings"); await pg.wait_for_selector("#set-share-add", state="attached")
            await pg.evaluate("document.querySelector('#set-nav a[data-sec=model]').click()"); await pg.wait_for_timeout(500)
            await pg.locator("#set-share-add").scroll_into_view_if_needed()
            await pg.fill("#set-share-path", "relative/path"); await pg.click("#set-share-add")
            await pg.wait_for_selector("#toast >> text=full path")
            await pg.fill("#set-share-path", share); await pg.fill("#set-share-name", "NAS"); await pg.click("#set-share-add")
            await pg.wait_for_selector("#set-shares >> text=NAS")
            for _ in range(40):
                if "Reachable" in await pg.inner_text("#set-shares"): break
                await pg.click("#set-share-rescan"); await pg.wait_for_timeout(500)
            assert "2 models" in await pg.inner_text("#set-shares"), await pg.inner_text("#set-shares")
            await pg.locator("#set-shares").scroll_into_view_if_needed(); await pg.screenshot(path=S + "settings-light.png")
            await pg.goto(U + "/#/models"); await pg.wait_for_selector("#found-models >> text=In network folder NAS", timeout=20000)
            await pg.click("#found-models tr:has-text('share-qwen') >> text=Add to library")
            await pg.wait_for_selector("#models-list >> text=Network folder", timeout=20000)
            for _ in range(60):
                t = await pg.inner_text("#models-list")
                if "share-qwen" in t and "checking" not in t.lower(): break
                await pg.wait_for_timeout(500)
            t = await pg.inner_text("#models-list")
            assert "failed" not in t.lower(), t
            assert not os.path.exists(E + "ctl/models/share-qwen-q4_k_m/Share-Qwen-Q4_K_M.gguf"), "copied to the controller"
            await pg.locator("#found-models").scroll_into_view_if_needed(); await pg.screenshot(path=S + "models-light.png", full_page=False)
            # Add new models: the second model joins by itself
            await pg.goto(U + "/#/settings"); await pg.wait_for_selector("[data-share-auto]", state="attached")
            await pg.evaluate("document.querySelector('#set-nav a[data-sec=model]').click()"); await pg.wait_for_timeout(500)
            await pg.check("[data-share-auto]")
            for _ in range(60):
                await pg.goto(U + "/#/models"); await pg.wait_for_timeout(700)
                if "share-gemma" in await pg.inner_text("#models-list"): break
            assert "share-gemma" in await pg.inner_text("#models-list"), "auto-add"
            assert not errs, errs
            await ctx.close()
            for name, args in [("settings-dark.png", dict(viewport={"width": 1280, "height": 1000}, color_scheme="dark", device_scale_factor=2)),
                               ("settings-phone.png", dict(viewport={"width": 390, "height": 844}, color_scheme="light", device_scale_factor=2))]:
                await shot(args, p, b, name, "/#/settings", "#set-shares")
            for name, args in [("models-dark.png", dict(viewport={"width": 1280, "height": 1000}, color_scheme="dark", device_scale_factor=2)),
                               ("models-phone.png", dict(viewport={"width": 390, "height": 844}, color_scheme="dark", device_scale_factor=2))]:
                await shot(args, p, b, name, "/#/models", "#models-list")
            await b.close()
    finally:
        shutil.rmtree(share, ignore_errors=True)
    print("modelshare OK")

asyncio.run(main())
