# Web UI fixes from the line-by-line review (docs/roadmap/review-fixes-web-ui.md): the "/" list a second time,
# a key box with its own Save stays out of the Settings save bar, the leave prompt closed by its backdrop,
# Back + Discard draws the page in the address bar, and a repository typed in a project's Settings is connected
# by Save too (Save used to drop it), with a failure said and kept.
import asyncio, os, shutil, subprocess
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
POST = "(a) => fetch(a[0], {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(a[1] || {})}).then(r => r.json())"

async def until(pg, expr, ms=8000):
    for _ in range(ms // 100):
        if await pg.evaluate(expr):
            return
        await pg.wait_for_timeout(100)
    raise AssertionError("timed out: " + expr)

SHOWN = "(() => { const s = [...document.querySelectorAll('section[data-page]')].find((x) => !x.classList.contains('hidden')); return s && s.dataset.page; })()"

def repository():
    """A repository in a folder (the rig allows one, OUTPOST_TEST_LOCAL_GIT)."""
    top = os.path.abspath(E + "webfixes-git"); shutil.rmtree(top, ignore_errors=True); seed = top + "/seed"; os.makedirs(seed)
    env = {**os.environ, "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"}
    for where, args in ((seed, ["init", "-q", "-b", "main"]), (seed, ["add", "-A"]), (seed, ["commit", "-q", "-m", "init"]), (top, ["clone", "-q", "--bare", seed, top + "/remote.git"])):
        if args[0] == "add":
            with open(seed + "/readme.txt", "w") as f: f.write("hello\n")
        subprocess.run(["git", "-c", "user.name=t", "-c", "user.email=t@example.local", "-c", "safe.directory=*", *args], cwd=where, env=env, check=True)
    return top + "/remote.git"

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None, args=["--no-sandbox"])
        pg = await (await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 860})).new_page()
        errs = []; pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text")

        # The "/" list is drawn again after it was closed with the same rows.
        await pg.focus("#chat-text"); await pg.keyboard.type("/")
        n = await pg.locator(".cmd-opt").count(); assert n >= 2
        await pg.keyboard.press("Escape"); await pg.fill("#chat-text", ""); await pg.keyboard.type("/")
        assert await pg.locator(".cmd-opt").count() >= 2, "the / list is empty the second time"
        await pg.keyboard.press("Escape"); await pg.fill("#chat-text", "")

        # Settings: the API key box has its own Save and must not raise the save bar.
        await pg.goto(U + "/#/settings"); await pg.wait_for_selector("#set-nav")
        await pg.click("#set-nav a[data-sec=keys]"); await pg.wait_for_selector("#set-key", state="visible")
        await pg.fill("#set-key", "sk-ant-test"); await pg.wait_for_timeout(300)
        assert await pg.locator(".sb-bar:visible").count() == 0, "typing a key raised the save bar"
        await pg.fill("#set-key", "")

        # A changed field, a link, the prompt closed by its backdrop: the next link asks again.
        await pg.fill("#set-cap", "7.5"); await pg.wait_for_selector(".sb-bar", state="visible")
        await pg.click("a[href='#/nodes']"); await pg.wait_for_selector("#modal-leave:not(.hidden)")
        await pg.mouse.click(5, 5)
        await pg.wait_for_selector("#modal-leave", state="hidden")
        assert "settings" in await pg.evaluate("location.hash")
        await pg.click("a[href='#/nodes']"); await pg.wait_for_selector("#modal-leave:not(.hidden)")
        await pg.click("#leave-discard")
        await until(pg, "location.hash === '#/nodes'"); await until(pg, SHOWN + " === 'nodes'")

        # Back with unsaved changes, then Discard: the page drawn is the one in the address bar.
        await pg.goto(U + "/#/chat"); await pg.wait_for_selector("#chat-text")
        await pg.evaluate("location.hash = '#/settings'"); await pg.wait_for_selector("#set-nav", state="visible")
        await pg.click("#set-nav a[data-sec=keys]"); await pg.wait_for_selector("#set-cap", state="visible")
        await pg.fill("#set-cap", "8.5"); await pg.wait_for_selector(".sb-bar", state="visible")
        await pg.go_back(); await pg.wait_for_selector("#modal-leave:not(.hidden)")
        await pg.click("#leave-discard"); await pg.wait_for_timeout(800)
        h = await pg.evaluate("location.hash"); shown = await pg.evaluate(SHOWN)
        assert "settings" not in h and shown != "settings", f"address {h}, page shown {shown}"

        # Project Settings, Repository: a project without one shows the connect fields.
        pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Web fixes"}]))["id"]
        await pg.goto(U + "/#/projects"); await pg.wait_for_selector(f".pj-card-wrap[data-proj='{pid}']")
        await pg.locator(f".pj-card-wrap[data-proj='{pid}']").click(button="right")
        await pg.locator("[data-pctx=settings]").wait_for()
        await pg.evaluate("() => document.querySelector('[data-pctx=settings]').click()")
        await pg.wait_for_selector("#modal-pj-settings:not(.hidden) [data-psec=repo]")
        await pg.click("#modal-pj-settings [data-psec=repo]")
        await pg.wait_for_selector("#modal-pj-settings [data-pf=cg_url]", state="visible")
        # Save with an address that cannot be cloned: the window stays, says why, and keeps what was typed.
        url, save = "#modal-pj-settings [data-pf=cg_url]", "#modal-pj-settings [data-act=project-save]"
        await pg.fill(url, "/nonexistent/repo.git")
        await until(pg, "$('pj-set-note').textContent.includes('Repository')")
        await pg.click("#modal-pj-settings [data-psec=general]"); await pg.click(save)
        await pg.wait_for_selector("#modal-pj-settings [data-pf=cg_state] .note.warn", state="visible")
        assert await pg.input_value(url) == "/nonexistent/repo.git"
        # Opened again, it still says the last try failed.
        await pg.click("#modal-pj-settings [data-close] >> text=Cancel")
        await until(pg, f"!!projectById('{pid}').git_connect_error")
        await pg.evaluate("(p) => openPjSettings(p, '', 'repo')", pid)
        assert "last try to connect failed" in await pg.locator("#modal-pj-settings [data-sec=repo]").inner_text()
        # A token with no address is not dropped with "Saved"; other changes are saved even when the clone fails.
        await pg.fill(url, ""); await pg.fill("#modal-pj-settings [data-pf=cg_token]", "abc"); await pg.click(save)
        await pg.wait_for_timeout(500)
        assert await pg.locator("#modal-pj-settings:not(.hidden)").count(), "Save closed the window with a token and no address"
        await pg.fill("#modal-pj-settings [data-pf=cg_token]", ""); await pg.fill(url, "/nonexistent/repo.git")
        await pg.click("#modal-pj-settings [data-psec=general]"); await pg.fill("#pj-edit-instr", "Use tabs."); await pg.click(save)
        await pg.wait_for_selector("#modal-pj-settings [data-pf=cg_state] .note.warn", state="visible")
        await until(pg, f"projectById('{pid}').instructions === 'Use tabs.'")
        # Save with a good address connects it, and the window then shows it with its files.
        await pg.fill(url, repository()); await pg.click(save)
        await pg.wait_for_selector("#modal-pj-settings", state="hidden")
        await until(pg, f"!!projectById('{pid}').git_url && projectById('{pid}').files === 1")
        await pg.evaluate("(p) => openPjSettings(p, '', 'repo')", pid)
        shown = await pg.locator("#modal-pj-settings .pset-repo").inner_text()
        assert "remote.git" in shown and "Connected · 1 file" in shown, shown
        assert not errs, errs
        print("webfixes ok"); await b.close()
asyncio.run(main())
