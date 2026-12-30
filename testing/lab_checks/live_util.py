"""Helpers for the "live" tier: real chats on the cluster's loaded models, test files made in code, and cleanup.

A live check makes its items with names that start with the run prefix (lab-test-<run>), so they are easy to see in
Outpost while the run goes and the sweep in lab_suite.py finds them if a run dies. Each check registers its own cleanup.
Nothing here loads or unloads a model: hold_models() sets placement to Loaded and empties Always allow for the run (put back after).
"""
import base64
import io
import json
import os
import re
import unicodedata
import time
import uuid
import zipfile
from . import Skip

ANSWER_TIMEOUT = 600   # seconds for one answer; CPU nodes with a 30B model can take minutes


# ---- chats ----

def new_chat(x, label, text, approve=(), **extra):
    """Starts a chat with text, titles it "<run prefix> <label>" and waits for the answer. Returns (chat id, chat, last answer)."""
    body = {"text": text, "node": "auto"}
    body.update(extra)
    code, res = x.call("POST", "/api/chats", body, timeout=120)
    if code == 400 and "vision" in str(res).lower():
        raise Skip("no node can read pictures (no vision model loaded)")
    if code != 200:
        raise AssertionError(f"POST /api/chats returned {code}: {str(res)[:200]}")
    cid = res["id"]
    x.later(lambda: x.call("DELETE", f"/api/chats/{cid}"), "delete chat " + label)
    x.call("POST", f"/api/chats/{cid}/meta", {"title": f"{x.name} {label}"})
    ch, ans = wait_answer(x, cid, 0, approve)
    return cid, ch, ans


def send(x, cid, text, approve=(), **extra):
    """Sends a follow-up and waits for its answer. Returns (chat, the answer to it)."""
    body = {"text": text}
    body.update(extra)
    n = post_when_free(x, cid, body, x.call)
    return wait_answer(x, cid, n, approve)


def post_when_free(x, cid, body, call, timeout=ANSWER_TIMEOUT):
    """Posts a message as the app does: while the chat is writing (a project chat also writes on its own, about work
    that ended) the message waits, and a 409 from a race waits too. Returns the number of messages before it."""
    end = time.time() + timeout
    while True:
        ch = x.ok("GET", f"/api/chats/{cid}")
        if not ch.get("busy"):
            n = len(ch.get("messages") or [])
            code, res = call("POST", f"/api/chats/{cid}/messages", body, timeout=120)
            if code == 200:
                return n
            assert code == 409, f"sending {body['text'][:40]!r} returned {code}: {str(res)[:200]}"
        assert time.time() < end, f"the chat stayed busy for {timeout} s; {body['text'][:40]!r} was not sent"
        time.sleep(3)


def answer_after(msgs, before):
    """The answer to the message sent when the chat had `before` messages, or None. It is not always the last one: a
    project chat posts lists and reports of its own afterwards, and a line when the person wrote in a thread."""
    mine = False
    for m in msgs[before:]:
        if m.get("role") == "user":
            mine = mine or not (m.get("auto") or m.get("from"))
        elif mine and "heard" not in m:
            return m
    return None


def wait_answer(x, cid, before, approve=(), timeout=ANSWER_TIMEOUT):
    """Waits until the chat is idle with an answer after message index `before`. Action cards whose kind is in
    `approve` get yes, other action cards no; a question about loading another model gets "use the loaded one"."""
    end = time.time() + timeout
    answered, declined = set(), False
    while time.time() < end:
        ch = x.ok("GET", f"/api/chats/{cid}")
        p = ch.get("prompt") or {}
        key = p.get("id") or f"{p.get('state')}:{p.get('deadline_ms')}"
        if p and key not in answered:
            st = p.get("state")
            if st == "action":
                act = "yes" if p.get("kind") in approve else "no"
                # A yes must come from a person who is signed in: an API token may only say no.
                ask = x.person if act == "yes" else x.call
                code, res = ask("POST", f"/api/chats/{cid}/prompt", {"action": act, "id": p.get("id")})
                if code in (401, 403, 404):  # 404: OUTPOST_LAB_USER is not the person the token belongs to
                    raise AssertionError(f"the card {p.get('kind')} refused {act}: {str(res)[:200]}")
                if code == 200:
                    x.lab.say("info", f"  answered card {p.get('kind')} ({p.get('title', '')[:60]}): {act}")
                    answered.add(key)
            elif st in ("ask", "allow"):
                code, _ = x.call("POST", f"/api/chats/{cid}/prompt", {"action": "loaded"})
                if code == 200:
                    x.lab.say("info", f"  declined loading {p.get('label') or p.get('model') or 'another model'}: answered with the loaded model")
                    answered.add(key)
                    declined = True
            elif st == "working":
                x.call("POST", f"/api/chats/{cid}/stop", {})
                raise AssertionError(f"the chat started loading a model ({p.get('label') or p.get('model')}) although placement is Loaded; stopped it")
        msgs = ch.get("messages") or []
        last = answer_after(msgs, before)
        if last and (not ch.get("busy") or last is not msgs[-1]):
            if last.get("error"):
                raise AssertionError(f"the answer failed: {last['error'][:300]}")
            ch["_declined"] = declined
            return ch, last
        time.sleep(3)
    raise AssertionError(f"no answer within {timeout} s")


