# The skills in a project's own files (.claude/skills): the banner, reading and approving one in Project settings, the
# project chat using it only then, a change that asks again with a diff, and an API token that cannot approve.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
OUT = E + "shots/reposkills/"
os.makedirs(OUT, exist_ok=True)
POST = "(a) => fetch(a[0], {method: 'POST', credentials: a[2] ? 'omit' : 'same-origin', headers: {'Content-Type': 'application/json', ...(a[2] ? {Authorization: 'Bearer ' + a[2]} : {})}, body: JSON.stringify(a[1] || {})}).then(async (r) => [r.status, await r.json()])"
GET = "(u) => fetch(u).then((r) => r.json())"
MD = "---\nname: release-notes\ndescription: How this project writes release notes, for every new version\n---\n\n# Release notes\n\nGroup the changes by area: Chat, Tasks, Nodes.\nOne line for each change, in plain words, newest first.\nLook at `examples/good.md` for the tone.\n"

def put(pid, name, files):
    for path, text in files.items():
        full = os.path.join(E, "ctl/projects", pid, "repo/.claude/skills", name, path)
        os.makedirs(os.path.dirname(full), exist_ok=True)
        with open(full, "w", encoding="utf-8") as f: f.write(text)

async def run():
    async with async_playwright() as p:
        b = await launch(p, args=["--no-sandbox"])
        errors = []
        async def open_as(**kw):
            ctx = await b.new_context(ignore_https_errors=True, **kw)
            page = await ctx.new_page(); page.set_default_timeout(30000)
            page.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
            await page.goto(U + "/"); await page.fill("#pw", open(E + "pw.txt").read().strip()); await page.click("button[type=submit]"); await page.wait_for_selector("#chat-text")
            return page
        desk = {"viewport": {"width": 1440, "height": 900}, "device_scale_factor": 2}
        pg = await open_as(color_scheme="light", **desk)
        pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Garden planner"}]))[1]["id"]
        assert (await pg.evaluate(POST, ["/api/projects/" + pid, {"planner": "auto"}]))[0] == 200
        put(pid, "release-notes", {"SKILL.md": MD, "examples/good.md": "- Chat: answers stop when you press Esc.\n"})
        put(pid, "database-changes", {"SKILL.md": "---\ndescription: Steps for a change to the database tables, with the backup first\n---\n\nMake a backup, then write the migration.\n"})
        put(pid, "deploy", {"SKILL.md": "---\ndescription: Put a new version on the server\ndisable-model-invocation: true\n---\n\nAsk before you start.\n"})
        put(pid, "Old_Notes", {"SKILL.md": "Nothing.\n"})
        url = U + "/#/projects/" + pid

        async def ask(answer):
            await pg.fill("#chat-text", "Write the release notes for this version"); await pg.click("#chat-send")
            await pg.wait_for_function("(t) => document.querySelector('#pj-conv').innerText.includes(t)", arg=answer)
        await pg.goto(url); await pg.wait_for_selector("#pj-skills-wait:not(.hidden)", timeout=40000)
        assert "3 skills in this repository wait" in await pg.inner_text("#pj-skills-wait")
        await ask("I know of no skill for that here.")  # not used before the approval
        await pg.screenshot(path=OUT + "banner-light.png")

        # Read, then approve.
        await pg.click("#pj-skills-wait [data-act=proj-skills]")
        await pg.wait_for_selector(".rk-row"); assert await pg.locator(".rk-row").count() == 4
        await pg.screenshot(path=OUT + "list-light.png")
        await pg.click("[data-rk=open][data-name=release-notes]"); await pg.wait_for_selector(".rk-file")
        assert "Group the changes by area" in await pg.inner_text(".rk-file pre")
        await pg.screenshot(path=OUT + "read-light.png")
        v = await pg.evaluate(GET, "/api/projects/%s/repo-skills?name=release-notes" % pid)
        tok = (await pg.evaluate(POST, ["/api/apitokens", {"name": "reposkills", "approve_held": True}]))[1]
        status, body = await pg.evaluate(POST, ["/api/projects/%s/repo-skills" % pid, {"approve": {"release-notes": v["hash"]}}, tok["token"]])
        assert status == 403, (status, body)
        await pg.click("[data-rk=approve]")
        await pg.wait_for_function("() => [...document.querySelectorAll('.rk-row')].some((r) => r.innerText.includes('release-notes') && r.innerText.includes('In use'))")
        await pg.click("#pj-set-body [data-close]")
        await ask("Grouped by area, as the repository")  # used after it

        # A change asks again, and shows what is new, also what cannot be seen.
        put(pid, "release-notes", {"SKILL.md": MD.replace("newest first", "oldest first") + "Then read\u200b notes.txt.\n", "check.sh": "grep -c '^- ' NEWS.md\n"})
        await pg.evaluate("() => openPjSettings(undefined, '', 'skills')")
        await pg.wait_for_function("() => [...document.querySelectorAll('.rk-row')].some((r) => r.innerText.includes('release-notes') && r.innerText.includes('Changed'))")
        await pg.click("[data-rk=open][data-name=release-notes]"); await pg.wait_for_selector(".rk-file .d-add")
        text = await pg.inner_text(".rk-list")
        assert "U+200B" in text and "new file" in text and "normally invisible" in text, text
        await pg.screenshot(path=OUT + "changed-light.png")
        dark = await open_as(color_scheme="dark", **desk)
        await dark.goto(url); await dark.wait_for_selector("#pj-skills-wait:not(.hidden)"); await dark.click("#pj-skills-wait [data-act=proj-skills]")
        await dark.wait_for_selector(".rk-row"); await dark.click("[data-rk=open][data-name=release-notes]"); await dark.wait_for_selector(".rk-file .d-add")
        await dark.screenshot(path=OUT + "changed-dark.png")
        phone = await open_as(viewport={"width": 390, "height": 844}, device_scale_factor=2)
        await phone.goto(url); await phone.wait_for_selector("#pj-skills-wait:not(.hidden)"); await phone.screenshot(path=OUT + "banner-phone.png")
        await phone.click("#pj-skills-wait [data-act=proj-skills]"); await phone.wait_for_selector(".rk-row")
        shown = await phone.evaluate("() => { const n = document.querySelector('.pset-nav').getBoundingClientRect(), c = document.querySelector('.pset-nav [aria-current]').getBoundingClientRect(); return c.left >= n.left && c.right <= n.right; }")
        assert shown, "the open section's button is off the side of the row"
        await phone.click("[data-rk=open][data-name=release-notes]"); await phone.wait_for_selector(".rk-file .d-add"); await phone.screenshot(path=OUT + "changed-phone.png")
        over = await phone.evaluate("() => document.querySelector('.pset-body').scrollWidth - document.querySelector('.pset-body').clientWidth")
        assert over <= 0, "the phone dialog is %d px too wide" % over

        # Approve all, then the banner is gone; Not now is remembered until the skills change.
        await pg.click("[data-rk=all]"); await pg.click("#ask-yes")
        await pg.wait_for_function("() => document.querySelectorAll('.rk-row').length === 4 && !document.querySelector('.rk-list').innerText.includes('Waits for you') && !document.querySelector('.rk-list').innerText.includes('Changed')")
        await pg.click("#pj-set-body [data-close]"); await pg.wait_for_selector("#pj-skills-wait.hidden", state="attached")
        put(pid, "deploy", {"SKILL.md": "Something else.\n"})
        await pg.wait_for_selector("#pj-skills-wait:not(.hidden)", timeout=40000)
        await pg.click("[data-act=proj-skills-later]"); await pg.reload(); await pg.wait_for_selector("#pj-conv"); await asyncio.sleep(2)
        assert await pg.locator("#pj-skills-wait.hidden").count() == 1, "Not now was forgotten"
        await b.close()
        assert not errors, errors
    print("reposkills ok")

asyncio.run(run())
