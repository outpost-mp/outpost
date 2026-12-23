# File viewer (web/fileview.js): a picture thumbnail or a data-view link opens over the page
# instead of in a new tab. Checks pictures, CSV as a table, JSON laid out, plain text, the
# ← / → keys, Esc, that a PDF link and a Ctrl-click keep their own behaviour, and that a
# file over 2 MB is cut. Files are served through Playwright routes on the rig's own origin.
#   python3 testing/e2e/fileview.py          # light, dark and phone screenshots in shots/fileview/
import asyncio, json, os, struct, zlib
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/fileview/"
os.makedirs(S, exist_ok=True)
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

def png(w, h, rgb):
    raw = b"".join(b"\x00" + bytes(rgb) * w for _ in range(h))
    chunk = lambda t, d: struct.pack(">I", len(d)) + t + d + struct.pack(">I", zlib.crc32(t + d) & 0xffffffff)
    return b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 2, 0, 0, 0)) + chunk(b"IDAT", zlib.compress(raw)) + chunk(b"IEND", b"")

CSV = "node,cores,ram_gb,gpu\n" + "\n".join(f"node{i:02d}.example.local,{8 + i},{16 * (1 + i % 4)},\"{'RTX 2080, 8 GB' if i % 3 == 0 else 'none'}\"" for i in range(1, 15)) + "\n"
JSN = json.dumps({"model": "qwen3-8b", "nodes": [{"name": "node01", "tok_s": 31.2}, {"name": "node02", "tok_s": 12.8}], "ok": True})
TXT = "\n".join(f"2026-12-11 20:{i:02d}:00 node01 loaded qwen3-8b in {3 + i % 5}.2 s" for i in range(40))
FILES = {
    "shot-a.png": ("image/png", png(1200, 700, (40, 90, 160))),
    "shot-b.png": ("image/png", png(500, 900, (160, 70, 40))),
    "nodes.csv": ("text/csv", CSV.encode()),
    "speeds.json": ("application/json", JSN.encode()),
    "load.log": ("text/plain", TXT.encode()),
    "big.txt": ("text/plain", b"x" * (3 * 1024 * 1024)),
    "manual.pdf": ("application/pdf", b"%PDF-1.4\n"),
}