def text_of(msg):
    return (msg.get("text") or "").strip()


def trail(msg):
    """What the answer did besides writing text: notes, tool chips (reads), runs and skill labels, as one string."""
    bits = [msg.get("note") or ""] + list(msg.get("reads") or [])
    for r in msg.get("runs") or []:
        bits.append(f"run {r.get('lang')} exit {r.get('exit')} {r.get('error') or ''}")
    return " | ".join(b for b in bits if b)


def has(text, *words):
    """True when every word is in text (case-insensitive; thousands separators ignored)."""
    t = re.sub(r"(?<=\d)[,  ](?=\d{3}\b)", "", _fold(text or ""))
    return all(_fold(w) in t for w in words)


def _fold(s):
    """Lower case without accents, so "Gruyère" matches "gruyere", and every kind of hyphen as "-"."""
    s = "".join(c for c in unicodedata.normalize("NFKD", s.lower()) if not unicodedata.combining(c))
    # Models write "lantern\u201158" with a non-breaking or typographic hyphen; they all count as "-".
    return re.sub("[\u2010\u2011\u2012\u2013\u2014\u2212]", "-", s)


def expect(msg, *words, what="the answer"):
    t = text_of(msg)
    if not has(t, *words):
        raise AssertionError(f"{what} lacks {', '.join(words)}: {t[:300]!r} (model {msg.get('model')}, trail: {trail(msg)[:200]})")


# ---- settings put back at the end (and by the next run's sweep if this run was killed) ----

RESTORE_FILE = os.environ.get("OUTPOST_LAB_RESTORE_FILE") or os.path.join(os.path.expanduser("~"), ".outpost-lab-live-restore.json")


def _saved(x):
    """The values in the restore file ([] when there is none). Fails when they came from another controller: posting one
    cluster's settings to another would change both for good, so the file stays until its own cluster is tested again."""
    try:
        with open(RESTORE_FILE) as f:
            data = json.load(f)
    except FileNotFoundError:
        return []
    except (OSError, ValueError) as e:
        raise AssertionError(f"cannot read {RESTORE_FILE} ({e}); it may hold settings to put back: look at it, then delete it")
    if not isinstance(data, dict):
        raise AssertionError(f"{RESTORE_FILE} was left by an older version and does not say which controller it belongs to; "
                             "put its values back by hand, then delete it")
    pin = getattr(x.lab, "FINGERPRINT", "")
    if data.get("controller") != x.lab.BASE and not (pin and data.get("fingerprint") == pin):
        raise AssertionError(f"{RESTORE_FILE} holds settings a killed run changed on another controller; run this stage against "
                             "that one to put them back, or set OUTPOST_LAB_RESTORE_FILE to use another file")
    return data["values"]


def _save(x, values):
    tmp = RESTORE_FILE + ".tmp"
    with open(tmp, "w") as f:
        json.dump({"controller": x.lab.BASE, "fingerprint": getattr(x.lab, "FINGERPRINT", ""), "values": values}, f)
    os.replace(tmp, RESTORE_FILE)


def _remember(x, kind, key, old):
    """Writes the old value to the restore file before the change, so a killed run is put right by the next run."""
    data = _saved(x)
    if not any(d["kind"] == kind and d["key"] == key for d in data):  # the first old value is the real one
        _save(x, data + [{"kind": kind, "key": key, "old": old}])


def _put_back(x, kind, key, old):
    if kind == "setting":
        return x.call("POST", "/api/settings", {key: old})
    if kind == "pref":
        return x.call("POST", "/api/me/prefs", {key: old})
    if kind == "placement":
        return x.admin("POST", "/api/placement", {"mode": old})


