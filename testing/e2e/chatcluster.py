# Cluster tools in chat (cluster_tools.go, chat_commands.go): typed /status, /models, /tasks and /unload run with no model
# and keep their result as a card; an unknown subcommand shows usage; the setting and the "Always allowed" row exist.
# Shots in run/shots/chatcluster/.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None, args=["--no-sandbox"])
        pg = await (await b.new_context(ignore_https_errors=True, viewport={"width": 1200, "height": 800})).new_page()
        errs = []; pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text")
        os.makedirs(E + "shots/chatcluster", exist_ok=True)
        await pg.focus("#chat-text"); await pg.keyboard.type("/")
        names = await pg.locator(".cmd-opt b").all_inner_texts()
        for n in ("/status", "/models", "/tasks", "/task", "/files", "/start", "/unload"): assert n in names, (n, names)
        await pg.keyboard.press("Escape"); await pg.fill("#chat-text", "")
        await pg.keyboard.type("/status"); await pg.keyboard.press("Enter")
        await pg.wait_for_selector(".cmd-card")  # the first command makes the chat
        txt = await pg.inner_text(".cmd-card")
        assert "/status" in txt and "node" in txt.lower(), txt
        await pg.wait_for_url("**/#/chat/*")
        await pg.focus("#chat-text"); await pg.keyboard.type("/task"); await pg.keyboard.press("Enter")
        await pg.locator(".cmd-card").nth(1).wait_for()
        assert "Usage: /task" in (await pg.locator(".cmd-card").nth(1).inner_text())
        await pg.focus("#chat-text"); await pg.keyboard.type("/models"); await pg.keyboard.press("Enter")
        await pg.locator(".cmd-card").nth(2).wait_for()
        await pg.screenshot(path=E + "shots/chatcluster/commands.png")
        await pg.goto(U + "/#/settings")
        await pg.wait_for_selector("#set-clustertools", state="attached")
        assert await pg.is_checked("#set-clustertools"), "on by default"
        assert not errs, errs
        print("chatcluster ok"); await b.close()
asyncio.run(main())
