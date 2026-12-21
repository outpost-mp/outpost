"""Read-only click-through of a real controller's web UI: every page, button, menu and dialog.

Every request to the controller that is not GET or HEAD is answered 503 in the browser and never
reaches the controller, so clicking Delete, Restart, Update or Save changes nothing. Pages, menus and
dialogs still open, and the pass records what each click would have sent.

Usage (Python Playwright with Chromium; the Gitea lab workflow runs it as stage "uipass"):
  OUTPOST_URL=https://controller.example.local:8443 OUTPOST_TOKEN=<API token, full access> \
    python3 testing/lab_uipass.py [outdir]

OUTPOST_LAB_URL, OUTPOST_LAB_TOKEN and OUTPOST_LAB_FINGERPRINT (the lab workflow's names) work too; with a
fingerprint set, the pass refuses to start unless the controller's certificate matches it.
The token rides as a Bearer header on requests to the controller only, so no password is needed. Routes
that take a browser session only (API tokens, sessions, TLS, backups) answer 401 with a token; those are
listed apart, not as failures.

Writes <outdir>/report.json and report.txt plus a screenshot per page and mode (dark, light, phone).
Env: UIPASS_PAGES (comma list to limit pages), UIPASS_MAX_CLICKS (per page, default 200), UIPASS_DEPTH
(1 = also click every item of each menu or dialog a click opened; default 1).
"""
import hashlib, json, os, re, socket, ssl, sys, time
from urllib.parse import urlparse
from playwright.sync_api import sync_playwright

URL = (os.environ.get("OUTPOST_URL") or os.environ["OUTPOST_LAB_URL"]).rstrip("/")
TOKEN = (os.environ.get("OUTPOST_TOKEN") or os.environ["OUTPOST_LAB_TOKEN"]).strip()
FINGERPRINT = os.environ.get("OUTPOST_LAB_FINGERPRINT", "").replace(":", "").strip().lower()
OUT = (sys.argv[1] if len(sys.argv) > 1 else "uipass-out").rstrip("/") + "/"
os.makedirs(OUT, exist_ok=True)
ORIGIN = "{0.scheme}://{0.netloc}".format(urlparse(URL))
MAX_CLICKS = int(os.environ.get("UIPASS_MAX_CLICKS", "200"))
DEPTH = int(os.environ.get("UIPASS_DEPTH", "1"))
MODES = [("dark", "dark", 1440, 900), ("light", "light", 1440, 900), ("phone", "dark", 390, 844)]
SKIP_TEXT = re.compile(r"^(sign out|log out)$", re.I)
SKIP_SEL = "#btn-logout"
NOISE = re.compile(r"ResizeObserver loop|net::ERR_ABORTED|net::ERR_FAILED|Failed to load resource|read-only pass", re.I)

# Candidates: everything a person can click. Hidden, disabled and iframe content are left out.
CANDIDATES_JS = r"""
(skipSel) => {
  const sel = 'button, a[href], summary, [role=button], [role=menuitem], [role=tab], [role=option], [data-act], [onclick], label.switch, .tb, .chip, .side-row';
  const seen = new Map(); const out = [];
  for (const el of document.querySelectorAll(sel)) {
    if (el.closest(skipSel)) continue;
    if (el.matches('[disabled], [aria-disabled=true]')) continue;
    const r = el.getBoundingClientRect(); const cs = getComputedStyle(el);
    if (r.width < 2 || r.height < 2 || cs.visibility === 'hidden' || cs.display === 'none' || el.closest('.hidden,[hidden]')) continue;
    let anc = el.parentElement, hiddenAnc = false;
    while (anc) { const s = getComputedStyle(anc); if (s.display === 'none' || s.visibility === 'hidden' || +s.opacity === 0) { hiddenAnc = true; break; } anc = anc.parentElement; }
    if (hiddenAnc) continue;
    if (el.parentElement && el.parentElement.closest(sel) && !el.matches('button, a[href]')) continue; // a span inside a button
    const txt = (el.innerText || el.value || '').replace(/\s+/g, ' ').trim().slice(0, 50);
    const lab = el.getAttribute('aria-label') || el.title || '';
    const key = [el.tagName, el.id, el.dataset.act || '', el.dataset.tab || '', lab.slice(0, 40), txt, el.getAttribute('href') || ''].join('|');
    const n = (seen.get(key) || 0); seen.set(key, n + 1);
    out.push({ sig: key + '#' + n, tag: el.tagName.toLowerCase(), id: el.id, text: txt, label: lab, href: el.getAttribute('href') || '', target: el.getAttribute('target') || '' });
  }
  return out;
}
"""
FIND_JS = CANDIDATES_JS.replace("out.push({ sig: key + '#' + n,", "if (key + '#' + n === want) return el; out.push({ sig: key + '#' + n,").replace("(skipSel) =>", "([skipSel, want]) =>").replace("return out;\n}", "return null;\n}")