def restore_all(x):
    """Puts back every value in the restore file (newest change last), then removes the file. Used at stage end and by the sweep."""
    data = _saved(x)
    if not data:
        return 0
    bad, left = [], []
    for d in reversed(data):
        try:
            res = _put_back(x, d["kind"], d["key"], d["old"])
            if isinstance(res, tuple) and res[0] != 200:
                raise AssertionError(f"returned {res[0]}: {str(res[1])[:120]}")
        except Exception as e:  # keep going: one value that will not go back must not leave the rest
            bad.append(f"{d['kind']} {d['key']} (want {d['old']!r}): {e}")
            left.append(d)
    if left:  # keep what failed, so the next run's sweep tries again
        _save(x, list(reversed(left)))
    else:
        os.remove(RESTORE_FILE)
    if bad:
        raise AssertionError("could not put back: " + "; ".join(bad))
    return len(data)


def _once_restore(x):
    x = getattr(x, "root", x)
    if not x.state.get("live_restore"):
        x.state["live_restore"] = True
        x.later(lambda: restore_all(x), "put back settings the live checks changed")


def set_setting(x, key, value):
    x = getattr(x, "root", x)  # settings are the cluster's: a plain account's check (live_users.py) has the admin set them
    old = x.ok("GET", "/api/settings").get(key)
    if old == value:
        return
    _remember(x, "setting", key, old)
    _once_restore(x)
    x.ok("POST", "/api/settings", {key: value})


def set_pref(x, key, value):
    if hasattr(x, "root"):  # the standing test account's own preference: set, and left as it is
        x.ok("POST", "/api/me/prefs", {key: value})
        return
    old = (x.ok("GET", "/api/me").get("prefs") or {}).get(key)
    if isinstance(value, bool):
        old = bool(old)
    elif isinstance(value, list):
        old = list(old or [])
    if old == value:
        return
    _remember(x, "pref", key, old)
    _once_restore(x)
    x.ok("POST", "/api/me/prefs", {key: value})


def hold_models(x):
    """Once per run: chats may not load, download or remove models. Model placement goes to "loaded" (whatever is loaded
    answers; chat never switches models) and the token owner's Always allow list is emptied for the run, so every cluster
    action (load_model, unload_model, ...) shows a card, which wait_answer answers no. Needs the admin password because
    placement is a session-only route; without it the live checks that send chats are skipped."""
    x = getattr(x, "root", x)  # a plain account's checks (live_users.py): the hold is the run's, made by the admin
    if x.state.get("live_hold"):
        return
    if not os.environ.get("OUTPOST_LAB_PASSWORD"):
        raise Skip("needs OUTPOST_LAB_PASSWORD: the live tier sets model placement to Loaded so chats never load models")
    old = x.ok("GET", "/api/placement").get("mode") or "auto"
    if old != "loaded":
        _remember(x, "placement", "mode", old)
        _once_restore(x)
        x.admin("POST", "/api/placement", {"mode": "loaded"})
    else:
        # Nothing to put back, so say it: the first live run (2026-12-12) signed out before its clean-up and left
        # "loaded" behind, and every later run took that for the owner's choice.
        x.lab.say("warn", "model placement was already \"Only use what is loaded\" before this run and stays that way; if nobody chose that, "
                          "choose \"Load it automatically\" (Models page, Ready models, Settings)")
    set_pref(x, "always_allow", [])
    x.state["live_hold"] = True


# ---- nodes ----

def nodes(x):
    code, st = x.call("GET", "/api/state")
    return [n for n in ((st or {}).get("nodes") or []) if n.get("online")] if code == 200 else []


def need_exec(x):
    if not any(n.get("exec_enabled") or (n.get("hello") or {}).get("exec_enabled") for n in nodes(x)):
        raise Skip("no online node allows commands (Run code and tasks need one)")


def need_live(x):
    """A check that sends chats: a real model must be loaded, and chats are kept from loading models (hold_models)."""
    x.need_real_model()
    hold_models(x)


def loaded(x):
    """[(node id, node name, loaded model, library record)] for online nodes with a chat model loaded."""
    lib = {m.get("name"): m for m in (x.ok("GET", "/api/models").get("models") or [])}
    out = []
    for n in nodes(x):
        lm = (n.get("heartbeat") or {}).get("loaded_model")
        if lm:
            out.append((n.get("id"), n.get("name"), lm, lib.get(lm) or {}))
    return out


def vision_node(x):
    """The id of a node whose loaded model reads pictures, or Skip."""
    for nid, name, lm, rec in loaded(x):
        if rec.get("vision"):
            return nid
    raise Skip("no loaded model reads pictures (no vision model loaded; the check never loads one)")


