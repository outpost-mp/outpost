# A project whose tasks each get a branch of their own (cmd/outpost/projects_trees.go), against a repository in a
# folder: made in the new-project dialog, two tasks at work at the same time, each starts from the newest dev and is
# pushed to its own branch, and a follow-up stays on its branch. SHOTS=<folder> also saves pictures of the screens.
import asyncio, json, os, shutil, subprocess, time
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
SHOTS = os.environ.get("SHOTS")
GIT = os.path.abspath(E + "taskbranches")
REMOTE, SEED = GIT + "/remote.git", GIT + "/seed"

def git(where, *a):
    env = {**os.environ, "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"}
    r = subprocess.run(["git", "-c", "user.name=t", "-c", "user.email=t@example.local", "-c", "safe.directory=*", *a], cwd=where, env=env, capture_output=True, text=True)
    assert r.returncode == 0, (a, r.stderr)
    return r.stdout.strip()

def commit(name, text):
    with open(f"{SEED}/{name}", "w") as f: f.write(text)
    git(SEED, "add", "-A"); git(SEED, "commit", "-q", "-m", "add " + name); git(SEED, "push", "-q", "origin", "dev")

CALL = """async ([m, p, b]) => { const r = await fetch(p, {method: m, headers: {'Content-Type': 'application/json'}, body: b ? JSON.stringify(b) : undefined});
  const t = await r.text(); if (!r.ok) throw new Error(m + ' ' + p + ': ' + r.status + ' ' + t); return t ? JSON.parse(t) : null; }"""

