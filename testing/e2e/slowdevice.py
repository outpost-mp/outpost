# The web UI on a slow laptop and a slow phone: the processor slowed down (RATE, 4 by default) on a page with 14 nodes, 500
# tasks, 400 chats and a chat of 400 messages, made up in the browser (slowbed.js). Run after `sh testing/e2e/run.sh up`.
#
# The limits are mostly counts, which are the same on every machine: how often the page is laid out, how many messages
# are drawn again, how much is downloaded and kept. Seconds are printed, and only fail when they are far off. The one share
# of time with a limit, how busy the page is while an answer is written, is 100% when something redraws all the time and
# about 20% when nothing does. HOURS=1 is how long a page is left open (its pushes come at once, not once a second).
import asyncio, os, sys, time
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise, BROWSER
U = "https://127.0.0.1:18460"
RATE, HOURS = float(os.environ.get("RATE", "4")), float(os.environ.get("HOURS", "1"))
pw = open(E + "pw.txt").read().strip()
BED = open(os.path.join(os.path.dirname(os.path.abspath(__file__)), "slowbed.js"), encoding="utf-8").read()
SIZES = {"laptop": {"viewport": {"width": 1440, "height": 900}},
         "phone": {"viewport": {"width": 390, "height": 844}, "device_scale_factor": 2, "is_mobile": True, "has_touch": True}}
failed = []