# ---- Run code results ----

def run_files(x, cid, msg):
    """{name: bytes} of the files the answer's code wrote to out/ (later runs win)."""
    out = {}
    for r in msg.get("runs") or []:
        for f in r.get("files") or []:
            code, _, body = x.raw("GET", f"/api/chats/{cid}/run-file?file={f['file']}")
            if code == 200:
                out[f["name"].split("/")[-1]] = body
    return out


def need_run(msg):
    runs = msg.get("runs") or []
    if not runs:
        raise AssertionError(f"the model ran no code (trail: {trail(msg)[:200]}; answer: {text_of(msg)[:200]!r})")
    errs = [r.get("error") for r in runs if r.get("error")]
    if errs and all(r.get("error") for r in runs):
        e = errs[-1]
        if "no node" in e.lower() or "allow" in e.lower():
            raise Skip("Run code could not run: " + e[:160])
        raise AssertionError("every run failed: " + e[:300])
    return runs


def pick(files, *exts):
    for name, data in files.items():
        if name.lower().endswith(exts):
            return name, data
    raise AssertionError(f"no {'/'.join(exts)} file came back (got: {', '.join(files) or 'none'})")


# ---- test files made in code (the runner needs no Python packages) ----

def b64(data):
    return base64.b64encode(data).decode()


def doc(name, data):
    return {"name": name, "data": b64(data if isinstance(data, bytes) else data.encode())}


def _zip(parts):
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w", zipfile.ZIP_DEFLATED) as z:
        for k, v in parts.items():
            z.writestr(k, v)
    return buf.getvalue()


def _esc(s):
    return s.replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;")


def make_docx(paragraphs, table=None):
    """A minimal Word file: paragraphs, then an optional table (list of rows of cell text)."""
    body = "".join(f"<w:p><w:r><w:t xml:space=\"preserve\">{_esc(p)}</w:t></w:r></w:p>" for p in paragraphs)
    if table:
        rows = "".join("<w:tr>" + "".join(f"<w:tc><w:p><w:r><w:t>{_esc(c)}</w:t></w:r></w:p></w:tc>" for c in r) + "</w:tr>" for r in table)
        body += f"<w:tbl>{rows}</w:tbl>"
    return _zip({
        "[Content_Types].xml": '<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">'
                               '<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>'
                               '<Default Extension="xml" ContentType="application/xml"/>'
                               '<Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>',
        "_rels/.rels": '<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">'
                       '<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>',
        "word/document.xml": '<?xml version="1.0" encoding="UTF-8"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">'
                             f"<w:body>{body}</w:body></w:document>",
    })


def _col(i):
    return "ABCDEFGHIJ"[i]


def make_xlsx(sheets):
    """A minimal Excel file: sheets is [(name, rows)], a cell is a str (inline text) or a number."""
    wb = "".join(f'<sheet name="{_esc(n)}" sheetId="{i + 1}" r:id="rId{i + 1}"/>' for i, (n, _) in enumerate(sheets))
    rels = "".join(f'<Relationship Id="rId{i + 1}" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet{i + 1}.xml"/>'
                   for i in range(len(sheets)))
    parts = {
        "[Content_Types].xml": '<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">'
                               '<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>'
                               '<Default Extension="xml" ContentType="application/xml"/>'
                               '<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>'
                               + "".join(f'<Override PartName="/xl/worksheets/sheet{i + 1}.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>' for i in range(len(sheets)))
                               + "</Types>",
        "_rels/.rels": '<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">'
                       '<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/></Relationships>',
        "xl/workbook.xml": '<?xml version="1.0" encoding="UTF-8"?><workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" '
                           f'xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>{wb}</sheets></workbook>',
        "xl/_rels/workbook.xml.rels": f'<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">{rels}</Relationships>',
    }
    for i, (_, rows) in enumerate(sheets):
        xr = ""
        for r, row in enumerate(rows):
            cells = ""
            for c, v in enumerate(row):
                ref = f"{_col(c)}{r + 1}"
                if isinstance(v, (int, float)):
                    cells += f'<c r="{ref}"><v>{v}</v></c>'
                else:
                    cells += f'<c r="{ref}" t="inlineStr"><is><t>{_esc(v)}</t></is></c>'
            xr += f'<row r="{r + 1}">{cells}</row>'
        parts[f"xl/worksheets/sheet{i + 1}.xml"] = ('<?xml version="1.0" encoding="UTF-8"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">'
                                                    f"<sheetData>{xr}</sheetData></worksheet>")
    return _zip(parts)


