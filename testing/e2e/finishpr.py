# Outpost finishes its own pull requests, against the stand-in GitHub (mock_github.py): the owner ticks "Merge it when its
# checks are green", a task's pull request waits while its checks run and is then merged without a click. Another task's is
# left to the person with its button, reviewed and fixed without a merge after "Review it", and merged after "Merge it when green". The checks on main then fail, so the task repairs it with a second pull request.
# Takes about ten minutes: the checks are looked at every 30 seconds.
import asyncio, os, shutil, subprocess
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
REPO = os.path.abspath(E + "github/octo/finishpr.git")
SHOTS = os.environ.get("SHOTS")

def git(where, *a):
    env = {**os.environ, "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"}
    r = subprocess.run(["git", "-c", "user.name=t", "-c", "user.email=t@example.local", "-c", "safe.directory=*", *a], cwd=where, env=env, capture_output=True, text=True)
    assert r.returncode == 0, (a, r.stderr)
    return r.stdout.strip()

CALL = """async ([m, p, b]) => { const r = await fetch(p, {method: m, headers: {'Content-Type': 'application/json'}, body: b ? JSON.stringify(b) : undefined});
  const t = await r.text(); if (!r.ok) throw new Error(m + ' ' + p + ': ' + r.status + ' ' + t); return t ? JSON.parse(t) : null; }"""

def checks(state):
    with open(E + "github/checks", "w") as f: f.write(state)