async def run(b, size):
    ctx = await b.new_context(ignore_https_errors=True, **SIZES[size]); await ctx.add_init_script(BED)
    pg = await ctx.new_page(); errs = []
    pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
    rows = lambda: pg.wait_for_selector("#side-tasks .side-task", state="attached")
    await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("#login button[type=submit]"); await rows()
    cdp = await ctx.new_cdp_session(pg)
    await cdp.send("Performance.enable"); await cdp.send("Network.enable")

    async def metrics(): return {m["name"]: m["value"] for m in (await cdp.send("Performance.getMetrics"))["metrics"]}
    async def during(f):  # what the page did while f ran
        a, t = await metrics(), time.time(); out = await f(); c = await metrics()
        return out, {"layouts": int(c["LayoutCount"] - a["LayoutCount"]), "busy": (c["TaskDuration"] - a["TaskDuration"]) / (time.time() - t), "work": (c["TaskDuration"] - a["TaskDuration"]) * 1000}
    def check(what, value, limit, unit=""):
        ok = value <= limit
        print(f"{size:7s} {what:58s} {value:8.1f} {unit:3s} (limit {limit}){'' if ok else '   TOO MUCH'}", flush=True)
        if not ok: failed.append(f"{size}: {what}: {value:.1f} {unit}, limit {limit}")

    # First load, on a slow link: 1.6 Mbit/s and 150 ms there and back.
    await cdp.send("Emulation.setCPUThrottlingRate", {"rate": RATE})
    await cdp.send("Network.emulateNetworkConditions", {"offline": False, "latency": 150, "downloadThroughput": 2e5, "uploadThroughput": 2e5})
    got = []; cdp.on("Network.loadingFinished", lambda e: got.append(e["encodedDataLength"]))
    await pg.goto("about:blank"); t = time.time(); await pg.goto(U + "/#/chat", wait_until="commit"); await rows(); first = time.time() - t
    await pg.wait_for_timeout(1500)
    check("first load on a slow link, until the lists show", first, 15, "s")
    check("downloaded for it", sum(got) / 1024, 600, "KB")
    await cdp.send("Network.emulateNetworkConditions", {"offline": False, "latency": 0, "downloadThroughput": -1, "uploadThroughput": -1})

    async def open_page(name):
        await pg.evaluate("(h) => { location.hash = h; }", "#/" + name); await pg.wait_for_timeout(700)
    for name in ["nodes", "models", "projects", "settings", "scheduled", "chat"]:
        _, d = await during(lambda: open_page(name)); check(f"open {name}: layouts ({d['work']:.0f} ms of work)", d["layouts"], 25)

    async def long_chat():
        t = time.time(); await pg.evaluate("location.hash = '#/chat/chat_s0'"); await pg.wait_for_selector("#chat-msgs .chat-answer"); await pg.evaluate("document.body.offsetHeight"); return time.time() - t
    s, d = await during(long_chat); check("open a chat of 400 messages", s, 6, "s")
    await pg.wait_for_timeout(500)

    keys = "typedinalongchat"
    async def typing():
        for ch in keys: await pg.keyboard.press(ch); await pg.wait_for_timeout(50)
        await pg.wait_for_timeout(200)
    await pg.focus("#chat-text"); await pg.keyboard.press("x"); await pg.wait_for_timeout(300)
    _, d = await during(typing); check("layouts for each key typed", d["layouts"] / len(keys), 2.2)
    assert await pg.input_value("#chat-text") == "x" + keys

    # A message goes out: the messages before it are not drawn again, and neither are they when the answer is there.
    drawn = await pg.evaluate("""async () => {
      let n = 0; const o = new MutationObserver((l) => l.forEach((m) => { if (m.target.id === 'chat-msgs') n += m.addedNodes.length; })); o.observe($('chat-msgs'), { childList: true });
      const idle = () => [...document.querySelectorAll('#chat-msgs [data-regen]')].every((x) => !x.disabled);
      if (!idle()) throw new Error('Regenerate is greyed out in a chat at rest');
      bed.busy = chatCur.busy = 'answering'; chatCur.messages.push({ id: 'mnew', role: 'user', text: 'one more', at: new Date().toISOString() }); chatRender();
      if (idle()) throw new Error('Regenerate can be pressed while an answer is written');
      $('chat-msgs').scrollTop = 1e9; await new Promise((r) => setTimeout(r, 50)); o.disconnect(); return n; }""")
    check("messages drawn again when one is sent", drawn, 4)

    for fold in ["closed", "open"]:
        if fold == "open": await pg.locator("#chat-live summary").click()
        await pg.evaluate("() => { window.wrote = bed.write(2400, 60); }"); await pg.wait_for_timeout(600)
        _, d = await during(lambda: pg.wait_for_timeout(2500))
        if fold == "closed":
            check("layouts in 2.5 s of an answer being written", d["layouts"], 30); check("how busy the page is meanwhile", d["busy"] * 100, 65, "%")
            assert await pg.evaluate("document.querySelector('#chat-live .wfold-body').childNodes.length") == 0, "the words are drawn although nobody can see them"
        else:
            check("layouts in 2.5 s with the words open", d["layouts"], 60)
        await pg.evaluate("window.wrote")
        await pg.wait_for_timeout(1200)
        if fold == "open":  # what is shown piece by piece is what the whole text would give
            same = await pg.evaluate("() => { const a = document.createElement('div'); a.innerHTML = md(offerStrip(Object.values(chatLive)[0].text)); return [a.innerHTML === document.querySelector('#chat-live .wfold-body').innerHTML, a.children.length]; }")
            assert same[0] and same[1] > 5, f"the words so far are not shown as written: {same}"
        if fold == "closed": await pg.evaluate("bed.end()"); await pg.wait_for_timeout(100)
    await pg.evaluate("() => { bed.end(); bed.busy = ''; return chatLoad('chat_s0'); }")

    # Left open: an hour of pushes, with a look at each page now and then.
    await cdp.send("Emulation.setCPUThrottlingRate", {"rate": 1})
    async def kept():
        await cdp.send("HeapProfiler.collectGarbage"); await cdp.send("HeapProfiler.collectGarbage"); m = await metrics()
        return m["JSHeapUsedSize"] / 1e6, m["Nodes"], m["JSEventListeners"]
    async def look_around():
        for name in ["nodes", "models", "chat/chat_s0"]: await pg.evaluate("(h) => { location.hash = h; }", "#/" + name); await pg.wait_for_timeout(500)
    await look_around(); was = await kept(); beats = await pg.evaluate("bed.beat")
    for _ in range(4):
        await pg.evaluate("location.hash = '#/nodes'"); await pg.wait_for_timeout(300)
        await pg.evaluate("async (n) => { for (let i = 0; i < n; i++) { bed.push(); if (i % 3 === 0) await new Promise((r) => setTimeout(r)); } }", int(HOURS * 900))
        await look_around()
    assert await pg.evaluate("bed.beat") - beats >= int(HOURS * 900) * 4, "the pushes did not arrive"
    now = await kept()
    print(f"{size:7s} kept before {was[0]:.1f} MB, {was[1]:.0f} nodes, {was[2]:.0f} listeners; after {now[0]:.1f} MB, {now[1]:.0f}, {now[2]:.0f}")
    check(f"more memory after {HOURS:g} h", now[0] - was[0], 4, "MB"); check("more elements kept", now[1] - was[1], 3000); check("more listeners kept", now[2] - was[2], 60)
    await ctx.close()
    assert not errs, errs

async def main():
    if BROWSER != "chromium": print("slowdevice: only Chromium can slow itself down and count its layouts; left out"); return
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        for size in os.environ.get("SIZES", "laptop,phone").split(","): await run(b, size)
        await b.close()
    assert not failed, failed
    print("slowdevice: ok")
asyncio.run(main())