def make_pdf(lines):
    """A one-page PDF with plain Helvetica text lines (uncompressed content stream)."""
    esc = lambda s: s.replace("\\", "\\\\").replace("(", "\\(").replace(")", "\\)")
    content = "BT /F1 14 Tf 72 720 Td 18 TL " + " ".join(f"({esc(l)}) Tj T*" for l in lines) + " ET"
    objs = ["<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
            "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
            f"<< /Length {len(content)} >>\nstream\n{content}\nendstream", "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"]
    out, offs = b"%PDF-1.4\n", []
    for i, o in enumerate(objs):
        offs.append(len(out))
        out += f"{i + 1} 0 obj\n{o}\nendobj\n".encode()
    xref = len(out)
    out += f"xref\n0 {len(objs) + 1}\n0000000000 65535 f \n".encode() + "".join(f"{o:010d} 00000 n \n" for o in offs).encode()
    out += f"trailer\n<< /Size {len(objs) + 1} /Root 1 0 R >>\nstartxref\n{xref}\n%%EOF\n".encode()
    return out


def make_odt(paragraphs):
    """A minimal OpenDocument text file."""
    body = "".join(f"<text:p>{_esc(p)}</text:p>" for p in paragraphs)
    return _zip({"mimetype": "application/vnd.oasis.opendocument.text",
                 "content.xml": '<?xml version="1.0" encoding="UTF-8"?><office:document-content xmlns:office="urn:oasis:names:tc:opendocument:xmlns:office:1.0" '
                                'xmlns:text="urn:oasis:names:tc:opendocument:xmlns:text:1.0" office:version="1.2">'
                                f"<office:body><office:text>{body}</office:text></office:body></office:document-content>"})


def make_ods(sheets):
    """A minimal OpenDocument spreadsheet from [(sheet name, [[cell, ...], ...]), ...]; the last row of each sheet is followed by
    a million repeated empty rows, as LibreOffice writes them."""
    tables = ""
    for name, rows in sheets:
        body = "".join("<table:table-row>" + "".join(f"<table:table-cell><text:p>{_esc(str(c))}</text:p></table:table-cell>" for c in r)
                       + "</table:table-row>" for r in rows)
        body += '<table:table-row table:number-rows-repeated="1048570"><table:table-cell table:number-columns-repeated="1024"/></table:table-row>'
        tables += f'<table:table table:name="{_esc(name)}">{body}</table:table>'
    return _zip({"mimetype": "application/vnd.oasis.opendocument.spreadsheet",
                 "content.xml": '<?xml version="1.0" encoding="UTF-8"?><office:document-content xmlns:office="urn:oasis:names:tc:opendocument:xmlns:office:1.0" '
                                'xmlns:text="urn:oasis:names:tc:opendocument:xmlns:text:1.0" xmlns:table="urn:oasis:names:tc:opendocument:xmlns:table:1.0" '
                                f'office:version="1.2"><office:body><office:spreadsheet>{tables}</office:spreadsheet></office:body></office:document-content>'})


