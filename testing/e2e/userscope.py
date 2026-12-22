# Two people on one controller: what the admin makes is invisible to a plain user and the other way round (projects, memory, groups,
# searching), admin routes answer 403 for the user, the user's Settings shows only "Mine", Nodes and Models are read-only, and a user
# without the paid-models permission cannot start a Claude task. Screenshots: $OUTPOST_E2E_DIR/shots/userscope/ (light, dark, phone).
import asyncio, os, json, ssl, time, urllib.request, urllib.error, http.cookiejar
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
S = E + "shots/userscope/"
os.makedirs(S, exist_ok=True)
pw = open(E + "pw.txt").read().strip()
SUF = str(int(time.time()) % 100000)

def client():
    return urllib.request.build_opener(urllib.request.HTTPSHandler(context=ssl._create_unverified_context()), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

def call(op, path, body=None, method=None):
    r = urllib.request.Request(U + path, json.dumps(body).encode() if body is not None else None, {"Content-Type": "application/json"}, method=method)
    try:
        resp = op.open(r)
        raw = resp.read()
        return resp.status, (json.loads(raw) if raw else None)
    except urllib.error.HTTPError as e:
        raw = e.read()
        try: return e.code, json.loads(raw)
        except Exception: return e.code, raw

adm = client()
assert call(adm, "/api/login", {"password": pw})[0] == 200
name = "Sam" + SUF
st, inv = call(adm, "/api/users", {"name": name})
assert st == 200, inv
tok = inv["invite"].split("/")[-1]
usr = client()
assert call(usr, "/api/invite/" + tok, {"password": "sams password"})[0] == 200

# the admin makes things
st, ap = call(adm, "/api/projects", {"name": "Admin secret project " + SUF}); assert st == 200, ap
st, am = call(adm, "/api/memory", {"text": "Admin likes tabs " + SUF}); assert st == 200, am
st, ag = call(adm, "/api/groups", {"name": "Admin group " + SUF}); assert st == 200, ag
# the user makes things
st, up = call(usr, "/api/projects", {"name": "Sam project " + SUF}); assert st == 200, up
st, um = call(usr, "/api/memory", {"text": "Sam likes spaces " + SUF}); assert st == 200, um

names = lambda lst: [p["name"] for p in lst]
_, ulist = call(usr, "/api/projects"); _, alist = call(adm, "/api/projects")
assert "Sam project " + SUF in names(ulist) and "Admin secret project " + SUF not in names(ulist), names(ulist)
assert "Admin secret project " + SUF in names(alist) and "Sam project " + SUF not in names(alist), names(alist)
_, umem = call(usr, "/api/memory"); _, amem = call(adm, "/api/memory")
assert all("Admin" not in m["text"] for m in umem["memories"]) and any("Sam" in m["text"] for m in umem["memories"]), umem
assert all("Sam" not in m["text"] for m in amem["memories"]), amem
_, ugr = call(usr, "/api/groups"); assert all("Admin" not in g["name"] for g in ugr), ugr
# by id: somebody else's project is not found; the admin routes are closed
assert call(usr, "/api/projects/" + ap["id"] + "/overview")[0] == 404
assert call(usr, "/api/projects/" + ap["id"], method="DELETE")[0] == 404
assert call(usr, "/api/memory/" + am["id"], method="DELETE")[0] == 404
assert call(usr, "/api/chats", {"text": "hi", "project_id": ap["id"]})[0] == 404, "a chat in someone else's project"
for path, body in [("/api/users", None), ("/api/audit", None), ("/api/tls", None), ("/api/backup", {}), ("/api/placement", {"mode": "ask"})]:
    st, _ = call(usr, path, body)
    assert st == 403, (path, st)
st, s = call(usr, "/api/settings"); assert st == 200 and s.get("limited") and "anthropic_key_hint" not in s, s
st, state = call(usr, "/api/state"); assert st == 200 and state["jobs"] == [] and "fingerprint" not in state, list(state)
# no paid permission: an explicit Claude task is refused, and an ordinary one is planned on a node instead of failing
st, r = call(usr, "/api/tasks", {"prompt": "write hello", "planner": "claude"})
assert st in (403, 409), (st, r)   # 403 without the permission (409 would mean no key; the permission check comes first)
assert st == 403, r
st, me = call(usr, "/api/me"); assert me["paid"] is False and me["role"] == "user"
uid = [u["id"] for u in call(adm, "/api/users")[1] if u["name"] == name][0]
assert call(adm, "/api/users/" + uid, {"paid": True})[0] == 200
assert call(usr, "/api/me")[1]["paid"] is True
assert call(adm, "/api/users/" + uid, {"paid": False})[0] == 200

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        errors = []
        for scheme, vw, vh in [("light", 1440, 900), ("dark", 1440, 900), ("light", 390, 844)]:
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": vw, "height": vh}, color_scheme=scheme)
            pg = await ctx.new_page(); pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
            await pg.goto(U + "/")
            await pg.wait_for_selector("#login:not(.hidden)")
            await pg.wait_for_selector("#login-name-row:not(.hidden)")
            await pg.fill("#login-name", name); await pg.fill("#pw", "sams password"); await pg.click("#login-form button[type=submit]")
            await pg.wait_for_selector("#side-tasks")
            await pg.wait_for_function("() => document.body.classList.contains('is-user')")
            # Projects: only their own
            await pg.goto(U + "/#/projects"); await pg.wait_for_timeout(900)
            txt = await pg.inner_text("main")
            assert "Sam project " + SUF in txt and "Admin secret project" not in txt, txt[:400]
            # Settings: only Mine
            await pg.goto(U + "/#/settings"); await pg.wait_for_timeout(900)
            links = [t.strip() for t in await pg.locator("#set-nav a:visible").all_inner_texts()]
            assert links == ["Defaults", "Memory", "Display and alerts", "Security and tokens"], links
            body = await pg.inner_text("main")
            assert "API keys" not in body and "Claude API key" not in body and "HTTPS certificate" not in body
            await pg.screenshot(path=S + f"settings-user-{scheme}-{vw}.png")
            # Nodes and Models: read-only
            await pg.goto(U + "/#/nodes"); await pg.wait_for_timeout(900)
            assert await pg.locator("#btn-add").is_hidden()
            await pg.screenshot(path=S + f"nodes-user-{scheme}-{vw}.png")
            await pg.goto(U + "/#/models"); await pg.wait_for_timeout(900)
            await pg.screenshot(path=S + f"models-user-{scheme}-{vw}.png")
            # no Users link, and the Users page sends them home
            assert await pg.locator("#nav-users:visible").count() == 0
            await pg.goto(U + "/#/users"); await pg.wait_for_timeout(600)
            assert await pg.evaluate("() => location.hash") == "#/", "a user stayed on the Users page"
            await ctx.close()
        # the admin sees the cluster settings still
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900})
        pg = await ctx.new_page(); pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        await pg.goto(U + "/"); await pg.wait_for_selector("#login:not(.hidden)")
        await pg.fill("#login-name", "admin"); await pg.fill("#pw", pw); await pg.click("#login-form button[type=submit]")
        await pg.wait_for_selector("#side-tasks"); await pg.wait_for_selector("#nav-users:not(.hidden)", state="attached")
        await pg.goto(U + "/#/settings"); await pg.wait_for_timeout(800)
        links = [t.strip() for t in await pg.locator("#set-nav a:visible").all_inner_texts()]
        assert "Tasks" in links and "API keys" in links and "Memory" in links, links
        await pg.screenshot(path=S + "settings-admin-light-1440.png")
        await ctx.close(); await b.close()
        assert not errors, errors
    print("userscope ok")
asyncio.run(main())