PAGE = """() => {
  const m = [...document.querySelectorAll('main')].find((x) => x.offsetParent !== null) || document.body;
  const d = document.createElement('div');
  d.id = 'fv-test';
  d.innerHTML = `<h3>Files</h3>
    <a id="t-a" href="/fvtest/shot-a.png" target="_blank" rel="noopener"><img src="/fvtest/shot-a.png" alt="first" width="120"></a>
    <a id="t-b" href="/fvtest/shot-b.png" target="_blank" rel="noopener"><img src="/fvtest/shot-b.png" alt="second" width="60"></a>
    <p><a id="t-csv" href="/fvtest/nodes.csv" download="nodes.csv" data-view>nodes.csv</a> ·
    <a id="t-json" href="/fvtest/speeds.json" data-view>speeds.json</a> ·
    <a id="t-log" href="/fvtest/load.log" data-view>load.log</a> ·
    <a id="t-big" href="/fvtest/big.txt" data-view>big.txt</a> ·
    <a id="t-pdf" href="/fvtest/manual.pdf" download data-view>manual.pdf</a></p>`;
  m.prepend(d);
}"""

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        for scheme, vp in [("light", {"width": 1440, "height": 900}), ("dark", {"width": 1440, "height": 900}), ("phone", {"width": 390, "height": 844})]:
            ctx = await b.new_context(ignore_https_errors=True, viewport=vp, color_scheme="light" if scheme == "light" else "dark", device_scale_factor=2 if scheme == "phone" else 1, accept_downloads=True)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            async def serve(route):
                ct, body = FILES[route.request.url.rsplit("/", 1)[1]]
                await route.fulfill(status=200, content_type=ct, body=body)
            await pg.route("**/fvtest/*", serve)
            await pg.goto(U + "/")
            await pg.fill("#pw", pw); await pg.click("button[type=submit]")
            await pg.wait_for_selector("#tile-nodes, #side-tasks"); await pg.wait_for_timeout(1500)
            await pg.evaluate(PAGE)
            n_pages = len(ctx.pages)

            # A thumbnail opens the picture in the viewer, not a tab.
            await pg.click("#t-a")
            await pg.wait_for_selector("#fileview .fv-stage img")
            assert len(ctx.pages) == n_pages, "no new tab"
            assert await pg.inner_text("#fileview .fv-n") == "1 of 6", await pg.inner_text("#fileview .fv-n")
            assert await pg.inner_text("#fileview .fv-name") == "shot-a.png"
            await pg.wait_for_timeout(300)
            await pg.screenshot(path=S + f"image-{scheme}.png")

            # → steps to the next picture, then to the CSV table.
            await pg.keyboard.press("ArrowRight")
            assert "shot-b.png" in await pg.get_attribute("#fileview .fv-stage img", "src")
            await pg.keyboard.press("ArrowRight")
            await pg.wait_for_selector("#fileview .fv-table table")
            assert await pg.locator("#fileview .fv-table tbody tr").count() == 14
            assert (await pg.text_content("#fileview .fv-table th >> nth=3")) == "gpu", await pg.text_content("#fileview .fv-table thead")
            assert "RTX 2080, 8 GB" in await pg.inner_text("#fileview .fv-table tbody")
            await pg.screenshot(path=S + f"csv-{scheme}.png")

            # JSON is laid out with two-space indents.
            await pg.keyboard.press("ArrowRight")
            await pg.wait_for_selector("#fileview pre.fv-code")
            code = await pg.inner_text("#fileview pre.fv-code")
            assert '  "nodes": [' in code, code
            await pg.screenshot(path=S + f"json-{scheme}.png")

            # Plain text with line numbers.
            await pg.keyboard.press("ArrowRight")
            await pg.wait_for_function("() => document.querySelector('#fileview .fv-name').textContent === 'load.log'")
            await pg.wait_for_selector("#fileview pre.fv-code .ln")
            assert await pg.locator("#fileview pre.fv-code .ln").count() == 40
            await pg.screenshot(path=S + f"text-{scheme}.png")

            # A big file is cut at 2 MB with a note.
            await pg.keyboard.press("ArrowRight")
            await pg.wait_for_selector("#fileview .fv-page .hint")
            assert "Download the file for the rest" in await pg.inner_text("#fileview .fv-page .hint")

            # → wraps to the first file; ← goes back.
            await pg.keyboard.press("ArrowRight")
            assert await pg.inner_text("#fileview .fv-name") == "shot-a.png"
            await pg.keyboard.press("ArrowLeft")
            assert await pg.inner_text("#fileview .fv-name") == "big.txt"

            # Download names the file; Esc closes; a backdrop click closes.
            assert await pg.get_attribute("#fileview .fv-dl", "download") == "big.txt"
            await pg.keyboard.press("Escape")
            assert await pg.locator("#fileview").count() == 0
            await pg.click("#t-csv"); await pg.wait_for_selector("#fileview .fv-table")
            await pg.mouse.click(vp["width"] - 10, vp["height"] - 6) if scheme != "phone" else await pg.click("#fileview .fv-x")
            assert await pg.locator("#fileview").count() == 0, "backdrop click closes"

            # A PDF keeps its own behaviour (a download), not the viewer.
            async with pg.expect_download() as dl:
                await pg.click("#t-pdf")
            assert (await dl.value).suggested_filename.endswith(".pdf")
            assert await pg.locator("#fileview").count() == 0

            # Ctrl-click still opens a browser tab.
            if scheme == "light":
                async with ctx.expect_page() as np:
                    await pg.click("#t-a", modifiers=["Control"])
                await (await np.value).close()
                assert await pg.locator("#fileview").count() == 0
            await ctx.close()
        await b.close()
        assert not errs, errs
        print("fileview ok")

asyncio.run(main())