async def main():
    seed = E + "finishpr-seed"
    shutil.rmtree(seed, ignore_errors=True); shutil.rmtree(REPO, ignore_errors=True); os.makedirs(seed)
    git(seed, "init", "-q", "-b", "main")
    with open(seed + "/README.md", "w") as f: f.write("# finishpr\n")
    git(seed, "add", "-A"); git(seed, "commit", "-q", "-m", "init"); git(seed, "clone", "-q", "--bare", seed, REPO)
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900}, device_scale_factor=2 if SHOTS else 1)
        pg = await ctx.new_page()
        errors = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        call = lambda m, path, body=None: pg.evaluate(CALL, [m, path, body])
        async def shot(name):
            if not SHOTS: return
            await pg.screenshot(path=f"{SHOTS}/{name}.png")
            await pg.emulate_media(color_scheme="dark"); await pg.wait_for_timeout(500); await pg.screenshot(path=f"{SHOTS}/{name}-dark.png"); await pg.emulate_media(color_scheme="light")
            await pg.set_viewport_size({"width": 390, "height": 844}); await pg.wait_for_timeout(300)
            if name != "settings": await pg.evaluate("for (const e of document.querySelectorAll('div,main,section')) if (e.scrollHeight > e.clientHeight + 9) e.scrollTop = 1e6")
            await pg.screenshot(path=f"{SHOTS}/{name}-phone.png"); await pg.set_viewport_size({"width": 1440, "height": 900})
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text")
        pid = (await call("POST", "/api/projects", {"name": "finishpr", "git_url": "https://github.com/octo/finishpr.git", "git_token": "good", "git_push": True, "git_pr": True, "git_tasks": True}))["id"]
        for _ in range(100):
            if any(x["id"] == pid and x.get("git_base") for x in await call("GET", "/api/projects")): break
            await pg.wait_for_timeout(200)

        # The switch: off at first, on with the other three, off with any of them.
        await pg.goto(U + "/#/projects/" + pid); await pg.reload()
        await pg.wait_for_function("(p) => typeof projectById === 'function' && !!projectById(p)", arg=pid)
        await pg.evaluate("(p) => openPjSettings(p)", pid); await pg.click("#pj-set-body [data-psec=repo]")
        tick = pg.locator("#pj-set-body [data-pf=finish_pulls]")
        assert not await tick.is_checked()
        await pg.uncheck("#pj-set-body [data-pf=git_pr]"); await tick.check()
        assert await pg.is_checked("#pj-set-body [data-pf=git_pr]")
        await pg.uncheck("#pj-set-body [data-pf=git_tasks]")
        assert not await tick.is_checked()
        await tick.check(); await tick.scroll_into_view_if_needed(); await shot("settings")
        await pg.click("[data-act=project-save]"); await pg.wait_for_selector("#modal-pj-settings", state="hidden")
        mine = next(x for x in await call("GET", "/api/projects") if x["id"] == pid)
        assert mine["finish_pulls"] and mine["git_tasks"], mine

        checks("pending")
        async def pr_of(prompt):
            tid = (await call("POST", "/api/tasks", {"prompt": prompt, "project": pid, "review": False}))["id"]
            for _ in range(300):
                t = await call("GET", "/api/tasks/" + tid)
                if t["status"] == "awaiting_approval": await call("POST", f"/api/tasks/{tid}/approve", {})
                if t.get("pr") and t["status"] == "done": return tid
                assert t["status"] != "failed", t.get("error")
                await pg.wait_for_timeout(500)
            raise AssertionError("no pull request")
        # A pull request from before the switch was on is taken up with a click.
        await call("POST", f"/api/projects/{pid}/finish", {"on": False})
        one = await pr_of("Build a word counter CLI.")
        await call("POST", f"/api/projects/{pid}/finish", {"on": True})
        await pg.goto(U + "/#/tasks/" + one); await pg.reload()
        await pg.click(".event-row:has-text('Pull request: ') >> text=Merge it when green")
        await pg.wait_for_selector("text=by itself once its checks are green")
        await pg.wait_for_timeout(1000); await shot("waiting")
        await pg.click("[data-act=task-finish-off]")
        await pg.wait_for_selector("text=leaves this pull request to you"); await shot("left-to-you")
        checks("success")
        for _ in range(120):
            t = await call("GET", "/api/tasks/" + one)
            if any("passed" in m.get("text", "") for m in t["messages"]): break
            await pg.wait_for_timeout(500)
        assert not t.get("merged_sha") and git(REPO, "ls-tree", "--name-only", "main") == "README.md", t["messages"][-3:]
        # Reviewed and fixed on request, and not merged.
        await pg.click(".event-row:has-text('Pull request: ') >> text=Review it")
        await pg.wait_for_selector(".review-remarks >> text=was reviewed", timeout=120000); await shot("review")
        await pg.wait_for_selector("text=It is not merged: that is up to you", timeout=240000); await shot("review-only")
        t = await call("GET", "/api/tasks/" + one)
        assert not t.get("merged_sha") and not t.get("review_only") and git(REPO, "ls-tree", "--name-only", "main") == "README.md", t["messages"][-3:]
        await pg.click("[data-act=task-finish-on]")
        await pg.wait_for_selector("text=is in main. Merged by itself", timeout=240000); await shot("merged")
        assert "wordcount" in git(REPO, "ls-tree", "--name-only", "main")
        assert "# reviewed" in git(REPO, "show", "main:wordcount/core.py")
        # What it merged turns main red: a repair, its own pull request, and green in the end.
        # The stand-in numbers pull requests across every script of one rig, so the repair's number is the next after this one.
        repair = int((await call("GET", "/api/tasks/" + one))["pr"].rsplit("/", 1)[1]) + 1
        with open(E + "github/checks-" + git(REPO, "rev-parse", "main"), "w") as f: f.write("failure")
        await pg.wait_for_selector("text=Repair 1 of 3", timeout=120000); await shot("base-red")
        try: await pg.wait_for_selector(f"text=Pull request #{repair} is in main. Merged by itself", timeout=240000)
        except Exception:
            t = await call("GET", "/api/tasks/" + one)
            print("TASK", t["status"], t.get("pr"), t.get("merged_sha"), json.dumps([m.get("text", "")[:200] for m in t["messages"][-14:]], indent=1), json.dumps({k: v for k, v in t.items() if "finish" in k or "review" in k or "repair" in k or "base" in k}))
            raise
        await shot("base-repaired")
        assert "# repaired" in git(REPO, "show", "main:wordcount/core.py")
        await pg.wait_for_selector(f"text=The checks on main passed after pull request #{repair}", timeout=150000); await shot("base-green")
        assert not await pg.locator("[data-act^=task-finish]").count()
        os.remove(E + "github/checks")
        await call("DELETE", "/api/projects/" + pid)
        assert not errors, errors
        shutil.rmtree(seed, ignore_errors=True)
        print("finishpr ok")
        await b.close()

asyncio.run(main())