async def main():
    shutil.rmtree(GIT, ignore_errors=True); os.makedirs(SEED)
    git(SEED, "init", "-q", "-b", "main")
    with open(SEED + "/base.txt", "w") as f: f.write("base\n")
    git(SEED, "add", "-A"); git(SEED, "commit", "-q", "-m", "init")
    git(GIT, "clone", "-q", "--bare", SEED, REMOTE)
    git(SEED, "remote", "add", "origin", REMOTE); git(SEED, "checkout", "-q", "-b", "dev"); commit("dev.txt", "dev\n")
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 1300 if SHOTS else 900}, device_scale_factor=2 if SHOTS else 1)
        pg = await ctx.new_page()
        errors = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        call = lambda m, path, body=None: pg.evaluate(CALL, [m, path, body])
        async def shot(name, sel=None):
            if not SHOTS: return
            for theme in ("light", "dark"):
                await pg.evaluate("(t) => { document.documentElement.dataset.theme = t; }", theme)
                await pg.wait_for_timeout(200)
                await (pg.locator(sel) if sel else pg).screenshot(path=f"{SHOTS}/{name}-{theme}.png")
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text")

        # The dialog: pull requests bring pushing and a branch per task along; without pushing there is no branch per task.
        await pg.goto(U + "/#/projects")
        await pg.evaluate("() => openModal('modal-newproj')")
        await pg.click("#np-git-show")
        boxes = lambda: pg.evaluate("() => ['np-push', 'np-pr', 'np-tasks'].map((i) => document.getElementById(i).checked)")
        # A token ticks all three, until one of them was touched.
        await pg.fill("#np-token", "tok"); assert await boxes() == [True, True, True]
        await pg.fill("#np-token", ""); assert await boxes() == [False, False, False]
        await pg.check("#np-pr"); assert await boxes() == [True, True, True]
        await pg.fill("#np-token", ""); assert await boxes() == [True, True, True]
        assert await pg.is_disabled("#np-branch")
        await pg.click("#np-more summary"); await pg.fill("#np-name", "e2e-branches"); await pg.fill("#np-url", "https://github.com/me/repo.git"); await pg.fill("#np-base", "dev")
        await shot("1-new-project", "#modal-newproj .modal")
        await pg.uncheck("#np-push"); assert await boxes() == [False, False, False]
        assert not await pg.is_disabled("#np-branch")
        await pg.fill("#np-token", "tok"); assert await boxes() == [False, False, False]
        await pg.fill("#np-token", "")
        await pg.check("#np-tasks"); assert await boxes() == [True, False, True]
        await pg.fill("#np-url", REMOTE)
        await pg.click("#np-go")
        await pg.wait_for_function("() => location.hash.startsWith('#/projects/proj_')", timeout=20000)
        pid = (await pg.evaluate("() => location.hash")).split("/")[2]
        pj = next(x for x in await call("GET", "/api/projects") if x["id"] == pid)
        assert pj["git_tasks"] and pj["git_base"] == "dev" and not pj["git_pr"], pj

        commit("newer.txt", "after the clone\n")
        tids = [(await call("POST", "/api/tasks", {"prompt": q, "project": pid, "review": False}))["id"] for q in ("Build a word counter CLI.", "Build a line counter CLI.")]
        # Both go through to the end; at some moment both work at once, and neither ever waits for the other.
        together, end = False, time.time() + 240
        while True:
            ts = [await call("GET", "/api/tasks/" + i) for i in tids]
            st = [t["status"] for t in ts]
            assert "queued" not in st and "failed" not in st, (st, [t.get("error") for t in ts])
            together = together or all(s in ("running", "testing", "building", "fixing") for s in st)
            if st == ["done", "done"]: break
            assert time.time() < end, st
            # approved together, so that they really overlap
            if all(s in ("awaiting_approval", "done") for s in st):
                for t in ts:
                    if t["status"] == "awaiting_approval": await call("POST", f"/api/tasks/{t['id']}/approve", {})
            for t in ts:
                if t["status"] == "awaiting_answers": await call("POST", f"/api/tasks/{t['id']}/answers", {"answers": {}, "note": "Pick what is usual."})
                for m in t["messages"]:
                    if m.get("pending"): await call("POST", f"/api/tasks/{t['id']}/agent-answer", {"id": m["id"], "answer": "Yes"})
            await pg.wait_for_timeout(300)
        assert together, "the two tasks never worked at the same time"
        await pg.wait_for_timeout(1500)
        branches = []
        for i in tids:
            t = await call("GET", "/api/tasks/" + i)
            branches.append(t["git_branch"])
            assert not any(f["path"].startswith(".git") for f in t["files"]), t["files"]
            assert "newer.txt" in [f["path"] for f in t["files"]], "it did not start from the newest dev"
            for _ in range(40):
                t = await call("GET", "/api/tasks/" + i)
                if any("pushed it to branch" in m["text"] for m in t["messages"]): break
                await pg.wait_for_timeout(250)
            assert git(REMOTE, "merge-base", "dev", t["git_branch"]) == git(REMOTE, "rev-parse", "dev")
            assert git(REMOTE, "rev-list", "--count", "dev.." + t["git_branch"]) == "1"
        assert branches[0] != branches[1] and not git(REMOTE, "branch", "--list", "outpost"), branches

        await pg.goto(U + "/#/tasks/" + tids[0])
        await pg.wait_for_selector(f"#tv-title:visible"); await pg.wait_for_selector(f"text=on branch {branches[0]}")
        assert not (await pg.inner_text("#tv-git")).strip()
        # With a pull request the header links it (the rig has no GitHub, so the answer is given one).
        async def with_pr(route):
            r = await route.fetch(); j = await r.json(); j["pr"] = "https://github.com/me/repo/pull/12"; await route.fulfill(json=j)
        await pg.route(f"**/api/tasks/{tids[0]}", with_pr)
        await pg.reload(); await pg.wait_for_selector("#tv-git a[href$='/pull/12']")
        assert "#12" in await pg.inner_text("#tv-git")
        # In a pane the header is two rows (the task's buttons, then its title), so only boxes on one another overlap. At
        # every width the pane can have, no button's words wrap and none of them leaves the pane.
        for w in (380, 461, 480, 541, 640):
            await pg.evaluate("(w) => document.getElementById('pj-wrap').style.setProperty('--pj-panel-w', w + 'px')", w)
            await pg.wait_for_timeout(200)
            bad = await pg.evaluate("""() => {
              const all = ['#tv-title', '#tv-status', '#tv-git', '#tv-spend', '#tv-files-btn', '[data-act=task-activity]', '#tv-download', '#tv-more']
                .map((q) => [q, document.querySelector('.page-task ' + q).getBoundingClientRect()]).filter(([, r]) => r.width);
              const pane = document.querySelector('.page-task').getBoundingClientRect(), out = [];
              for (const [i, [q, a]] of all.entries()) {
                if (a.left < pane.left - 1 || a.right > pane.right + 1) out.push(q + ' leaves the pane');
                if (a.height > 34) out.push(q + ' wraps');
                for (const [p, b] of all.slice(i + 1)) if (a.left < b.right - 1 && b.left < a.right - 1 && a.top < b.bottom - 1 && b.top < a.bottom - 1) out.push(q + ' lies on ' + p);
              }
              return out; }""")
            assert not bad, f"the header of a {w} pixel pane: {bad}"
        await pg.evaluate("() => document.getElementById('pj-wrap').style.removeProperty('--pj-panel-w')")
        await shot("3-task-branch")
        await pg.unroute(f"**/api/tasks/{tids[0]}")
        # The task's Files window goes when another page is opened over it (Ctrl+K does): a file picked there asked for no task.
        await pg.click("#tv-files-btn"); await pg.wait_for_selector("#modal-files:visible")
        await pg.evaluate("() => { location.hash = '#/projects'; }"); await pg.wait_for_selector("#modal-files", state="hidden", timeout=5000)
        await pg.goto(U + "/#/tasks/" + tids[0]); await pg.wait_for_selector("#tv-title:visible")
        # A follow-up stays on the branch, with what came into dev since.
        commit("later.txt", "later\n")
        await call("POST", f"/api/tasks/{tids[0]}/messages", {"text": "Also count characters."})
        end = time.time() + 200
        while True:
            t = await call("GET", "/api/tasks/" + tids[0])
            if t["status"] == "awaiting_approval": await call("POST", f"/api/tasks/{t['id']}/approve", {})
            for m in t["messages"]:
                if m.get("pending"): await call("POST", f"/api/tasks/{t['id']}/agent-answer", {"id": m["id"], "answer": "Yes"})
            if t["status"] == "done" and t["round"] == 2: break
            assert t["status"] != "failed" and time.time() < end, (t["status"], t.get("error"))
            await pg.wait_for_timeout(400)
        assert t["git_branch"] == branches[0] and "later.txt" in [f["path"] for f in t["files"]]

        # Two requests for the same files: the second waits, says for whom, and goes on when the first is done. A third is
        # started at once with the card's button.
        same = [(await call("POST", "/api/tasks", {"prompt": "Build a word counter CLI.", "project": pid, "review": False}))["id"] for _ in range(3)]
        first, waits, now, end = None, set(), False, time.time() + 240
        while True:
            ts = [await call("GET", "/api/tasks/" + i) for i in same]
            for t in ts:
                assert t["status"] != "failed", t.get("error")
                if t["status"] == "awaiting_answers": await call("POST", f"/api/tasks/{t['id']}/answers", {"answers": {}, "note": "Pick what is usual."})
                for m in t["messages"]:
                    if m.get("pending"): await call("POST", f"/api/tasks/{t['id']}/agent-answer", {"id": m["id"], "answer": "Yes"})
                if t.get("file_wait"): waits.add(t["id"]); assert t["status"] == "queued" and "wordcount/core.py" in t["file_wait"]["files"], t
            if all(t["status"] == "awaiting_approval" for t in ts):
                for t in ts: await call("POST", f"/api/tasks/{t['id']}/approve", {})
            if not now and len(waits) == 2:
                first = next(t["id"] for t in ts if t["id"] not in waits); third = next(t["id"] for t in ts if t.get("file_wait"))
                await pg.goto(U + "/#/tasks/" + third)
                card = pg.locator(".card-msg", has_text="Waiting for another task")
                await card.wait_for(timeout=15000)
                assert await card.locator("a").count() == 1 and "wordcount/core.py" in await card.inner_text()
                await shot("4-same-files")
                await card.locator("[data-act=task-start-now]").click(); await card.wait_for(state="detached", timeout=20000)
                now = True
            if all(t["status"] == "done" for t in ts): break
            assert time.time() < end, [t["status"] for t in ts]
            await pg.wait_for_timeout(150)
        assert now, "nothing waited"
        said = {t["id"]: " ".join(m["text"] for m in t["messages"] if m["kind"] == "event") for t in ts}
        assert "Waiting for the task" not in said[first] and "You started it without waiting" in said[third], said
        assert any("The files are free" in said[i] for i in same if i not in (first, third)), said
        # With pull requests the wait goes on until the other one's is merged (the rig has no GitHub: the answer is given one).
        async def with_wait(route):
            r = await route.fetch(); j = await r.json()
            j.update(status="queued", file_wait={"task": first, "title": "Word Counter", "files": ["wordcount/cli.py", "README.md"], "merge": True, "pr": "https://github.com/me/repo/pull/12"}); await route.fulfill(json=j)
        await pg.route(f"**/api/tasks/{third}", with_wait); await pg.reload()
        await pg.wait_for_selector(".card-msg.warn a[href$='/pull/12']"); assert "Merge or close its pull request" in await pg.inner_text(".card-msg.warn"); await shot("5-same-files-pr")
        await pg.unroute(f"**/api/tasks/{third}")

        await pg.evaluate("(p) => { Object.assign(projectById(p), {git_url: 'https://github.com/me/repo.git'}); openPjSettings(p); }", pid)
        s = lambda k: pg.is_checked(f"#pj-set-body [data-pf={k}]")
        assert await s("git_tasks") and await s("git_push") and not await s("git_pr")
        await pg.click("#pj-set-body [data-psec=repo]")
        await shot("2-settings", "#modal-pj-settings .modal")
        await pg.evaluate("() => closeModal('modal-pj-settings')")
        await call("DELETE", "/api/projects/" + pid)
        assert not errors, errors
        shutil.rmtree(GIT, ignore_errors=True)
        print("taskbranches ok")
        await b.close()

asyncio.run(main())