WATCH_JS = r"""
() => { window.__bpMut = 0; if (window.__bpObs) window.__bpObs.disconnect();
  window.__bpObs = new MutationObserver(ms => { window.__bpMut += ms.length; });
  window.__bpObs.observe(document.body, { subtree: true, childList: true, attributes: true, characterData: true }); }
"""
OPEN_JS = r"""
() => [...document.querySelectorAll('.modal, dialog[open], [role=dialog], [role=menu], .menu, .popover, .drawer')]
  .filter(e => { const r = e.getBoundingClientRect(); return r.width > 2 && r.height > 2 && getComputedStyle(e).visibility !== 'hidden' && !e.closest('.hidden'); })
  .map(e => (e.id || e.className || e.tagName).toString().slice(0, 60))
"""


class Pass:
    def __init__(self, ctx, mode):
        self.ctx, self.mode = ctx, mode
        self.reqs, self.errs, self.blocked, self.bad, self.session_only = [], [], [], [], []
        self.native_dialogs, self.popups, self.downloads = [], [], []
        ctx.route("**/*", self.route)
        self.pg = ctx.new_page()
        ctx.on("page", lambda p: (self.popups.append(p.url or "(new tab)"), p.close()) if p != self.pg else None)
        pg = self.pg
        pg.on("pageerror", lambda e: self.errs.append("pageerror: " + str(e)[:300]))
        pg.on("console", lambda m: self.errs.append("console: " + m.text[:300]) if m.type == "error" and not NOISE.search(m.text) else None)
        pg.on("dialog", self.dialog)
        pg.on("download", lambda d: (self.downloads.append(d.suggested_filename), d.cancel()))
        pg.on("filechooser", lambda fc: None)
        pg.on("response", self.response)

    def dialog(self, d):
        if d.type == "beforeunload":  # the unsaved-changes guard: the pass reloads on purpose
            d.accept(); return
        self.native_dialogs.append(d.type + ": " + d.message[:120]); d.dismiss()

    def route(self, route):
        req = route.request
        u = req.url
        if not u.startswith(ORIGIN):
            if u.startswith("data:") or u.startswith("blob:"):
                return route.continue_()
            self.blocked.append("OFFSITE " + req.method + " " + u[:120])
            return route.abort()
        self.reqs.append(req.method + " " + u[len(ORIGIN):][:120])
        if req.method not in ("GET", "HEAD"):
            self.blocked.append(req.method + " " + urlparse(u).path)
            return route.fulfill(status=503, content_type="application/json", body='{"error":"read-only pass: not sent"}')
        h = dict(req.headers); h["authorization"] = "Bearer " + TOKEN
        path = urlparse(u).path
        try:
            if path == "/api/state/events":  # session-only stream: the page falls back to polling /api/state
                return route.abort()
            if not path.startswith("/api/") or path.endswith("/events"):
                return route.continue_(headers=h)
            resp = route.fetch(headers=h)
            if resp.status == 401:  # a route that takes a browser session only: 404 instead, so the page does not sign out
                self.session_only.append(path)
                return route.fulfill(status=404, content_type="application/json", body='{"error":"session-only route (read-only pass uses a token)"}')
            route.fulfill(response=resp)
        except Exception:
            pass

    def response(self, r):
        if not r.url.startswith(ORIGIN) or r.request.method not in ("GET", "HEAD"):
            return
        path = r.url[len(ORIGIN):][:140]
        if r.status >= 400 and not (r.status == 404 and urlparse(r.url).path in self.session_only):
            self.bad.append(f"{r.status} GET {path}")

    def drain(self):
        out = {"errors": self.errs[:], "blocked": self.blocked[:], "bad": self.bad[:], "native": self.native_dialogs[:], "popups": self.popups[:], "downloads": self.downloads[:], "reqs": len(self.reqs)}
        for l in (self.errs, self.blocked, self.bad, self.native_dialogs, self.popups, self.downloads, self.reqs):
            l.clear()
        return out

    def goto(self, hashpath):
        target = URL + "/#/" + hashpath
        if getattr(self, "ls", None) is not None and self.pg.url.startswith(ORIGIN):
            # put local and session storage back as they were at the start, so a view toggle or a
            # draft from an earlier click does not change what later clicks find
            self.pg.evaluate("(s) => { localStorage.clear(); sessionStorage.clear(); for (const [k, v] of Object.entries(s)) localStorage.setItem(k, v); }", self.ls)
        if self.pg.url.split("#")[0] == target.split("#")[0]:  # only the hash differs: goto would not reload
            self.pg.evaluate("(h) => { history.replaceState(null, '', h); }", "#/" + hashpath)
            self.pg.reload(wait_until="domcontentloaded")
        else:
            self.pg.goto(target, wait_until="domcontentloaded")
        try:
            self.pg.wait_for_selector("#app:not(.hidden)", timeout=20000)
        except Exception:
            pass
        self.pg.wait_for_timeout(1500)

    def candidates(self):
        return self.pg.evaluate(CANDIDATES_JS, SKIP_SEL)

    def click(self, sig):
        el = None
        for _ in range(4):  # the page may still be drawing after a reload
            el = self.pg.evaluate_handle(FIND_JS, [SKIP_SEL, sig]).as_element()
            if el:
                break
            self.pg.wait_for_timeout(700)
        if not el:
            return "gone"
        self.pg.evaluate(WATCH_JS)
        before = self.pg.url
        try:
            el.scroll_into_view_if_needed(timeout=2000)
            el.click(timeout=3000)
        except Exception as e:
            msg = str(e).split("\n")[0][:160]
            try:  # covered by something (a sticky bar): click it the way a keyboard user would
                el.evaluate("e => e.click()")
                return "js-click (" + msg + ")"
            except Exception:
                return "click failed: " + msg
        self.pg.wait_for_timeout(700)
        return "nav" if self.pg.url != before else "ok"


