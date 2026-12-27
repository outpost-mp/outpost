# Dictation and audio files: POST /api/speech/transcribe through the real controller and a node running the stub
# llama-server (the speech model and its projector are pushed, the speech server starts), the microphone button
# with a fake microphone (Chromium and Firefox), and a 70 second audio file attached as a transcript document.
import asyncio, base64, json, math, os, ssl, struct, urllib.request, http.cookiejar
E_ = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E_ + "shots/speech/"
os.makedirs(S, exist_ok=True)
from playwright.async_api import async_playwright
from pwlaunch import BROWSER, launch, permissions, console_noise
U = "https://127.0.0.1:18460"
pw = open(E_ + "pw.txt").read().strip()
op = urllib.request.build_opener(urllib.request.HTTPSHandler(context=ssl._create_unverified_context()), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
def call(path, body=None):
    r = urllib.request.Request(U + path, json.dumps(body).encode() if body is not None else None, {"Content-Type": "application/json"})
    try: return 200, json.load(op.open(r, timeout=120))
    except urllib.error.HTTPError as e: return e.code, json.loads(e.read() or b"{}")
def wav(secs, rate=16000, ch=1, tone=False):
    n = int(secs * rate) * ch * 2
    body = b"".join(struct.pack("<h", int(8000 * math.sin(i * 0.1))) * ch for i in range(int(secs * rate))) if tone else b"\x00" * n
    h = b"RIFF" + struct.pack("<I", 36 + n) + b"WAVEfmt " + struct.pack("<IHHIIHH", 16, 1, ch, rate, rate * ch * 2, ch * 2, 16) + b"data" + struct.pack("<I", n)
    return h + body
call("/api/login", {"password": pw})

code, st = call("/api/state")
assert st["speech_ready"] is True, "the seeded speech model on an online node makes speech ready"
code, r = call("/api/speech/transcribe", {"audio": base64.b64encode(wav(2)).decode()})
assert code == 200 and r["text"].startswith("hello from the stub") and r["model"] == "qwen3-asr-0.6b-q8", (code, r)
assert call("/api/speech/transcribe", {"audio": base64.b64encode(wav(1, ch=2)).decode()})[0] == 400
assert call("/api/speech/transcribe", {"audio": "nope"})[0] == 400
assert call("/api/speech/transcribe", {"audio": base64.b64encode(wav(0.05)).decode()})[1]["text"] == ""
# the speech model is not a chat model
code, ms = call("/api/models")
row = [m for m in (ms.get("models") if isinstance(ms, dict) else ms) if m["name"] == "qwen3-asr-0.6b-q8"][0]
assert row.get("speech") and not row.get("vision"), row

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None,
                                    args=["--use-fake-device-for-media-stream", "--use-fake-ui-for-media-stream"])
        errs = []
        for scheme, vp in [("light", (1200, 800)), ("dark", (390, 800))]:
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": vp[0], "height": vp[1]}, color_scheme=scheme, permissions=permissions("microphone"))
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            pg.on("console", lambda m: errs.append(m.text) if m.type == "error" and not console_noise(m.text) and "401" not in m.text else None)
            await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]")
            await pg.wait_for_selector("#tile-nodes, #side-tasks"); await pg.wait_for_timeout(1500)
            await pg.goto(U + "/#/chat"); await pg.wait_for_selector("#chat-text", state="visible"); await pg.wait_for_timeout(2500)
            mic = pg.locator("#chat-mic")
            assert await mic.is_visible(), "the microphone shows when a speech model is ready"
            if BROWSER != "webkit":  # no fake microphone there
                await pg.fill("#chat-text", "Note:")
                await mic.click(); await pg.wait_for_selector("#chat-mic.rec"); await pg.wait_for_timeout(1500)
                await pg.screenshot(path=S + f"recording-{scheme}-{vp[0]}.png")
                await mic.click()
                for _ in range(240):
                    if "hello from the stub" in await pg.input_value("#chat-text"): break
                    await pg.wait_for_timeout(250)
                v = await pg.input_value("#chat-text"); assert v.startswith("Note: hello from the stub"), v
                assert not await pg.locator("#chat-mic.rec").count(), "recording stopped"
                await pg.screenshot(path=S + f"dictated-{scheme}-{vp[0]}.png")
            if scheme == "light":
                # an audio file becomes a transcript document: 70 s is three pieces
                await pg.fill("#chat-text", "Summarise this.")
                await pg.set_input_files("#chat-file", files=[{"name": "team call.wav", "mimeType": "audio/wav", "buffer": wav(70, tone=True)}])
                chip = pg.locator(".doc-chip", has_text="team call transcript.txt")
                await chip.wait_for(); await pg.wait_for_selector(".doc-chip.pasted", timeout=60000)
                t = await chip.inner_text(); assert "3 lines" in t, t
                await pg.screenshot(path=S + "transcript-light.png")
                await chip.click(); await pg.wait_for_selector("#modal-paste:not(.hidden)")
                assert (await pg.input_value("#paste-text")).count("hello from the stub") == 3
                await pg.click("#paste-remove")
            await ctx.close()
        assert not errs, errs
        await b.close()
asyncio.run(main())
print("speech ok")
