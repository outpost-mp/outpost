# A repository project from nothing to a merged pull request, against the stand-in GitHub (mock_github.py): a wrong
# token is explained, the project is made in the dialog, its settings take a new token, a task ends with a pull
# request, and the project chat merges it after a yes. A second pull request is merged with one click on a choice, which
# shows what Outpost knows it does, not what the model says of it.
import asyncio, json, os, shutil, subprocess, urllib.request
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
REPO = E + "github/octo/gitwalk.git"

def git(where, *a):
    env = {**os.environ, "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"}
    r = subprocess.run(["git", "-c", "user.name=t", "-c", "user.email=t@example.local", "-c", "safe.directory=*", *a], cwd=where, env=env, capture_output=True, text=True)
    assert r.returncode == 0, (a, r.stderr)
    return r.stdout.strip()

CALL = """async ([m, p, b]) => { const r = await fetch(p, {method: m, headers: {'Content-Type': 'application/json'}, body: b ? JSON.stringify(b) : undefined});
  const t = await r.text(); if (!r.ok) throw new Error(m + ' ' + p + ': ' + r.status + ' ' + t); return t ? JSON.parse(t) : null; }"""

async def main():
    seed = E + "gitwalk-seed"
    shutil.rmtree(seed, ignore_errors=True); shutil.rmtree(REPO, ignore_errors=True); os.makedirs(seed)
    git(seed, "init", "-q", "-b", "main")
    with open(seed + "/README.md", "w") as f: f.write("# gitwalk\n")
    with open(seed + "/Makefile", "w") as f: f.write("test:\n\ttrue\n")
    git(seed, "add", "-A"); git(seed, "commit", "-q", "-m", "init"); git(seed, "clone", "-q", "--bare", seed, os.path.abspath(REPO))
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900})
        pg = await ctx.new_page()
        errors = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        call = lambda m, path, body=None: pg.evaluate(CALL, [m, path, body])
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text")

        await pg.goto(U + "/#/projects")
        await pg.evaluate("() => projPageAction('proj-new', {dataset: {}})"); await pg.click("#np-git-show")
        await pg.fill("#np-name", "gitwalk"); await pg.fill("#np-url", "https://github.com/octo/gitwalk.git")
        help = await pg.locator("#np-token-help a").get_attribute("href")
        assert "contents=write" in help and "pull_requests=write" in help, help
        await pg.fill("#np-token", "wrong"); await pg.click("#np-go")
        await pg.wait_for_selector("#np-err:not(.hidden)")
        assert "did not accept the token" in await pg.inner_text("#np-err")
        await pg.fill("#np-token", "good"); await pg.click("#np-go")
        await pg.wait_for_function("() => location.hash.startsWith('#/projects/proj_')", timeout=20000)
        pid = (await pg.evaluate("() => location.hash")).split("/")[2]

        await pg.evaluate("(p) => openPjSettings(p)", pid)
        await pg.click("#pj-set-body [data-psec=repo]")
        assert "One is saved" in await pg.inner_text("#pj-set-body [data-secret=git_token]")
        await pg.click("#pj-set-body [data-psec=checks]")
        await pg.click("#pj-set-suggest button")  # the seed has a Makefile with a test target
        assert await pg.input_value("#pj-set-body [data-pf=test_command]") == "make test"
        await pg.fill("#pj-set-body [data-pf=test_command]", "")
        await pg.click("#pj-set-body [data-psec=repo]"); await pg.click("[data-secret=git_token] [data-sdo=replace]")
        await pg.fill("#pj-set-token", "good"); await pg.click("[data-act=project-save]")
        await pg.wait_for_selector("#modal-pj-settings", state="hidden")

        tid = (await call("POST", "/api/tasks", {"prompt": "Build a word counter CLI.", "project": pid, "review": False}))["id"]
        for _ in range(300):
            t = await call("GET", "/api/tasks/" + tid)
            if t["status"] == "awaiting_approval": await call("POST", f"/api/tasks/{tid}/approve", {})
            if t.get("pr") and t["status"] == "done": break
            assert t["status"] != "failed", t.get("error")
            await pg.wait_for_timeout(500)
        repo, _, number = t["pr"].rpartition("/pull/")  # the stand-in counts on from earlier runs
        assert repo == "https://github.com/octo/gitwalk" and number.isdigit(), t
        await pg.goto(U + "/#/tasks/" + tid)
        await pg.wait_for_selector(".card-msg.result a.btn.primary >> text=Open pull request")

        await pg.goto(U + "/#/projects/" + pid)
        await pg.locator("textarea:visible").first.fill(f"Please merge #{number}"); await pg.keyboard.press("Enter")
        await pg.locator("button:text-is('Merge')").click()
        await pg.wait_for_selector(f"text=Merged pull request #{number} into main")
        assert "wordcount/core.py" in git(os.path.abspath(REPO), "ls-tree", "-r", "--name-only", "main")

        # One more pull request from the same branch, merged by clicking a choice.
        branch = next(x for x in await call("GET", "/api/projects") if x["id"] == pid).get("git_branch") or "outpost"
        git(seed, "remote", "add", "up", os.path.abspath(REPO)); git(seed, "fetch", "-q", "up", "main"); git(seed, "checkout", "-q", "-B", branch, "up/main")
        with open(seed + "/NOTES.md", "w") as f: f.write("notes\n")
        git(seed, "add", "-A"); git(seed, "commit", "-q", "-m", "notes"); git(seed, "push", "-q", "-f", "up", branch)
        req = urllib.request.Request("http://127.0.0.1:18710/gh/repos/octo/gitwalk/pulls", json.dumps({"head": branch, "base": "main", "title": "Add notes"}).encode(), {"Authorization": "Bearer good"})
        number = json.load(urllib.request.urlopen(req))["number"]
        await pg.locator("textarea:visible").first.fill(f"What next for #{number}?"); await pg.keyboard.press("Enter")
        opt = pg.locator(f"#chat-msgs .ask-opt:has-text('Merge #{number} into main')")
        await opt.wait_for()
        does = await opt.inner_text()
        assert f"Merges #{number}" in does and "Add notes" in does and "Checks: all passed" in does and "tidies" not in does, does
        if os.environ.get("SHOTS"): await pg.screenshot(path=os.environ["SHOTS"] + "/click-merge.png")
        await opt.click()
        await pg.wait_for_selector(f"text=Merged pull request #{number} into main")
        assert "on your click" in await pg.locator("#chat-msgs .chat-answer").last.inner_text()
        assert "NOTES.md" in git(os.path.abspath(REPO), "ls-tree", "-r", "--name-only", "main")
        if os.environ.get("SHOTS"): await pg.screenshot(path=os.environ["SHOTS"] + "/click-merged.png")
        await call("DELETE", "/api/projects/" + pid)
        assert not errors, errors
        shutil.rmtree(seed, ignore_errors=True)
        print("gitwalk ok")
        await b.close()

asyncio.run(main())