def effect(p):
    try:
        return p.pg.evaluate("window.__bpMut || 0")
    except Exception:
        return -1


def pages_to_visit(p):
    """The fixed pages plus a sample of real items: the newest chats, projects, tasks, nodes."""
    pages = ["chat", "projects", "stash", "skills", "scheduled", "nodes", "models", "spending", "settings", "users", "image", "cad"]
    try:
        st = p.pg.evaluate("fetch('/api/state').then(r => r.json())")
    except Exception:
        st = {}
    try:
        chats = p.pg.evaluate("fetch('/api/chats').then(r => r.json())")
        chats = chats if isinstance(chats, list) else chats.get("chats", [])
        pages += ["chat/" + c["id"] for c in chats[:3] if c.get("id")]
    except Exception:
        pass
    try:
        prj = p.pg.evaluate("fetch('/api/projects').then(r => r.json())")
        prj = prj if isinstance(prj, list) else prj.get("projects", [])
        pages += ["projects/" + x["id"] for x in prj[:2] if x.get("id")]
    except Exception:
        pass
    tasks = st.get("tasks") or []
    pages += ["tasks/" + t["id"] + "/full" for t in tasks[:2] if isinstance(t, dict) and t.get("id")]
    only = os.environ.get("UIPASS_PAGES")
    if only:
        want = only.split(",")
        pages = [x for x in pages if x.split("/")[0] in want]
    return pages, st


def crawl_page(p, page, report):
    p.goto(page); p.drain()
    base = p.candidates()
    base_sigs = {c["sig"] for c in base}
    base_open = set(p.pg.evaluate(OPEN_JS))
    done_children = set()
    rows = []
    t0 = time.time()
    for c in base[:MAX_CLICKS]:
        if SKIP_TEXT.match(c["text"]) or (c["href"].startswith("http") and not c["href"].startswith(ORIGIN)):
            rows.append({"page": page, "el": c, "result": "skipped (sign out or off-site link)"}); continue
        res = p.click(c["sig"])
        mut = effect(p)
        opened = p.pg.evaluate(OPEN_JS) if res not in ("gone",) and not p.pg.is_closed() else []
        d = p.drain()
        row = {"page": page, "el": c, "result": res, "mutations": mut, "opened": opened, **d}
        if res == "ok" and mut == 0 and d["reqs"] == 0 and not d["native"] and not d["popups"] and not d["downloads"]:
            row["flag"] = "no visible effect"
        rows.append(row)
        # one level deeper: whatever the click opened (menu items, dialog buttons)
        if DEPTH > 0 and res in ("ok", "js-click") and set(opened) - base_open:
            new = [x for x in p.candidates() if x["sig"] not in base_sigs and x["sig"] not in done_children][:25]
            done_children.update(x["sig"] for x in new)
            for n in new:
                if SKIP_TEXT.match(n["text"]) or (n["href"].startswith("http") and not n["href"].startswith(ORIGIN)):
                    continue
                p.goto(page); p.drain()
                if p.click(c["sig"]) == "gone":
                    break
                p.drain()
                r2 = p.click(n["sig"]); m2 = effect(p); d2 = p.drain()
                row2 = {"page": page, "parent": c["text"] or c["label"] or c["id"], "el": n, "result": r2, "mutations": m2, **d2}
                if r2 == "ok" and m2 == 0 and d2["reqs"] == 0 and not d2["native"] and not d2["downloads"]:
                    row2["flag"] = "no visible effect"
                rows.append(row2)
        if res == "nav" or mut != 0 or opened:
            p.goto(page); p.drain()
    report["pages"][page] = {"clicks": len(rows), "seconds": round(time.time() - t0)}
    report["rows"] += rows


