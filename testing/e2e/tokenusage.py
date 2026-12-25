# Usage page: what each API token's apps used this month, with the rest of the local answers below; names of revoked tokens stay.
import asyncio, json, os, ssl, urllib.request
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
D = os.path.abspath(os.environ.get("OUTPOST_E2E_DIR", ".")) + "/"
U = "https://127.0.0.1:18460"
def ask(path, token, body):
    req = urllib.request.Request(U + path, json.dumps(body).encode(), {"Content-Type": "application/json", "Authorization": "Bearer " + token})
    op = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPSHandler(context=ssl._create_unverified_context()))
    return json.load(op.open(req, timeout=120))
msgs = [{"role": "user", "content": "hello"}]

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        pg = await b.new_page(ignore_https_errors=True, viewport={"width": 1280, "height": 900})
        errs = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U)
        await pg.fill("#pw", open(D + "pw.txt").read().strip()); await pg.click("button[type=submit]"); await pg.wait_for_selector("#side-tasks")
        call = lambda path, body=None, method="POST": pg.evaluate("([p, m, b]) => fetch(p, {method: m, headers: {'Content-Type': 'application/json'}, body: b && JSON.stringify(b)}).then((r) => r.json())", [path, method, body])
        old = {t["id"] for t in (await call("/api/spending", method="GET")).get("tokens", [])}
        editor = await call("/api/apitokens", {"name": "Editor <b>", "scope": "chat"})
        script = await call("/api/apitokens", {"name": "Night script", "scope": "chat"})
        idle = await call("/api/apitokens", {"name": "Never used", "scope": "chat"})
        used = [(await asyncio.to_thread(ask, "/v1/chat/completions", editor["token"], {"model": "auto", "messages": msgs}))["usage"] for _ in range(2)]
        await asyncio.to_thread(ask, "/v1/messages", script["token"], {"model": "auto", "max_tokens": 50, "messages": msgs})
        await call("/api/apitokens/" + script["id"], method="DELETE")
        rows = {t["id"]: t for t in (await call("/api/spending", method="GET"))["tokens"] if t["id"] not in old}
        assert set(rows) == {editor["id"], script["id"]}, rows
        e = rows[editor["id"]]
        assert (e["calls"], e["in"], e["out"]) == (2, sum(u["prompt_tokens"] for u in used), sum(u["completion_tokens"] for u in used)), (e, used)
        assert rows[script["id"]]["revoked"] and not e.get("revoked"), rows
        await pg.goto(U + "/#/spending")
        row = pg.locator("#sp-tokens tbody tr", has_text="Editor <b>")
        await row.wait_for()
        assert await row.locator("td").nth(1).inner_text() == "2", "the row shows another count"
        assert "(revoked)" in await pg.locator("#sp-tokens tbody tr", has_text="Night script").inner_text()
        assert await pg.locator("#sp-tokens", has_text="Never used").count() == 0
        await pg.set_viewport_size({"width": 390, "height": 844})
        assert await pg.evaluate("document.documentElement.scrollWidth <= innerWidth"), "the page scrolls sideways on a phone"
        await call("/api/apitokens/" + editor["id"], method="DELETE"); await call("/api/apitokens/" + idle["id"], method="DELETE")
        assert not errs, errs
        await b.close()

asyncio.run(main())
print("TOKENUSAGE OK")
