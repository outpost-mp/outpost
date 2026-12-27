# What a check of the fixes behind the again_*.py scripts found: faults that were beside them or came with them. Each check
# says what the person saw. Nothing here changes the rig.
import asyncio, os, re, sys
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"

async def until(pg, expr, ms=10000):
    for _ in range(ms // 100):
        if await pg.evaluate(expr):
            return
        await pg.wait_for_timeout(100)
    raise AssertionError("timed out: " + expr)

async def ask_name(pg):
    # Delete the group “Done? Not yet”: the question broke off inside the name, as it did for names in straight quotes.
    asks = ("Delete the group “Done? Not yet”?", "Drop your changes to “Which port? 8080”?", 'Remove the server "Up? Yes"?')
    for q in asks:
        await pg.evaluate("(q) => { askConfirm(q + ' The rest follows.'); }", q)
        await until(pg, "!$('modal-ask').classList.contains('hidden')"); t = await pg.inner_text("#modal-ask h3"); await pg.evaluate("askFinish(false)")
        assert t == q, f"the title is {t!r}"

async def thousands(pg):
    # A storage limit of "1,000" was saved as 1 GB, and Outpost then removes old models to keep to it.
    await pg.evaluate("location.hash = '#/nodes'"); await until(pg, "page === 'nodes' && !!document.querySelector('#nodes .nv-row')")
    sent = []
    async def hold(r):
        if r.request.method == "GET": await r.fallback(); return
        sent.append(r.request.post_data_json); await r.fulfill(status=200, content_type="application/json", body='{"ok":true}')
    await pg.route("**/api/nodes/**", hold)
    await pg.evaluate("openNodeSettings(state.nodes[0].id)"); box = "#modal-nset [data-storage-limit]"; await pg.wait_for_selector(box)
    for typed, want in (("1,000", 1000), ("1,500.5", 1500.5), ("8,5", 8.5), ("200", 200)):
        sent.clear(); await pg.fill(box, typed); await pg.press(box, "Tab"); await pg.wait_for_timeout(300)
        assert [s.get("storage_limit_gb") for s in sent] == [want], f"{typed} typed in the details: {sent}"
        got = await pg.evaluate("(v) => NKSET.usage.body(v).storage_limit_gb", typed)
        assert got == want, f"{typed} typed for several nodes: {got}"
    await pg.evaluate("closeModal('modal-nset')")

async def big_file(pg):
    # A file over 1 MB that Run command brought back was downloaded as an empty file.
    node = await pg.evaluate("state.nodes.find((n) => n.online && n.exec_enabled).id")
    job = await pg.evaluate("""(n) => post(`/api/nodes/${n}/jobs`, { command: "mkdir out; head -c 3000000 /dev/zero > 'out/big #1.bin'; echo small > out/small.txt", collect: 'out/*', timeout_s: 60 }).then((r) => r.job_id)""", node)
    await pg.evaluate("(id) => openJob(id)", job); await until(pg, "document.querySelectorAll('#job-files a').length === 2", 30000)
    for name, size in (("big #1.bin", 3000000), ("small.txt", 6), ("big #1.bin", 3000000)):
        async with pg.expect_download() as d: await pg.click(f"#job-files a >> text={name}")
        f = await d.value; got = os.path.getsize(await f.path())
        assert (f.suggested_filename, got) == (name, size), f"{name}: {f.suggested_filename}, {got} bytes"
    left = await pg.evaluate("(id) => api('/api/jobs/' + id).then((j) => [j.files_state, !!j.cleaned])", job)
    assert left == ["here", True], f"the node still has the job's folder: {left}"
    # When it is gone the reason is shown; the browser itself says only that a download failed.
    await pg.route(re.compile("/file.*check=1"), lambda r: r.fulfill(status=410, content_type="application/json", body='{"error":"the file was deleted"}'))
    await pg.click("#job-files a >> text=big #1.bin"); await until(pg, "document.body.innerText.includes('The file was deleted')")
    await pg.evaluate("closeModal('modal-job')")

STEPS = [ask_name, thousands, big_file]

async def main():
    bad = []
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None, args=["--no-sandbox"])
        pg = await (await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 860})).new_page()
        errs = []; pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text"); await until(pg, "!!state && !!me.id")
        for step in STEPS:
            if sys.argv[1:] and step.__name__ not in sys.argv[1:]: continue
            try: await step(pg)
            except Exception as e: bad.append(step.__name__); print("FAIL", step.__name__ + ":", str(e)[:400])
            await pg.unroute_all(behavior="ignoreErrors")
        await b.close()
    assert not bad and not errs, (bad, errs)
    print("again_rest ok")

if __name__ == "__main__":
    asyncio.run(main())