def make_xlsb(sheets):
    """A minimal Excel binary workbook (BIFF12 records in a zip) from [(sheet name, [[cell, ...], ...]), ...]: text cells go through
    the shared strings, numbers are stored as 8-byte reals."""
    import struct

    def rec(rid, data=b""):
        head = bytes([rid & 0x7F | 0x80, rid >> 7]) if rid >= 0x80 else bytes([rid])
        n, size = len(data), b""
        while True:
            c, n = n & 0x7F, n >> 7
            size += bytes([c | 0x80 if n else c])
            if not n:
                break
        return head + size + data

    def wide(t):
        u = t.encode("utf-16-le")
        return struct.pack("<I", len(u) // 2) + u

    shared, parts, book, rels = [], {}, rec(131), ""
    for i, (name, rows) in enumerate(sheets):
        body = rec(129)
        for r in rows:
            body += rec(0, bytes(17))
            for col, c in enumerate(r):
                cell = struct.pack("<II", col, 0)
                if isinstance(c, (int, float)):
                    body += rec(5, cell + struct.pack("<d", c))
                else:
                    if c not in shared:
                        shared.append(c)
                    body += rec(7, cell + struct.pack("<I", shared.index(c)))
        parts[f"xl/worksheets/sheet{i + 1}.bin"] = body + rec(130)
        book += rec(156, struct.pack("<II", 0, i + 1) + wide(f"rId{i + 1}") + wide(name))
        rels += f'<Relationship Id="rId{i + 1}" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet{i + 1}.bin"/>'
    parts["xl/workbook.bin"] = book + rec(132)
    parts["xl/_rels/workbook.bin.rels"] = f'<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">{rels}</Relationships>'
    parts["xl/sharedStrings.bin"] = rec(159, struct.pack("<II", len(shared), len(shared))) + b"".join(rec(19, b"\0" + wide(t)) for t in shared) + rec(160)
    return _zip(parts)


def make_iwork(parts):
    """A minimal Apple Pages or Keynote file: {part name: [(storage kind, text), ...]}. Each part is one Snappy chunk of literals
    holding text storage objects (kind 0 body, 3 text box, 4 presenter note), the way the reader's own tests build them."""
    def var(v):
        out = b""
        while v >= 0x80:
            out, v = out + bytes([v & 0x7F | 0x80]), v >> 7
        return out + bytes([v])

    def field(num, data):
        return var(num << 3 | 2) + var(len(data)) + data

    files, oid = {}, 100
    for name, texts in parts.items():
        plain = b""
        for kind, text in texts:
            oid += 1
            msg = var(1 << 3) + var(kind) + field(3, text.encode())
            head = var(1 << 3) + var(oid) + field(2, var(1 << 3) + var(2001) + var(3 << 3) + var(len(msg)))
            plain += var(len(head)) + head + msg
        block = var(len(plain))
        while plain:
            block, plain = block + bytes([(min(len(plain), 60) - 1) << 2]) + plain[:60], plain[60:]
        files[name] = b"\0" + len(block).to_bytes(3, "little") + block
    return _zip(files)


def make_pptx(slides, notes=None):
    """A minimal PowerPoint file: one slide per text (slideN.xml in number order; no presentation order list), optional notes for slide 1."""
    a = 'xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"'
    parts = {"[Content_Types].xml": '<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">'
                                    '<Default Extension="xml" ContentType="application/xml"/></Types>',
             "ppt/presentation.xml": f'<?xml version="1.0"?><p:presentation {a}><p:sldIdLst/></p:presentation>'}
    for i, t in enumerate(slides):
        parts[f"ppt/slides/slide{i + 1}.xml"] = (f'<?xml version="1.0"?><p:sld {a}><p:cSld><p:spTree><p:sp><p:txBody><a:p><a:r><a:t>{_esc(t)}</a:t>'
                                                 "</a:r></a:p></p:txBody></p:sp></p:spTree></p:cSld></p:sld>")
    return _zip(parts)


def make_odp(slides):
    """A minimal OpenDocument presentation: one draw:page per text."""
    pages = "".join(f'<draw:page draw:name="p{i + 1}"><draw:frame><draw:text-box><text:p>{_esc(t)}</text:p></draw:text-box></draw:frame></draw:page>'
                    for i, t in enumerate(slides))
    return _zip({"mimetype": "application/vnd.oasis.opendocument.presentation",
                 "content.xml": '<?xml version="1.0" encoding="UTF-8"?><office:document-content xmlns:office="urn:oasis:names:tc:opendocument:xmlns:office:1.0" '
                                'xmlns:text="urn:oasis:names:tc:opendocument:xmlns:text:1.0" xmlns:draw="urn:oasis:names:tc:opendocument:xmlns:drawing:1.0" '
                                f'office:version="1.2"><office:body><office:presentation>{pages}</office:presentation></office:body></office:document-content>'})


def make_epub(title, chapters):
    """A minimal EPUB book: container, package with a spine, one XHTML page per chapter text."""
    items = "".join(f'<item id="c{i}" href="ch{i}.xhtml" media-type="application/xhtml+xml"/>' for i in range(len(chapters)))
    spine = "".join(f'<itemref idref="c{i}"/>' for i in range(len(chapters)))
    parts = {"mimetype": "application/epub+zip",
             "META-INF/container.xml": '<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">'
                                       '<rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>',
             "OEBPS/content.opf": '<?xml version="1.0"?><package xmlns="http://www.idpf.org/2007/opf" version="3.0"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/">'
                                  f"<dc:title>{_esc(title)}</dc:title></metadata><manifest>{items}</manifest><spine>{spine}</spine></package>"}
    for i, t in enumerate(chapters):
        parts[f"OEBPS/ch{i}.xhtml"] = f'<?xml version="1.0"?><html xmlns="http://www.w3.org/1999/xhtml"><body><p>{_esc(t)}</p></body></html>'
    return _zip(parts)


def make_zip(files):
    """A zip of {path: text}."""
    return _zip(files)


def zip_text(data, prefix):
    """All text in the XML parts of an Office file whose names start with prefix ("word/", "xl/"), tags removed."""
    try:
        z = zipfile.ZipFile(io.BytesIO(data))
    except zipfile.BadZipFile:
        raise AssertionError("the file that came back is not a valid Office file (not a zip)")
    names = z.namelist()
    if not any(n.startswith(prefix) for n in names):
        raise AssertionError(f"the file that came back has no {prefix} part: {names[:8]}")
    text = []
    for n in names:
        if n.startswith(prefix) and n.endswith(".xml"):
            x = z.read(n).decode("utf-8", "replace")
            text.append(re.sub(r"<[^>]+>", " ", x))
    return re.sub(r"\s+", " ", " ".join(text))


def skill_md(name, description, body):
    return f"---\nname: {name}\ndescription: {description}\n---\n\n{body.strip()}\n"


def skill_zip(name, md):
    return _zip({f"{name}/SKILL.md": md})


def uid():
    return uuid.uuid4().hex[:6]


def jsonish(data):
    try:
        return json.loads(data)
    except ValueError as e:
        raise AssertionError(f"not valid JSON: {e}: {data[:200]!r}")


# A 360 x 110 picture with the word WALRUS in large black letters (made once with Pillow, kept here so the runner needs no packages).
WALRUS_PNG = (
    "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"
)

# The word OTTER as a JPEG (same way).
OTTER_JPG = (
    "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"
)

# The word BADGER as a WebP picture (same way).
BADGER_WEBP = (
    "UklGRk4FAABXRUJQVlA4IEIFAABwKQCdASpAAWQAPtFirE6oJaSiJjL7MQAaCWlu4XHhG/Np8o/3b8WvCLHh1lvsx+5/KDkLlJ2VO9P/nvRTSoaAH8o/"
    "xv6pex5oG+tuAx+0Zd19N9mLeSYp61xwfgKYeFyqfH7e08qEGgECFI0v/SFBlISr1mgRyDXZ+VmUL5/Z5TwGZi6UIbOa0pyBRDPCf9lEY4r9BCT5+Um7"
    "QUY/bzqgM0AMdgo/YHUpINuWIifLcsnMFHcqVbppB/2WVP645WjmlzPMa+LhtFnrOcYkU0yVd7y4X329bl0nxnJKih1Bry2BihCHyKgrrbu+MQVN2NUe"
    "3xEc+AE1hlA2euxZ9OZjzZKLXeKkp7RzA56hxjXr6fKYEJSAWondnyLpN/EDfNoBqIOuDnoRouNskOMMHi3O4v/Zmojft/LOo/N0LX04AoiZzVUa+m+z"
    "FvJMU9a44TDBsWUAAP7+SDziTUzb+pi3KN+tD9da9YYuMINp4MpR6P2/nYCV6yo/ESQJaWavXNMgH9vbErKSkUJvhxbRIAiTnEHz7aeozBZmQsUD9KAc"
    "JKbmKVfbNtqBPY+Qx+1WNUd579OcFR67hLbEgDTwovldUYpdgSwyOfxKLLjg5EyNdLDB5+3V5JSn/MrXqczFZurzy0CfsJPUwVmqIV9qWe3s12dNL4XX"
    "6+hgSyq8bnyBOIlUs8ks31Ci0fB9ofvCTZlvjkLte0P7wSXlciya6s/qK+qByO7ZS5Mqz79YZODW7OfDp5Z84Wkm81ziea+LM+aNqgOeGR4lJIrcKsmy"
    "JICVshrRQBZejE0b5iZU/qsf2sL6YJsq35cHZztPyboV/n1+/GYf2Dh97XwEyPGhMgcQzJHA4JpCgMzQ8w0yLJdlKU7riLc9iY3kABijnpEXi+GlIyFf"
    "m3kFYbjgBKVMUTd4BAkVzWfLcGgZfmCzxPAIVFZLbp7/BRT++LNxiygqFG4fwa2j9uqIM4GiZoXtH8nH4ZFUK5j7LZkj6Im7V5JT7kmlER7yuPx3V3/x"
    "5J2fv95OxbdAh346FxBrplHTd0K/z6wPXxd+3xfgyhSpqa15hK9FVyOLNNSa4Pm1+a81oU1MS+ASJlWfW2+AO4MRlftDaaLlOOa/duwmwSYSc/3Z02f8"
    "nEYJutKS04j3nRY9P8/Om994z0186qx/1rEegucpmfZcX6sxJkswqzW+1/WL0ZHdEP6pqA/RnvaCiWyJgRP6ZlKcp6s3bOjrgXmd31808luRg2kfM9wd"
    "camuOJse4uOQS8/IQGl4dEzDPkLKAIhiR4h4j5qBU0kpqtW7KhP5cGsSYi+DVsOybrflNq4CajHxUoRkVc74WBJp9dod0huxgfcAio/Y2l0ZZ9cgEFL4"
    "Zs6hKlnvG+kRL3OaB2xJc3MoPntxsbF3vjayaxKDCmSB8+8cEGX5ph5xtb/3A/+d/L/upZCrZhSgXJc9T4pyG1QsSNuTSKaeIn84fabrQ/xhKxXVmiNE"
    "SKz8K2gGlGg0titTRID6Fm3PyJ/s87vG04tJCa1R4MkTaTNHBLdI+mFiLuKjwOceE0/MOxLf1d8Q5RQRsV6z389vGWKI1QL0hitddmGDP9Apv2AdRk0o"
    "ylQU7aKvVzyzJJj/vj4IInLHJgHdk1r6S5YB0H8laEYddu1LHVm9Swqk2C14ScvTAiMidZws2ApF3P2SzXIJ1cUt8sU02po50lXf35h9BOkEwbX4i+XA"
    "oLi91ZZYnGIMw3t46rMmSxX40T3M9cLYsIRstYI9kFYgdLIZ8PZ496fqrgyo4TDHYt6xuvCuLQbgAAAAAA=="
)


_OFFICE_MAIN = {".docx": "word/document.xml", ".xlsx": "xl/workbook.xml", ".pptx": "ppt/presentation.xml"}
_XLSX_CELL_TYPES = {"b", "d", "e", "inlineStr", "n", "s", "str"}


def office_problem(name, data):
    """What is wrong with the structure of a .docx, .xlsx or .pptx file, or "" (the rules of officecheck.go: a file can
    hold the right words and still be one Word or Excel calls damaged)."""
    import xml.etree.ElementTree as ET
    main = _OFFICE_MAIN.get(os.path.splitext(name.lower())[1])
    if not main:
        return ""
    try:
        z = zipfile.ZipFile(io.BytesIO(data))
    except zipfile.BadZipFile:
        return "it is not a zip archive"
    names = set(z.namelist())
    for need in ("[Content_Types].xml", "_rels/.rels", main):
        if need not in names:
            return f"the part {need} is missing"
    local = lambda tag: tag.rsplit("}", 1)[-1]
    roots = {}
    for n in sorted(names):
        if not n.lower().endswith((".xml", ".rels")):
            continue
        try:
            roots[n] = ET.fromstring(z.read(n))
        except ET.ParseError as e:
            return f"the part {n} is not well-formed XML ({e})"
    if main == "word/document.xml":
        doc = roots[main]
        if local(doc.tag) != "document":
            return f"the root of {main} is {local(doc.tag)}, not document"
        kids = [local(k.tag) for k in doc]
        if kids.count("body") != 1:
            return f"{main} has {kids.count('body')} bodies"
        extra = [k for k in kids if k not in ("body", "background")]
        if extra:
            return f"in {main}, a {extra[0]} element is outside the document body"
    if main == "xl/workbook.xml":
        sst = roots.get("xl/sharedStrings.xml")
        shared = len([k for k in sst if local(k.tag) == "si"]) if sst is not None else -1
        for n, root in roots.items():
            if not (n.startswith("xl/worksheets/") and n.count("/") == 2):
                continue
            for c in root.iter():
                if local(c.tag) != "c":
                    continue
                t = c.get("t")
                if t and t not in _XLSX_CELL_TYPES:
                    return f'in {n}, cell {c.get("r")} has t="{t}", which Excel does not know'
                v = next((k for k in c if local(k.tag) == "v"), None)
                if t == "inlineStr" and v is not None:
                    return f'in {n}, cell {c.get("r")} has t="inlineStr" and a <v>'
                if t == "s":
                    try:
                        ok = 0 <= int((v.text or "").strip()) < shared
                    except (ValueError, AttributeError):
                        ok = False
                    if not ok:
                        return f'in {n}, cell {c.get("r")} points at a shared string that is not there'
    return ""


def need_valid_office(x, name, data):
    """Fails the check when an Office file that came back would not open properly; says what is wrong."""
    p = office_problem(name, data)
    assert not p, f"{name} has the right words but a damaged structure, so Word or Excel may refuse or repair it: {p}"
