# The whole window takes files while Artifacts shows (needs `run.sh up` first; set OUTPOST_E2E_DIR).
# An empty list: a drop anywhere starts a folder called Documents. An open folder: a drop anywhere adds to it.
# With folders but none open: nothing is uploaded and a toast says to open one. It deletes the rig's Artifacts folders first.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
DROP = """(name) => { const dt = new DataTransfer(); dt.items.add(new File(['hello world, a short note'], name, { type: 'text/plain' }));
  for (const t of ['dragenter', 'dragover', 'drop']) window.dispatchEvent(new DragEvent(t, { bubbles: true, cancelable: true, dataTransfer: dt })); }"""

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None, args=["--no-sandbox"])
        pg = await b.new_page(ignore_https_errors=True, viewport={"width": 1360, "height": 900})
        errors = []; pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text")
        # start from an empty list: delete the folders earlier scripts left
        await pg.evaluate("""async () => { const l = await (await fetch('/api/stash', {credentials: 'same-origin'})).json();
          for (const s of (Array.isArray(l) ? l : (l.stashes || []))) await fetch('/api/stash/' + s.id, {method: 'DELETE', credentials: 'same-origin'}); }""")
        await pg.goto(U + "/#/artifacts"); await pg.wait_for_selector("text=Drop files anywhere on this page to start")
        await pg.evaluate(DROP, "first.txt")
        await pg.wait_for_selector("text=first.txt", timeout=15000)
        assert "/#/artifacts/" in pg.url, pg.url
        # a second drop on the open folder adds to it
        await pg.evaluate(DROP, "second.txt")
        await pg.wait_for_selector("text=second.txt", timeout=15000)
        # back on the list there is one folder now: a drop is refused with a hint
        await pg.goto(U + "/#/artifacts"); await pg.wait_for_selector(".sh-row")
        await pg.evaluate(DROP, "third.txt")
        await pg.wait_for_selector("text=Open a folder first")
        assert errors == [], errors
        print("stashdrop ok")
        await b.close()
asyncio.run(main())
