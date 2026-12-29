# A task and the files it was not asked to throw away (cmd/outpost/partfiles.go, tasks_losses.go), in a project linked to a
# repository in a folder: a document that is too big for the node gets its one sentence changed in place and is pushed; a
# result that lost most of a file is not committed: the page says how much is gone, and "Commit it anyway" pushes it.
# SHOTS=<folder> also saves pictures of the card.
import asyncio, os, shutil, subprocess, time
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
SHOTS = os.environ.get("SHOTS")
GIT = os.path.abspath(E + "bigfiles")
REMOTE, SEED = GIT + "/remote.git", GIT + "/seed"
LINE = "Paragraph %d of the guide tells what the word counter does in case %d, and why it was made to work like that.\n"
BIG = "# Guide\n" + "".join(LINE % (i, i * 7) for i in range(500)) + "Counts words slowly.\n" + "".join(LINE % (i, i * 7) for i in range(500, 1000))
MID = "# Guide\n" + "".join(LINE % (i, i * 7) for i in range(60))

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
    git(SEED, "init", "-q", "-b", "dev")
    with open(SEED + "/base.txt", "w") as f: f.write("base\n")
    git(SEED, "add", "-A"); git(SEED, "commit", "-q", "-m", "init")
    git(GIT, "clone", "-q", "--bare", SEED, REMOTE)
    git(SEED, "remote", "add", "origin", REMOTE); commit("README.md", BIG)
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900}, device_scale_factor=2 if SHOTS else 1)
        pg = await ctx.new_page()
        errors = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        call = lambda m, path, body=None: pg.evaluate(CALL, [m, path, body])
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text")
        pid = (await call("POST", "/api/projects", {"name": "e2e-bigfiles", "git_url": REMOTE, "git_base": "dev", "git_push": True, "git_tasks": True}))["id"]

        async def run(prompt):
            tid = (await call("POST", "/api/tasks", {"prompt": prompt, "project": pid, "review": False}))["id"]
            end = time.time() + 200
            while True:
                t = await call("GET", "/api/tasks/" + tid)
                if t["status"] == "done": return t
                assert t["status"] != "failed" and time.time() < end, (t["status"], t.get("error"))
                if t["status"] == "awaiting_approval": await call("POST", f"/api/tasks/{tid}/approve", {})
                for m in t["messages"]:
                    if m.get("pending"): await call("POST", f"/api/tasks/{tid}/agent-answer", {"id": m["id"], "answer": "Yes"})
                await pg.wait_for_timeout(300)

        async def says(tid, text):
            for _ in range(60):
                t = await call("GET", "/api/tasks/" + tid)
                if any(text in m["text"] for m in t["messages"]): return t
                await pg.wait_for_timeout(250)
            raise AssertionError((text, [m["text"] for m in t["messages"]]))

        t = await run('Build a word counter CLI. In README.md write "Counts words quickly." instead of "Counts words slowly."')
        t = await says(t["id"], "pushed it to branch")
        got = git(REMOTE, "show", t["git_branch"] + ":README.md") + "\n"
        assert got == BIG.replace("slowly", "quickly"), f"README.md has {len(got)} bytes, had {len(BIG)}"
        assert not t.get("losses") and not t.get("held"), t.get("losses")

        commit("README.md", MID)
        t = await run("Build a word counter CLI, with a README.")
        tid = t["id"]
        t = await says(tid, "Not committed: README.md lost")
        assert t["held"] and t["losses"][0]["path"] == "README.md" and not git(REMOTE, "branch", "--list", t["git_branch"]), t
        await pg.goto(U + "/#/tasks/" + tid)
        card = pg.locator(".card-msg.result:visible")
        await card.locator("text=Not committed yet").wait_for()
        words = await card.inner_text()
        assert "README.md lost 61 of its 61 lines" in words and "Undo this request" in words, words
        assert await card.locator("text=Show changes").count() == 1
        assert "Look at the result" in await pg.inner_text(".page-task:visible, body"), "the task does not say that it waits"
        if SHOTS:
            for name, theme, w in (("held", "light", 1440), ("held", "dark", 1440), ("held-phone", "light", 390)):
                await pg.set_viewport_size({"width": w, "height": 900})
                await pg.evaluate("(t) => { document.documentElement.dataset.theme = t; }", theme)
                await card.scroll_into_view_if_needed(); await pg.wait_for_timeout(400)
                await pg.screenshot(path=f"{SHOTS}/{name}-{theme}.png")
            await pg.set_viewport_size({"width": 1440, "height": 900})
        await card.locator("text=Show changes").click()
        await pg.wait_for_selector("#modal-changes:visible >> text=README.md")
        await pg.evaluate("() => closeModal('modal-changes')")
        await card.locator("text=Commit it anyway").click()
        await pg.click("#ask-yes:visible")
        t = await says(tid, "pushed it to branch")
        assert len(git(REMOTE, "show", t["git_branch"] + ":README.md")) < 200
        await card.locator("text=Not committed yet").wait_for(state="detached")
        assert not (await call("GET", "/api/tasks/" + tid)).get("held")

        await call("DELETE", "/api/projects/" + pid)
        assert not errors, errors
        shutil.rmtree(GIT, ignore_errors=True)
        print("bigfiles ok")
        await b.close()

asyncio.run(main())
