# Models page: the Last used column, the File warning fold of a model whose file is not a GGUF (the rig's
# stub files), Only load manually in a row's menu, and the cluster-wide Clean up… dialog (nothing is unused on a fresh rig, so it says so).
import asyncio, os
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/modelcleanup/"
os.makedirs(S, exist_ok=True)
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 1000})
        pg = await ctx.new_page()
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/")
        await pg.fill("#pw", pw); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#tile-nodes, #side-tasks"); await pg.wait_for_timeout(1000)
        await pg.goto(U + "/#/models"); await pg.wait_for_selector("#models-list table")
        await pg.wait_for_selector("#models-list th >> text=Last used")
        # The loaded test model reads "now" once the node's heartbeat names it.
        for _ in range(40):
            if "now" in await pg.inner_text("#models-list td.mlu >> nth=0") or "now" in await pg.inner_text("#models-list"):
                break
            await pg.wait_for_timeout(500)
        cells = await pg.locator("#models-list td.mlu").all_inner_texts()
        assert any(c.startswith("now") for c in cells), cells
        # The library sorts by a column, searches, and says so when nothing matches; the storage box is above it.
        await pg.wait_for_selector("#models-storage >> text=Controller disk")
        await pg.click("#models-list [data-lib-sort=size]")
        assert await pg.get_attribute("#models-list th[aria-sort=descending] button", "data-lib-sort") == "size"
        await pg.fill("#lib-search", "no-such-model"); await pg.wait_for_selector("#models-list >> text=No model in the library matches")
        await pg.fill("#lib-search", ""); await pg.wait_for_selector("#models-list table")
        # Stub model files are not GGUFs: the background check flags them without stopping the model.
        await pg.wait_for_selector("details.chk summary", timeout=20000)
        await pg.click("details.chk summary >> nth=0")
        assert "GGUF header" in await pg.inner_text("details.chk[open] .holders-list")
        await pg.screenshot(path=S + "library.png")
        # Only load manually: off for this model, turned on from its ⋯ menu; Auto then says why it does not answer.
        await pg.click("#models-list details.menu summary >> nth=0")
        box = pg.locator("#models-list [data-manual]").first
        assert not await box.is_checked()
        await box.check()
        await pg.wait_for_selector("#models-list .mtag >> text=Manual")
        assert await pg.locator("#models-list [data-manual]").first.is_checked()
        await pg.screenshot(path=S + "manual.png")
        said = await pg.evaluate("""async () => {
          const j = (o) => ({ method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(o) });
          const id = (await (await fetch('/api/chats', j({ text: 'hello', node: 'auto' }))).json()).id;
          for (let i = 0; i < 40; i++) {
            const c = await (await fetch('/api/chats/' + id)).json(), m = (c.messages || []).at(-1);
            if (!c.busy && m && m.role === 'assistant') return m.error || m.text;
            await new Promise((r) => setTimeout(r, 250));
          }
          return 'no answer';
        }""")
        assert "Only load manually" in said, said
        await pg.locator("#models-list [data-manual]").first.uncheck()
        await pg.wait_for_selector("#models-list .mtag >> text=Manual", state="detached")
        await pg.keyboard.press("Escape")
        # Clean up…
        await pg.click("#clean-all-open")
        await pg.wait_for_selector("#clean-all-list >> text=Nothing has gone unused")
        assert await pg.is_disabled("#clean-all-go")
        await pg.select_option("#clean-all-days", "7")
        await pg.wait_for_selector("#clean-all-list >> text=unused for 7 days")
        await pg.screenshot(path=S + "dialog.png")
        await b.close()
        assert not errs, errs
    print("modelcleanup ok")

asyncio.run(main())
