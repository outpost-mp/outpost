# Import from other apps: add a made-up Claude and ChatGPT export with settings of coding tools, look through what was
# found, pick, import, see it in Settings, Skills and Projects, import again, set up a connector, take the chats back.
import asyncio, io, json, os, zipfile
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/importapps/"
os.makedirs(S, exist_ok=True)
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
PROJ = "0f6b1c1e-2222-4a4a-9b9b-000000000001"
TITLES = ["Compost for beginners", "Trip to the coast", "Regex for dates", "Letter to the landlord", "Sourdough timing", "Explain a mortgage"]

def zipped(files):
    b = io.BytesIO()
    with zipfile.ZipFile(b, "w", zipfile.ZIP_DEFLATED) as z:
        for n, t in files.items(): z.writestr(n, t if isinstance(t, str) else json.dumps(t))
    return b.getvalue()

def claude():
    chats = [{"uuid": "c%03d" % i, "name": TITLES[i % 6] + ("" if i < 6 else " %d" % (i // 6 + 1)), "created_at": "2026-%02d-%02dT10:00:00Z" % (12 - i % 12, 28 - i % 28),
              "updated_at": "2026-%02d-%02dT10:00:00Z" % (12 - i % 12, 28 - i % 28), "chat_messages": [
                  {"sender": "human", "text": "Question %d <img src=x onerror=alert(1)>" % i}, {"sender": "assistant", "text": "Answer %d" % i}]} for i in range(160)]
    chats[0]["name"] = "<img src=x onerror=window.hacked=1> Compost"
    return zipped({"conversations.json": chats, "users.json": [],
        "projects/%s.json" % PROJ: {"uuid": PROJ, "name": "Garden shed", "prompt_template": "Use metric measures. Ask before you change the drawing.",
            "docs": [{"filename": "measurements.md", "content": "3 m by 2 m"}, {"filename": "parts.md", "content": "12 boards"}]},
        "memories.json": [{"conversations_memory": "- Prefers short answers.\n- Cooks for a family of four.\n- Writes Go and plain JavaScript.",
            "project_memories": {PROJ: "- The shed is painted red."}}]})

def chatgpt():
    def n(i, parent, role, text, kids, hidden=None):
        m = {"author": {"role": role}, "create_time": 1767000000 + i, "content": {"content_type": "text", "parts": [text]}, "metadata": {}}
        if hidden: m["content"] = hidden; m["metadata"] = {"is_visually_hidden_from_conversation": True}
        return {"id": str(i), "parent": parent, "children": kids, "message": m}
    ctx = {"content_type": "user_editable_context", "user_profile": "I teach physics.", "user_instructions": "Use plain words and give one example."}
    return zipped({"conversations.json": [{"id": "g1", "title": "Pendulum demo", "create_time": 1767000000, "update_time": 1767000100, "current_node": "3",
        "mapping": {"1": n(1, None, "user", "", ["2"], ctx), "2": n(2, "1", "user", "How long is a 1 s pendulum?", ["3"]), "3": n(3, "2", "assistant", "About 25 cm.", [])}}]})

FILES = [
    {"name": "claude-export.zip", "mimeType": "application/zip", "buffer": claude()},
    {"name": "chatgpt-export.zip", "mimeType": "application/zip", "buffer": chatgpt()},
    {"name": "settings.zip", "mimeType": "application/zip", "buffer": zipped({".claude/skills/release-notes/SKILL.md": "---\nname: release-notes\ndescription: Writes release notes from a list of changes.\n---\nGroup the changes."})},
    {"name": "CLAUDE.md", "mimeType": "text/markdown", "buffer": b"# My rules\n\nKeep functions short. Run the tests before you say that you are done."},
    {"name": "mcp.json", "mimeType": "application/json", "buffer": json.dumps({"mcpServers": {
        "Home hub": {"url": "https://192.0.2.20:8123/mcp", "headers": {"X-Hub-Key": "SECRET-1"}},
        "clock": {"command": "uvx", "args": ["mcp-server-time"], "env": {"CLOCK_KEY": "SECRET-2"}}}}).encode()},
]

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 900}, color_scheme="light", device_scale_factor=2)
        pg = await ctx.new_page()
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        async def shots(name):
            for w, h, tag in [(1280, 1300, ""), (390, 1100, "-phone")]:
                await pg.set_viewport_size({"width": w, "height": h})
                for scheme in ["light", "dark"]:
                    await pg.emulate_media(color_scheme=scheme); await pg.wait_for_timeout(150)
                    await pg.evaluate("$('set-import').scrollIntoView({block: 'start'})"); await pg.wait_for_timeout(100)
                    await pg.screenshot(path=S + "%s%s-%s.png" % (name, tag, scheme))
                wide = await pg.evaluate("document.documentElement.scrollWidth - innerWidth")
                assert wide <= 0, "%s%s is %d px too wide" % (name, tag, wide)
            await pg.set_viewport_size({"width": 1280, "height": 900}); await pg.emulate_media(color_scheme="light")
        async def section():
            await pg.goto(U + "/#/settings"); await pg.wait_for_timeout(600)
            await pg.click("#set-nav a[href='#set-import']"); await pg.wait_for_selector("#ia-body > *")
        async def add(files):
            await pg.set_input_files("#ia-file", files)
            await pg.wait_for_selector("[data-ia=go]", timeout=60000)
        await pg.goto(U + "/")
        await pg.fill("#pw", pw); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#side-tasks")
        await section()
        await pg.evaluate("api('/api/import', {method: 'DELETE'})"); await pg.reload(); await section()
        await shots("start")

        # A file with nothing in it says so and leaves the page as it was.
        await pg.set_input_files("#ia-file", [{"name": "x.json", "mimeType": "application/json", "buffer": b"{}"}])
        await pg.wait_for_selector("#ia-body .cp-box.warn")
        assert await pg.locator("#ia-drop").count() == 1

        # Of a folder, sign-ins and logs stay on the computer.
        left = await pg.evaluate("""() => iaFilter(['.claude/CLAUDE.md', '.claude/.credentials.json', '.claude/projects/x/log.jsonl', '.claude/skills/a/SKILL.md', '.claude/skills/a/run.py',
            '.claude/skills/a/.env', '.codex/auth.json', '.codex/config.toml', '.claude/plugins/p/skills/b/SKILL.md', 'id_rsa'].map((x) => ({name: x.split('/').pop(), webkitRelativePath: x.includes('/') ? x : ''}))).map((f) => f.webkitRelativePath)""")
        assert left == [".claude/CLAUDE.md", ".claude/skills/a/SKILL.md", ".claude/skills/a/run.py", ".codex/config.toml"], left

        await add(FILES)
        body = await pg.inner_text("#ia-body")
        assert "SECRET" not in await pg.content()
        assert not await pg.evaluate("window.hacked"), "a title was drawn as markup"
        for t in ["Keep functions short", "I teach physics"]:
            assert any(t in v for v in await pg.eval_on_selector_all("#ia-body textarea", "l => l.map(x => x.value)")), t
        for t in ["Garden shed", "Prefers short answers.", "161 of 161 selected", "Home hub", "X-Hub-Key", "CLOCK_KEY"]:
            assert t in body, (t, body)
        await shots("review")
        # Filter, then only the shown ones are taken out.
        await pg.type("#ia-q", "sourdough")
        assert await pg.evaluate("document.activeElement.id") == "ia-q", "the filter box lost the cursor"
        n = await pg.locator("[data-ia-sec=chat] .ia-row").count()
        assert 0 < n <= 30, n
        await pg.click("[data-ia=none][data-k=chat]"); await pg.fill("#ia-q", "")
        assert "of 161 selected" in await pg.inner_text("#ia-n-chat") and "161 of 161" not in await pg.inner_text("#ia-n-chat")
        await pg.click("[data-ia=more][data-k=chat]")
        assert await pg.locator("[data-ia-sec=chat] .ia-row").count() == 120
        await pg.click("[data-ia=all][data-k=chat]")
        # A project left out takes its fact with it.
        await pg.uncheck("[data-ia-pick=proj]")
        assert await pg.locator("[data-ia-pick=mem]:disabled").count() == 1
        await pg.check("[data-ia-pick=proj]")
        assert await pg.locator("[data-ia-pick=mem]:disabled").count() == 0
        # Instructions that are too long are said before the button works.
        box = pg.locator("#ia-body textarea").first
        was = await box.input_value()
        await box.fill("x" * 20000)
        assert await pg.is_disabled("[data-ia=go]") and "too long" in await pg.inner_text("#ia-sum")
        await box.fill(was)
        # The open import is there after a reload, then it is saved.
        await pg.reload(); await section(); await pg.wait_for_selector("[data-ia=go]")
        await pg.click("[data-ia=go]")
        await pg.wait_for_selector("#ia-body .primary[data-ia=drop]", timeout=60000)
        done = await pg.inner_text("#ia-body")
        assert "161 chats" in done and "1 project" in done and "1 skill" in done and "Not everything" not in done, done
        await shots("done")

        # Set up a connector from it: the form is filled in, without the key.
        await pg.click("[data-ia=server] >> nth=0"); await pg.wait_for_timeout(300)
        assert await pg.input_value("#cn-name") == "Home hub" and await pg.input_value("#cn-hname") == "X-Hub-Key" and await pg.input_value("#cn-hval") == ""
        await pg.locator("#set-conn").screenshot(path=S + "connector-light.png")

        # The same file again: what is here cannot be picked twice.
        await section(); await pg.click("[data-ia=drop]"); await pg.wait_for_selector("#ia-drop")
        assert "161 chats came from other apps" in await pg.inner_text("#ia-body")
        await add(FILES[:1])
        assert await pg.locator("[data-ia-pick=chat]:disabled").count() == 20 and await pg.is_disabled("[data-ia-pick=proj]")
        await pg.click("[data-ia=drop]"); await pg.wait_for_selector("#ia-drop")

        # An imported chat opens and reads as any other, with nothing in it run.
        cid = await pg.evaluate("api('/api/chats?archived=1').then(r => JSON.stringify(r))")
        assert "Pendulum demo" in cid, cid[:400]

        await pg.click("[data-ia=chats-del]"); await pg.wait_for_selector("#ask-yes")
        await pg.click("#ask-yes")
        await pg.wait_for_function("() => !document.querySelector('[data-ia=chats-del]')", timeout=30000)
        sk = [s for s in (await pg.evaluate("api('/api/skills')"))["skills"] if s["name"] == "release-notes"]
        assert len(sk) == 1 and not sk[0]["enabled"], sk
        await pg.evaluate("(id) => api('/api/skills/' + id, {method: 'DELETE'})", sk[0]["id"])
        # leave the rig as it was for the scripts after this one
        await pg.evaluate("""async () => { for (const m of (await api('/api/memory')).memories || []) await api('/api/memory/' + m.id, {method: 'DELETE'}); }""")
        assert not errs, errs
        assert not await pg.evaluate("window.hacked")
        await b.close()
        print("importapps OK")

asyncio.run(main())