def pin():
    """Refuse to send the token to a controller whose certificate is not the expected one."""
    if not FINGERPRINT:
        return
    u = urlparse(URL)
    ctx = ssl.create_default_context(); ctx.check_hostname = False; ctx.verify_mode = ssl.CERT_NONE
    with socket.create_connection((u.hostname, u.port or 443), timeout=15) as raw:
        with ctx.wrap_socket(raw, server_hostname=u.hostname) as tls:
            got = hashlib.sha256(tls.getpeercert(binary_form=True)).hexdigest()
    if got != FINGERPRINT:
        sys.exit("the controller's certificate does not match OUTPOST_LAB_FINGERPRINT; not sending the token")


def main():
    pin()
    report = {"url_host": "(controller)", "started": time.strftime("%Y-%m-%d %H:%M:%S"), "pages": {}, "rows": [], "loads": []}
    with sync_playwright() as pw:
        b = pw.chromium.launch()
        for name, scheme, w, h in MODES:
            ctx = b.new_context(ignore_https_errors=True, viewport={"width": w, "height": h}, color_scheme=scheme, accept_downloads=True)
            p = Pass(ctx, name)
            p.goto("chat")
            p.ls = p.pg.evaluate("Object.fromEntries(Object.entries(localStorage))")
            pages, st = pages_to_visit(p)
            report["version"] = (st.get("version") or st.get("controller_version") or "")
            for pg in pages:
                p.drain(); p.goto(pg)
                ov = p.pg.evaluate("document.documentElement.scrollWidth - document.documentElement.clientWidth")
                fn = re.sub(r"[^\w-]", "_", pg)[:60]
                p.pg.screenshot(path=f"{OUT}{fn}-{name}.png")
                d = p.drain()
                report["loads"].append({"page": pg, "mode": name, "overflow_px": ov, **d})
            if name == "dark":
                for pg in pages:
                    try:
                        crawl_page(p, pg, report)
                    except Exception as e:
                        report["rows"].append({"page": pg, "result": "crawl error: " + str(e)[:200]})
                    json.dump(report, open(OUT + "report.json", "w"), indent=1)
            report["session_only_" + name] = sorted(set(p.session_only))  # 404 in the page, not a failure
            ctx.close()
        b.close()
    json.dump(report, open(OUT + "report.json", "w"), indent=1)
    lines = [f"version {report.get('version')}"]
    for l in report["loads"]:
        probs = [f"overflow {l['overflow_px']}px"] if l["overflow_px"] > 1 else []
        probs += l["errors"] + l["bad"]
        if probs:
            lines.append(f"LOAD {l['page']} [{l['mode']}]: " + "; ".join(probs))
    for r in report["rows"]:
        el = r.get("el", {})
        who = f"{r['page']} :: {(r.get('parent') + ' > ') if r.get('parent') else ''}{el.get('text') or el.get('label') or el.get('id') or el.get('tag')}"
        probs = []
        if r.get("flag"): probs.append(r["flag"])
        if str(r.get("result", "")).startswith(("click failed", "crawl error")): probs.append(r["result"])
        probs += r.get("errors", []) + r.get("bad", [])
        if probs:
            lines.append("CLICK " + who + ": " + "; ".join(probs))
    lines.append(f"{len(report['rows'])} clicks over {len(report['pages'])} pages")
    open(OUT + "report.txt", "w").write("\n".join(lines) + "\n")
    if not os.environ.get("UIPASS_QUIET"):
        print("\n".join(lines[-60:]))


if __name__ == "__main__":
    main()
