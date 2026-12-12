"""Browser choice for the e2e scripts.

OUTPOST_E2E_BROWSER picks the engine: chromium (default), firefox or webkit. Chromium keeps the
executable path and flags each script passes; Firefox and WebKit use Playwright's own builds and
drop the Chromium-only flags. Scripts that need a Chromium-only feature (a CDP session, for one)
check BROWSER and skip that part.
"""
import os

BROWSER = os.environ.get("OUTPOST_E2E_BROWSER", "chromium").strip().lower() or "chromium"


async def launch(p, **kw):
    if BROWSER == "chromium":
        return await p.chromium.launch(**kw)
    kw.pop("executable_path", None)
    kw.pop("args", None)
    if BROWSER == "firefox":
        # Chromium's --use-fake-device-for-media-stream and --use-fake-ui-for-media-stream
        kw.setdefault("firefox_user_prefs", {"media.navigator.streams.fake": True, "media.navigator.permission.disabled": True})
    return await getattr(p, BROWSER).launch(**kw)


def permissions(*names):
    """Context permissions the engine knows: Firefox has no "microphone" permission to grant
    (launch() turns its prompt off instead)."""
    return [n for n in names if not (BROWSER == "firefox" and n == "microphone")]


def console_noise(text):
    """Console errors that only say a request was cut off on purpose (a script that aborts the state
    stream, a page that navigates): Chromium logs ERR_FAILED, Firefox "can't establish a connection"."""
    return "ERR_FAILED" in text or "establish a connection" in text or "was interrupted while the page was loading" in text


async def grant_clipboard(ctx, **kw):
    """Allow clipboard reads and writes where the engine has those permissions (Chromium and WebKit
    name them; Firefox lets a page write after a click and read in automation without asking)."""
    try:
        await ctx.grant_permissions(["clipboard-read", "clipboard-write"], **kw)
    except Exception:
        pass
