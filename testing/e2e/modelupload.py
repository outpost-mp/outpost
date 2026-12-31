# Models page: upload a GGUF through the page (chunked), and download one from a web address (local, allowed by the checkbox).
import asyncio, os, subprocess, sys, tempfile, time
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/modelupload/"
os.makedirs(S, exist_ok=True)
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

def fake(path, n):
    with open(path, "wb") as f:
        f.write(b"GGUF" + os.urandom(n - 4))

async def ready(pg, name):  # this model, not some other one in the list
    st = None
    for _ in range(60):
        r = await pg.evaluate("fetch('/api/models').then(r => r.json())")
        st = next((m["status"] for m in (r.get("models") if isinstance(r, dict) else r) if m["name"] == name), None)
        if st in ("ready", "failed"): break
        await pg.wait_for_timeout(500)
    assert st == "ready", f"{name} is {st}"

async def main():
    tmp = tempfile.mkdtemp()
    fake(tmp + "/uploaded-test.gguf", 3 << 20)
    www = tempfile.mkdtemp()
    fake(www + "/from-url-test.gguf", 2 << 20)
    srv = subprocess.Popen([sys.executable, "-m", "http.server", "18791", "--bind", "127.0.0.1", "--directory", www], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    time.sleep(1)
    try:
        async with async_playwright() as p:
            b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
            errs = []
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 1000}, color_scheme="light", device_scale_factor=2)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            await pg.goto(U + "/")
            await pg.fill("#pw", pw); await pg.click("button[type=submit]")
            await pg.wait_for_selector("#tile-nodes, #side-tasks"); await pg.wait_for_timeout(1200)
            await pg.goto(U + "/#/models"); await pg.wait_for_selector("#up-files", state="attached")
            # Add a model is one section with four tabs: ＋ Add model in the heading jumps to it, and only the chosen way is drawn
            await pg.click("#model-add-btn"); await pg.wait_for_timeout(700)
            assert await pg.locator("#model-add").is_visible() and await pg.locator("#cat-search").is_visible(), "Add model shows the suggested models"
            assert await pg.evaluate("document.activeElement.id") == "cat-search", "the cursor is in the catalog search"
            assert not await pg.locator("#hf-repo").is_visible() and not await pg.locator("#up-files").is_visible(), "the other ways are folded away"
            await pg.click("#madd-t-hf")
            assert await pg.locator("#hf-repo").is_visible() and not await pg.locator("#cat-search").is_visible(), "the Hugging Face tab"
            assert await pg.get_attribute("#madd-t-hf", "aria-selected") == "true"
            # Upload
            await pg.click("#madd-t-up")
            await pg.set_input_files("#up-files", tmp + "/uploaded-test.gguf")
            await pg.click("#up-start")
            await pg.wait_for_selector("#up-status >> text=Uploaded uploaded-test", timeout=60000)
            await pg.wait_for_selector("#models-list >> text=Uploaded", timeout=20000)
            await ready(pg, "uploaded-test")
            await pg.locator("#up-status").scroll_into_view_if_needed()
            await pg.screenshot(path=S + "upload-light.png")
            # A file that is not a GGUF is refused by the controller after upload
            open(tmp + "/bad.gguf", "wb").write(b"not a model" * 100)
            await pg.set_input_files("#up-files", tmp + "/bad.gguf"); await pg.click("#up-start")
            await pg.wait_for_selector("#up-status >> text=not a GGUF", timeout=20000)
            names = [m["name"] for m in (await pg.evaluate("fetch('/api/models').then(r => r.json())"))["models"]]
            assert "bad" not in names, "a refused file must not stay in the library"
            # From a web address
            await pg.click("#madd-t-url")
            assert not await pg.locator("#up-status").is_visible(), "one way at a time"
            await pg.fill("#url-link", "http://127.0.0.1:18791/from-url-test.gguf"); await pg.click("#url-check")
            await pg.wait_for_selector("#url-result .error-msg")
            assert "local network" in await pg.inner_text("#url-result"), "loopback refused until allowed"
            await pg.check("#url-local"); await pg.click("#url-check")
            await pg.wait_for_selector("#url-go"); await pg.screenshot(path=S + "url-light.png")
            await pg.click("#url-go")
            await pg.wait_for_selector("#models-list >> text=From URL", timeout=20000)
            await ready(pg, "from-url-test")
            assert "failed" not in (await pg.inner_text("#models-list")).lower(), await pg.inner_text("#models-list")
            await pg.screenshot(path=S + "library-light.png")
            # A GGUF copied into the controller's models folder by hand is found and can be added (pinned)
            os.makedirs(E + "ctl/models/strayrig", exist_ok=True)
            fake(E + "ctl/models/strayrig/strayrig-Q4.gguf", 1 << 20)
            await pg.reload(); await pg.wait_for_selector("#found-models >> text=strayrig", timeout=20000)
            await pg.screenshot(path=S + "found-light.png")
            await pg.click("#found-models [data-act=model-adopt]")
            for _ in range(60):
                t = await pg.inner_text("#models-list")
                if "strayrig" in t and "Pinned" in t and "checking files" not in t: break
                await pg.wait_for_timeout(500)
            assert "Pinned" in await pg.inner_text("#models-list"), "adopted model is pinned"
            
            # Test case collision rejection
            case_collision_dir = tempfile.mkdtemp()
            fake(case_collision_dir + "/TestModel.gguf", 1 << 20)
            fake(case_collision_dir + "/testmodel.gguf", 1 << 20)
            model_json_content = '{"name": "case-collision-test", "files": ["TestModel.gguf", "testmodel.gguf"]}'
            with open(case_collision_dir + "/model.json", "w") as f:
                f.write(model_json_content)
            
            # Upload the case-colliding model
            await pg.click("#madd-t-up")
            await pg.set_input_files("#up-files", case_collision_dir + "/TestModel.gguf")
            await pg.click("#up-start")
            # Wait for error response
            await pg.wait_for_selector("#up-status >> text=case-colliding", timeout=20000)
            
            # Verify the error message is present
            error_text = await pg.inner_text("#up-status")
            assert "case-colliding" in error_text.lower() or "capitalization" in error_text.lower(), f"Expected case-colliding error, got: {error_text}"
            
            for n in ("uploaded-test", "from-url-test", "strayrig"):
                await pg.evaluate("n => fetch('/api/models/' + n, {method: 'DELETE'})", n)
            assert not errs, errs
            await b.close()
        print("modelupload ok")
    finally:
        srv.kill()
asyncio.run(main())
