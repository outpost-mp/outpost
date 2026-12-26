"""Live tier, files in chat: read Word, Excel, PDF, CSV, JSON and a picture; edit JSON, CSV, Markdown, code, Word and Excel
files with Run code and check the file that comes back."""
import base64
import csv
import io
import re
from . import check, Skip
from .live_util import (new_chat, vision_node, need_live, need_exec, expect, text_of, trail, run_files, need_run, pick, doc, make_docx,
                        make_xlsx, make_pdf, zip_text, jsonish, has, WALRUS_PNG, need_valid_office)

RUN = "Use the run_code tool (Python). The attached files are in the files/ folder next to your script. "
OFFICE = "If python-docx or openpyxl is not installed, build the file with the standard library (zipfile and the Office XML parts). "


# ---- reading ----

@check("live.read-docx", "live")
def read_docx(x):
    need_live(x)
    d = make_docx(["Site handbook", "The table below lists the codes staff need."],
                  [["What", "Code"], ["Front door", "1180"], ["Locker", "7319-KESTREL"]])
    _, _, a = new_chat(x, "read docx", "What is the locker code in the table of the attached Word file? Reply with the code only.",
                       docs=[doc("handbook.docx", d)])
    expect(a, "7319", "kestrel")


@check("live.read-xlsx", "live")
def read_xlsx(x):
    need_live(x)
    d = make_xlsx([("Summary", [["This workbook holds the Q3 costs on the next sheet."]]),
                   ("Q3", [["Item", "Amount"], ["Servers", 1250], ["Power", 375], ["Licences", 2140]])])
    _, _, a = new_chat(x, "read xlsx", "Add up the Amount column on the Q3 sheet of the attached workbook. Reply with the number only.",
                       docs=[doc("costs.xlsx", d)])
    expect(a, "3765")


@check("live.read-pdf", "live")
def read_pdf(x):
    need_live(x)
    d = make_pdf(["Delivery report", "The parcel left the depot on Tuesday.", "Tracking number: OP-55821-ZX"])
    _, _, a = new_chat(x, "read pdf", "What is the tracking number in the attached PDF? Reply with it only.", docs=[doc("delivery.pdf", d)])
    expect(a, "55821")


@check("live.read-csv-json", "live")
def read_csv_json(x):
    need_live(x)
    people = "name,team\nAlma,Borealis\nPriya,Atlas\nTomas,Cygnus\n"
    floors = '{"teams": {"Borealis": {"floor": "A3"}, "Atlas": {"floor": "B12"}, "Cygnus": {"floor": "C7"}}}'
    _, _, a = new_chat(x, "read csv json", "people.csv says which team each person is in and teams.json says which floor each team is on. "
                       "Which floor is Priya on? Reply with the floor only.", docs=[doc("people.csv", people), doc("teams.json", floors)])
    expect(a, "b12")


@check("live.read-image", "live")
def read_image(x):
    need_live(x)
    cid, ch, a = new_chat(x, "read image", "What word is written in this picture? Reply with the word only.",
                          images=[{"name": "word.png", "data": "".join(WALRUS_PNG)}], node=vision_node(x))
    expect(a, "walrus")


# ---- editing with Run code ----

def _edit(x, label, text, docs):
    need_live(x)
    need_exec(x)
    extra = {"docs": docs} if docs else {}
    cid, _, a = new_chat(x, label, RUN + text, run_code=True, **extra)
    need_run(a)
    files = run_files(x, cid, a)
    x.lab.say("info", f"  {label}: {len(a.get('runs') or [])} run(s), files back: {', '.join(files) or 'none'} (model {a.get('model')})")
    # Say what each run printed, so a failure (no file, or a wrong one) can be traced from the log.
    for r in a.get("runs") or []:
        tail = ((r.get("error") or "") + (r.get("stderr") or "") + (r.get("stdout") or ""))[-160:].replace("\n", " | ")
        x.lab.say("info", f"    run exit {r.get('exit')}: {tail}")
    return a, files


@check("live.edit-json", "live")
def edit_json(x):
    src = '{"name": "outpost-demo", "port": 8080, "debug": true, "tags": ["a", "b"]}\n'
    a, files = _edit(x, "edit json", "Change port to 9090 and add the key \"region\" with the value \"eu-west\" in config.json. "
                     "Keep everything else. Write the result to out/config.json.", [doc("config.json", src)])
    _, data = pick(files, ".json")
    j = jsonish(data)
    assert j.get("port") == 9090, f"port is {j.get('port')!r}"
    assert j.get("region") == "eu-west", f"region is {j.get('region')!r}"
    assert j.get("name") == "outpost-demo" and j.get("debug") is True and j.get("tags") == ["a", "b"], f"other keys changed: {j}"


@check("live.edit-csv", "live")
def edit_csv(x):
    src = "item,qty,price\nbolts,12,0.5\nnuts,30,0.25\nwashers,8,1.5\n"
    a, files = _edit(x, "edit csv", "Add a column named total to sales.csv, where total = qty * price for each row. "
                     "Keep the other columns and rows. Write the result to out/sales.csv.", [doc("sales.csv", src)])
    _, data = pick(files, ".csv")
    rows = list(csv.DictReader(io.StringIO(data.decode("utf-8", "replace"))))
    assert rows and "total" in [k.strip().lower() for k in rows[0]], f"no total column: {data[:200]!r}"
    want = {"bolts": 6.0, "nuts": 7.5, "washers": 12.0}
    got = {r.get("item", "").strip(): float(next(v for k, v in r.items() if k.strip().lower() == "total")) for r in rows}
    assert got == want, f"totals {got}, want {want}"


@check("live.edit-md", "live")
def edit_md(x):
    src = "# Demo tool\n\nA small demo.\n\n## Install\n\nRun make install.\n\n## Usage\n\nRun demo --help.\n"
    a, files = _edit(x, "edit md", "In README.md, rename the heading \"Usage\" to \"Getting started\" and add a new last section "
                     "\"## License\" whose text is \"MIT\". Keep everything else. Write the result to out/README.md.", [doc("README.md", src)])
    _, data = pick(files, ".md")
    t = data.decode("utf-8", "replace")
    assert "## Getting started" in t and "## Usage" not in t, "the heading was not renamed"
    assert "## License" in t and "MIT" in t, "no License section"
    assert "## Install" in t and "make install" in t, "the Install section was lost"


@check("live.edit-code", "live")
def edit_code(x):
    calc = "def average(xs):\n    total = 0\n    for v in xs:\n        total += v\n    return total / (len(xs) + 1)\n"
    test = ("import unittest\nfrom calc import average\n\nclass T(unittest.TestCase):\n    def test_avg(self):\n"
            "        self.assertEqual(average([2, 4, 6]), 4)\n    def test_one(self):\n        self.assertEqual(average([5]), 5)\n\n"
            "if __name__ == '__main__':\n    unittest.main()\n")
    a, files = _edit(x, "edit code", "calc.py has a bug that makes test_calc.py fail. Fix calc.py, write the fixed file to out/calc.py, "
                     "then run the tests against it (copy test_calc.py next to it and run python -m unittest) and tell me the result.",
                     [doc("calc.py", calc), doc("test_calc.py", test)])
    _, data = pick(files, ".py")
    src = data.decode("utf-8", "replace")
    assert "+ 1)" not in src, "out/calc.py still has the bug"
    # Model code is never run on the runner. The fix must divide by len(xs), and one of the model's own runs must have
    # run the tests and passed: unittest prints "OK" (to stderr) or "Ran 2 tests", or the run's code used unittest and exited 0.
    assert re.search(r"/\s*\(*\s*len\(\s*xs\s*\)(?!\s*[-+])", src) or "statistics" in src or "mean(" in src, f"out/calc.py does not divide by len(xs): {src[:200]!r}"
    runs = a.get("runs") or []
    def passed(r):
        out = (r.get("stdout") or "") + (r.get("stderr") or "")
        return r.get("exit") == 0 and (re.search(r"\bOK\b|Ran \d+ tests?", out) or "unittest" in (r.get("code") or ""))
    assert any(passed(r) for r in runs), "no run passed the tests: " + " | ".join(
        f"exit {r.get('exit')}: {((r.get('stderr') or '') + (r.get('stdout') or ''))[-80:]!r}" for r in runs)[:500]


@check("live.edit-docx", "live")
def edit_docx(x):
    d = make_docx(["Quarterly report", "Sales rose by 4 percent.", "The team met twice."])
    a, files = _edit(x, "edit docx", OFFICE + "In report.docx, change \"4 percent\" to \"9 percent\" and add a last paragraph "
                     "\"Next review: March.\" Keep the other paragraphs. Write the new Word file to out/report.docx.", [doc("report.docx", d)])
    _, data = pick(files, ".docx")
    t = zip_text(data, "word/")
    assert has(t, "9 percent", "next review", "the team met twice"), f"the new document lacks an edit: {t[:300]!r}"
    assert "4 percent" not in t, "the old figure is still there"
    need_valid_office(x, "report.docx", data)


@check("live.edit-xlsx", "live")
def edit_xlsx(x):
    d = make_xlsx([("Budget", [["Item", "Cost"], ["Rent", 1200], ["Power", 150]])])
    a, files = _edit(x, "edit xlsx", OFFICE + "In budget.xlsx, add a row Internet with cost 60, then a row Total with the sum of the costs. "
                     "Write the new workbook to out/budget.xlsx.", [doc("budget.xlsx", d)])
    _, data = pick(files, ".xlsx")
    t = zip_text(data, "xl/")
    assert has(t, "rent", "power", "internet", "total"), f"the new workbook lacks the rows: {t[:300]!r}"
    # The total may be the number or a formula over the three costs (openpyxl saves formulas without a result).
    formula = re.search(r"SUM\(\s*\$?B\$?[12]\s*:\s*\$?B\$?4\s*\)|B2\s*\+\s*B3\s*\+\s*B4", t, re.I)
    assert "1410" in t or formula, f"the new workbook lacks the total 1410 (as a number or a SUM of the costs): {t[:300]!r}"
    if not ("1410" in t):
        x.lab.say("info", "  the total is a formula with no saved result: a viewer that does not recalculate shows it empty")
    need_valid_office(x, "budget.xlsx", data)


@check("live.make-chart", "live")
def make_chart(x):
    src = "month,visits\nJan,120\nFeb,180\nMar,150\nApr,210\n"
    a, files = _edit(x, "make chart", "Make a bar chart of visits per month from visits.csv and write it to out/chart.png "
                     "(or out/chart.svg if no plotting library is installed).", [doc("visits.csv", src)])
    name, data = pick(files, ".png", ".svg")
    ok = data[:8] == b"\x89PNG\r\n\x1a\n" if name.lower().endswith(".png") else b"<svg" in data[:2000]
    assert ok, f"{name} is not a valid picture: {data[:40]!r}"


# ---- more of the popular formats ----

# One chat per format: (file name, content, question, words the answer must hold). Every one is read as text by Outpost.
TEXT_FORMATS = [
    ("notes.txt", "Shopping list\nmilk\nthe cheese to buy is GRUYERE\nbread\n", "Which cheese is on the list?", ["gruyere"]),
    ("deploy.yaml", "service:\n  name: api\n  replicas: 17\n  image: example/api:2.4\n", "How many replicas does the service have?", ["17"]),
    ("app.toml", "[server]\nhost = \"0.0.0.0\"\nport = 6420\n", "Which port does the server use?", ["6420"]),
    ("feed.xml", "<feed><entry><title>Hello</title><author>Ingrid Vale</author></entry></feed>", "Who is the author of the entry?", ["ingrid"]),
    ("page.html", "<html><body><h1>Pricing</h1><p>The Pro plan costs 48 dollars a month.</p></body></html>", "What does the Pro plan cost a month?", ["48"]),
    ("schema.sql", "CREATE TABLE orders (\n  id INTEGER PRIMARY KEY,\n  shipped_on DATE,\n  courier_code TEXT\n);\n", "Which column holds the courier?", ["courier_code"]),
    ("server.log", "2026-12-01 10:00:01 INFO start\n2026-12-01 10:00:05 ERROR disk full on /var/spool\n2026-12-01 10:00:09 INFO retry\n",
     "Which path does the error line name?", ["/var/spool"]),
    ("settings.ini", "[mail]\nhost = mail.example.local\nsender = robot@example.local\n", "What is the sender address?", ["robot@example.local"]),
    ("main.ts", "export const LIMIT = 250;\nexport function cap(n: number) { return Math.min(n, LIMIT); }\n", "What value is LIMIT?", ["250"]),
    ("icon.svg", "<svg xmlns='http://www.w3.org/2000/svg' width='10' height='10'><title>Lighthouse logo</title><rect width='10' height='10'/></svg>",
     "What is the title of this SVG?", ["lighthouse"]),
    ("data.tsv", "city\tpeople\nOslo\t709000\nBergen\t289000\n", "How many people live in Bergen according to the file?", ["289000"]),
]


@check("live.read-text-types", "live")
def read_text_types(x):
    """TXT, YAML, TOML, XML, HTML, SQL, log, INI, TypeScript, SVG and TSV, one chat each."""
    need_live(x)
    bad = []
    for name, content, q, words in TEXT_FORMATS:
        _, _, a = new_chat(x, "read " + name, q + " Answer from the attached file, in a few words.", docs=[doc(name, content)])
        if not has(text_of(a), *words):
            bad.append(f"{name}: {text_of(a)[:80]!r}")
    assert not bad, f"{len(bad)} of {len(TEXT_FORMATS)} formats answered wrong: " + "; ".join(bad)


@check("live.read-odt", "live")
def read_odt(x):
    need_live(x)
    from .live_util import make_odt
    _, _, a = new_chat(x, "read odt", "What colour is the van in the attached document? Reply with the colour only.",
                       docs=[doc("fleet.odt", make_odt(["Fleet notes", "The delivery van is painted TEAL."]))])
    expect(a, "teal")


@check("live.read-jpg", "live")
def read_jpg(x):
    need_live(x)
    from .live_util import OTTER_JPG
    cid, ch, a = new_chat(x, "read jpg", "What word is written in this photo? Reply with the word only.",
                          images=[{"name": "photo.jpg", "data": "".join(OTTER_JPG)}], node=vision_node(x))
    expect(a, "otter")


@check("live.read-audio", "live")
def read_audio(x):
    """Audio files are turned into 16 kHz WAV by the browser and transcribed on a node. The runner makes the WAV with
    macOS `say`, or espeak-ng, espeak or pico2wave on Linux; the transcribe route takes 16 kHz mono WAV, so other
    rates are converted here first."""
    import os, shutil, subprocess, tempfile
    line = "The meeting moves to Thursday at noon."
    with tempfile.TemporaryDirectory() as d:
        f = os.path.join(d, "s.wav")
        if shutil.which("say"):
            subprocess.run(["say", "-o", f, "--data-format=LEI16@16000", "--channels=1", line], check=True, timeout=60)
        elif shutil.which("espeak-ng") or shutil.which("espeak"):
            subprocess.run([shutil.which("espeak-ng") or shutil.which("espeak"), "-w", f, line], check=True, timeout=60)
        elif shutil.which("pico2wave"):
            subprocess.run(["pico2wave", "-w", f, line], check=True, timeout=60)
        else:
            raise Skip("no voice program on the runner (macOS say, espeak-ng, espeak or pico2wave) to make a spoken WAV")
        wav = _wav16k(open(f, "rb").read())
    from .live_util import b64
    code, res = x.call("POST", "/api/speech/transcribe", {"audio": b64(wav)}, timeout=300)
    if code == 503:
        raise Skip("no node can transcribe: " + str((res or {}).get("error"))[:120])
    assert code == 200, f"transcribe returned {code}: {str(res)[:200]}"
    t = (res or {}).get("text", "")
    assert has(t, "thursday"), f"the transcript lacks Thursday: {t!r}"


def _wav16k(data):
    """Returns 16 kHz mono 16-bit WAV: mixes channels down and resamples (linear) when the voice program wrote another rate."""
    import struct, wave
    w = wave.open(io.BytesIO(data))
    ch, width, rate, n = w.getnchannels(), w.getsampwidth(), w.getframerate(), w.getnframes()
    raw = w.readframes(n)
    if width != 2:
        raise Skip(f"the voice program wrote {8 * width}-bit audio")
    if (ch, rate) == (1, 16000):
        return data
    vals = struct.unpack(f"<{len(raw) // 2}h", raw)
    mono = [sum(vals[i:i + ch]) // ch for i in range(0, len(vals) - ch + 1, ch)]
    out_n = len(mono) * 16000 // rate
    res = []
    for k in range(out_n):
        pos = k * rate / 16000
        i = int(pos)
        frac = pos - i
        a = mono[min(i, len(mono) - 1)]
        b = mono[min(i + 1, len(mono) - 1)]
        res.append(int(a + (b - a) * frac))
    buf = io.BytesIO()
    o = wave.open(buf, "wb")
    o.setnchannels(1); o.setsampwidth(2); o.setframerate(16000)
    o.writeframes(struct.pack(f"<{len(res)}h", *res))
    o.close()
    return buf.getvalue()


@check("live.read-slides-books-archives", "live")
def read_slides_books_archives(x):
    """PowerPoint, OpenDocument slides, EPUB, RTF and zip (readers added in PR 584), one chat each."""
    need_live(x)
    from .live_util import make_pptx, make_odp, make_epub, make_zip
    cases = [
        ("launch.pptx", make_pptx(["Roadmap", "The launch city is LISBON"]), "Which city is the launch in, according to the slides?", ["lisbon"]),
        ("budget.odp", make_odp(["Intro", "The travel budget is 880 euros"]), "What is the travel budget in the slides?", ["880"]),
        ("salt-road.epub", make_epub("The Salt Road", ["Chapter one begins at the harbour.", "The captain is called Orrin Vale."]),
         "What is the captain called in this book?", ["orrin"]),
        ("memo.rtf", b"{\\rtf1\\ansi The gate code is 5521.\\par Second line.}", "What is the gate code in the memo?", ["5521"]),
        ("project.zip", make_zip({"docs/readme.txt": "Project Heron", "data/prices.csv": "item,price\nlamp,31\n"}),
         "What does the lamp cost according to the files in the zip?", ["31"]),
    ]
    bad = []
    for name, data, q, words in cases:
        _, _, a = new_chat(x, "read " + name, q + " Answer in a few words.", docs=[doc(name, data)])
        if not has(text_of(a), *words):
            bad.append(f"{name}: {text_of(a)[:80]!r}")
    assert not bad, f"{len(bad)} of {len(cases)} formats answered wrong: " + "; ".join(bad)


@check("live.unsupported-types", "live")
def unsupported_types(x):
    """Formats Outpost does not read (RAR, 7z, MP4), a damaged tar.gz and damaged old Office files must be refused with a clear message, never a
    crash or a silent empty read. When one becomes readable it is reported, and a read check for it belongs above."""
    from .live_util import hold_models
    hold_models(x)  # an accepted file starts an answer
    gaps = []
    for name, data in [("broken.ppt", b"\xd0\xcf\x11\xe0" + b"\0" * 60), ("broken.doc", b"\xd0\xcf\x11\xe0" + b"\0" * 60), ("bundle.rar", b"Rar!\x1a\x07\x00" + b"\0" * 20),
                       ("bundle.7z", b"7z\xbc\xaf\x27\x1c" + b"\0" * 20), ("bundle.tar.gz", b"\x1f\x8b\x08" + b"\0" * 20), ("clip.mp4", b"\0\0\0\x18ftypmp42" + b"\0" * 20)]:
        code, res = x.call("POST", "/api/chats", {"text": f"{x.name}: read this", "node": "auto", "docs": [doc(name, data)]})
        if code == 200:
            cid = res.get("id")
            x.later(lambda cid=cid: x.call("DELETE", f"/api/chats/{cid}"), "delete chat")
            x.call("POST", f"/api/chats/{cid}/stop", {})
            x.call("POST", f"/api/chats/{cid}/meta", {"title": f"{x.name} accepted {name}"})
            info = next((i for m in x.ok("GET", f"/api/chats/{cid}").get("messages") or [] for i in m.get("docs") or []), {})
            if not info.get("words") and not info.get("warning"):
                gaps.append(f"{name}: accepted with no text and no warning: {info}")
            else:
                x.lab.say("info", f"  {name}: accepted, {info.get('words')} words, warning {info.get('warning')!r} (a type Outpost reads now needs a read check)")
        elif code != 400 or not (res or {}).get("error"):
            gaps.append(f"{name}: {code} {str(res)[:80]}")
        else:
            x.lab.say("info", f"  {name}: refused: {res['error'][:100]}")
    assert not gaps, "; ".join(gaps)


@check("live.edit-yaml", "live")
def edit_yaml(x):
    src = "service:\n  name: api\n  replicas: 2\n  env:\n    LOG_LEVEL: info\n"
    a, files = _edit(x, "edit yaml", "In deploy.yaml set replicas to 5 and add the environment variable FEATURE_X: \"on\" under env. "
                     "Keep everything else. Write the result to out/deploy.yaml.", [doc("deploy.yaml", src)])
    _, data = pick(files, ".yaml", ".yml")
    t = data.decode("utf-8", "replace")
    assert "replicas: 5" in t, "replicas is not 5"
    assert "FEATURE_X" in t and "LOG_LEVEL: info" in t and "name: api" in t, f"an edit is missing or a key was lost: {t[:300]!r}"


@check("live.edit-html", "live")
def edit_html(x):
    src = "<html><body><h1>Menu</h1><ul><li>Soup</li><li>Salad</li></ul></body></html>\n"
    a, files = _edit(x, "edit html", "In menu.html add a list item Pie after Salad and change the heading to Today's menu. "
                     "Write the result to out/menu.html.", [doc("menu.html", src)])
    _, data = pick(files, ".html", ".htm")
    t = data.decode("utf-8", "replace")
    assert "<li>Pie</li>" in t.replace(" ", "") or "Pie" in t, "no Pie item"
    assert "Today" in t and "Soup" in t and "Salad" in t, f"an edit is missing or an item was lost: {t[:300]!r}"


# ---- second batch of formats (2026-12-12 loop): more code and config types, WebP, and files made from scratch ----

CODE_FORMATS = [
    ("events.jsonl", '{"id": 1, "kind": "start"}\n{"id": 2, "kind": "crash", "host": "web-3"}\n{"id": 3, "kind": "stop"}\n', "Which host had the crash event?", ["web-3"]),
    ("app.env", "DB_HOST=db.example.local\nDB_POOL=17\nDEBUG=false\n", "What is the DB pool size?", ["17"]),
    ("Dockerfile", "FROM debian:12-slim\nEXPOSE 7070\nCMD [\"/app/run\"]\n", "Which port does the image expose?", ["7070"]),
    ("Makefile", "build:\n\tgo build -o bin/fennec ./cmd/fennec\n", "What is the name of the built binary?", ["fennec"]),
    ("lib.rs", "pub const RETRIES: u32 = 9;\npub fn retries() -> u32 { RETRIES }\n", "What is RETRIES set to?", ["9"]),
    ("Main.java", "public class Main { static final String GREETING = \"Hej Saga\"; }\n", "What is the greeting?", ["saga"]),
    ("tool.rb", "TIMEOUT_SECONDS = 45\ndef run; sleep TIMEOUT_SECONDS; end\n", "How many seconds is the timeout?", ["45"]),
    ("api.proto", "syntax = \"proto3\";\nmessage Parcel { string barcode = 1; int32 weight_grams = 2; }\n", "Which field holds the weight?", ["weight_grams"]),
    ("change.diff", "--- a/conf.txt\n+++ b/conf.txt\n@@ -1 +1 @@\n-workers=4\n+workers=12\n", "What does the diff change workers to?", ["12"]),
    ("notes.rst", "Release notes\n=============\n\nThe codename of this release is *Tamarind*.\n", "What is the release codename?", ["tamarind"]),
    ("paper.tex", "\\documentclass{article}\\begin{document}\\title{Moss growth on north walls}\\end{document}\n", "What is the title of the paper?", ["moss"]),
    ("bracket.scad", "width = 64;\ncube([width, 10, 3]);\n", "How wide is the bracket in this OpenSCAD file?", ["64"]),
]


@check("live.read-code-types", "live")
def read_code_types(x):
    """JSONL, .env, Dockerfile, Makefile, Rust, Java, Ruby, Protocol Buffers, diff, reStructuredText, LaTeX and OpenSCAD, one chat each."""
    need_live(x)
    bad = []
    for name, content, q, words in CODE_FORMATS:
        _, _, a = new_chat(x, "read " + name, q + " Answer from the attached file, in a few words.", docs=[doc(name, content)])
        if not has(text_of(a), *words):
            bad.append(f"{name}: {text_of(a)[:80]!r}")
    assert not bad, f"{len(bad)} of {len(CODE_FORMATS)} formats answered wrong: " + "; ".join(bad)


MORE_FORMATS = [
    ("standup.ics", "BEGIN:VCALENDAR\nVERSION:2.0\nBEGIN:VEVENT\nSUMMARY:Standup\nLOCATION:Room Juniper\nDTSTART:20261214T093000Z\nEND:VEVENT\nEND:VCALENDAR\n",
     "Where is the standup held?", ["juniper"]),
    ("contact.vcf", "BEGIN:VCARD\nVERSION:3.0\nFN:Tove Lindqvist\nTITLE:Harbour master\nTEL:+46 555 0100\nEND:VCARD\n", "What is this person's job title?", ["master"]),
    ("film.srt", "1\n00:00:01,000 --> 00:00:03,000\nWhere is the lantern?\n\n2\n00:00:04,000 --> 00:00:06,500\nBehind the copper door.\n", "Where is the lantern, according to the subtitles?", ["copper"]),
    ("talk.vtt", "WEBVTT\n\n00:00:00.000 --> 00:00:02.000\nWelcome to the session on kelp farming.\n", "What is the session about?", ["kelp"]),
    ("invoice.eml", "From: billing@example.com\nTo: me@example.com\nSubject: Invoice 4471\nContent-Type: text/plain; charset=utf-8\n\nYour invoice 4471 is due on 20 January. Amount: 312 EUR.\n",
     "What amount is due according to this email?", ["312"]),
    ("analysis.ipynb", '{"cells": [{"cell_type": "markdown", "source": ["# Rainfall study"]}, {"cell_type": "code", "source": ["THRESHOLD_MM = 38\\n"], "outputs": []}], "nbformat": 4, "nbformat_minor": 5, "metadata": {}}',
     "What is THRESHOLD_MM in this notebook?", ["38"]),
    ("places.geojson", '{"type": "FeatureCollection", "features": [{"type": "Feature", "properties": {"name": "Pelican Pier"}, "geometry": {"type": "Point", "coordinates": [10.7, 59.9]}}]}',
     "What is the name of the place in this file?", ["pelican"]),
    ("hike.gpx", '<?xml version="1.0"?><gpx version="1.1" creator="x"><trk><name>Ridge Loop</name><trkseg><trkpt lat="61.0" lon="8.0"><ele>1402</ele></trkpt></trkseg></trk></gpx>',
     "What is the name of the track?", ["ridge"]),
    ("todo.org", "* TODO Renew the passport\n* DONE Book the ferry to Hirtshals\n", "Which item is done?", ["ferry"]),
]


@check("live.read-more-types", "live")
def read_more_types(x):
    """Calendar (.ics), contact (.vcf), subtitles (.srt, .vtt), email (.eml), notebook (.ipynb), GeoJSON, GPX and Org files, one chat each."""
    need_live(x)
    bad = []
    for name, content, q, words in MORE_FORMATS:
        try:
            _, _, a = new_chat(x, "read " + name, q + " Answer from the attached file, in a few words.", docs=[doc(name, content)])
        except AssertionError as e:  # refused (an older controller) or no answer: note it, try the rest
            bad.append(f"{name}: {str(e)[:100]}")
            continue
        if not has(text_of(a), *words):
            bad.append(f"{name}: {text_of(a)[:80]!r}")
    assert not bad, f"{len(bad)} of {len(MORE_FORMATS)} formats failed: " + "; ".join(bad)


@check("live.read-office-variants", "live")
def read_office_variants(x):
    """OpenDocument spreadsheet (.ods), an Excel binary workbook (.xlsb), and Word, Excel and PowerPoint macro and template files (.docm, .xltx, .ppsx), one chat each."""
    need_live(x)
    from .live_util import make_ods, make_docx, make_xlsx, make_pptx, make_xlsb
    cases = [
        ("stock.ods", make_ods([("Stock", [["Part", "Count"], ["Hinge", 37], ["Latch", 12]])]), "How many hinges are in stock?", ["37"]),
        ("memo.docm", make_docx(["Memo", "The offsite is in TROMSO this year."]), "Where is the offsite this year?", ["troms"]),
        ("plan.xltx", make_xlsx([("Plan", [["Phase", "Weeks"], ["Design", 6], ["Build", 11]])]), "How many weeks is the Build phase?", ["11"]),
        ("bins.xlsb", make_xlsb([("Bins", [["Bin", "Bolts"], ["North", 412], ["South", 96]])]), "How many bolts are in the North bin?", ["412"]),
        ("kiosk.ppsx", make_pptx(["Welcome", "Wifi password is HERON-42"]), "What is the wifi password on the slides?", ["heron-42"]),
    ]
    bad = []
    for name, data, q, words in cases:
        try:
            _, _, a = new_chat(x, "read " + name, q + " Answer from the attached file, in a few words.", docs=[doc(name, data)])
        except AssertionError as e:
            bad.append(f"{name}: {str(e)[:100]}")
            continue
        if not has(text_of(a), *words):
            bad.append(f"{name}: {text_of(a)[:80]!r}")
    assert not bad, f"{len(bad)} of {len(cases)} files failed: " + "; ".join(bad)


@check("live.read-apple", "live")
def read_apple(x):
    """Apple Numbers, Pages and Keynote files, one chat each: a real Numbers file (kept in cmd/outpost/testdata) and a Pages and a
    Keynote file built here."""
    need_live(x)
    import gzip, os
    from .live_util import make_iwork
    here = os.path.join(os.path.dirname(__file__), "..", "..", "cmd", "outpost", "testdata")
    cases = [
        ("stock.numbers", gzip.decompress(open(os.path.join(here, "iwork-stock.numbers.gz"), "rb").read()), "What is the Count for Hinge in the Parts table?", ["37"]),
        ("memo.pages", make_iwork({"Index/Document.iwa": [(0, "Memo. The offsite is in BERGEN this year."), (3, "Bring a coat.")]}), "Where is the offsite this year?", ["bergen"]),
        ("kiosk.key", make_iwork({"Index/Slide-1.iwa": [(3, "Welcome"), (3, "Wifi password is OSPREY-77")], "Index/Slide-2.iwa": [(3, "Thanks")]}),
         "What is the wifi password on the slides?", ["osprey-77"]),
    ]
    bad = []
    for name, data, q, words in cases:
        try:
            _, _, a = new_chat(x, "read " + name, q + " Answer from the attached file, in a few words.", docs=[doc(name, data)])
        except AssertionError as e:
            bad.append(f"{name}: {str(e)[:100]}")
            continue
        if not has(text_of(a), *words):
            bad.append(f"{name}: {text_of(a)[:80]!r}")
    assert not bad, f"{len(bad)} of {len(cases)} files failed: " + "; ".join(bad)


@check("live.read-office97", "live")
def read_office97(x):
    """Word, Excel and PowerPoint 97-2003 files (.doc, .xls, .ppt; written by LibreOffice, kept in cmd/outpost/testdata), one chat each."""
    need_live(x)
    import gzip, os
    here = os.path.join(os.path.dirname(__file__), "..", "..", "cmd", "outpost", "testdata")
    cases = [
        ("memo.doc", "Where is the offsite this year?", ["troms"]),
        ("calc.xls", "What is the Total in the Sum row?", ["13.5"]),
        ("deck.ppt", "What is the wifi password on the slides?", ["heron-42"]),
    ]
    bad = []
    for name, q, words in cases:
        data = gzip.decompress(open(os.path.join(here, f"office97-{name}.gz"), "rb").read())
        try:
            _, _, a = new_chat(x, "read " + name, q + " Answer from the attached file, in a few words.", docs=[doc(name, data)])
        except AssertionError as e:
            bad.append(f"{name}: {str(e)[:100]}")
            continue
        if not has(text_of(a), *words):
            bad.append(f"{name}: {text_of(a)[:80]!r}")
    assert not bad, f"{len(bad)} of {len(cases)} files failed: " + "; ".join(bad)


MAIL_EML = (
    "From: =?UTF-8?Q?Ren=C3=A9e_Lamb?= <renee@example.local>\r\n"
    "To: team@example.local\r\n"
    "Subject: =?UTF-8?B?T2Zmc2l0ZSDigJMgZmluYWwgZGV0YWlscw==?=\r\n"
    "Date: Tue, 01 Dec 2026 09:30:00 +0100\r\n"
    "MIME-Version: 1.0\r\n"
    "Content-Type: multipart/alternative; boundary=\"b1\"\r\n\r\n"
    "--b1\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: base64\r\n\r\n"
    + base64.encodebytes("Hello all,\n\nThe offsite bus leaves at 07:45 from the north car park. Bring a rain jacket.\n\nRenée\n".encode()).decode().replace("\n", "\r\n")
    + "--b1\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<p>(html copy)</p>\r\n--b1--\r\n"
)


MAIL_MBOX = (
    "From anna@example.local Mon Dec  1 09:00:00 2026\n"
    "From: Anna Berg <anna@example.local>\nSubject: Lunch\nDate: Mon, 01 Dec 2026 09:00:00 +0000\n\nLunch moves to 12:30 on Friday.\n\n"
    "From oskar@example.local Mon Dec  1 10:00:00 2026\n"
    "From: Oskar Lind <oskar@example.local>\nSubject: Office Wi-Fi\nDate: Mon, 01 Dec 2026 10:00:00 +0000\n"
    "Content-Type: text/plain; charset=utf-8\nContent-Transfer-Encoding: quoted-printable\n\n"
    "The new Wi-Fi password is lantern-58 from Monday. Please don=E2=80=99t share it.\n\n"
)


@check("live.read-email", "live")
def read_email(x):
    """Saved emails: an .eml whose text is base64 inside MIME parts, an Outlook .msg (cmd/outpost/testdata/mail-ship.msg.gz) and an .mbox mailbox, one chat each."""
    need_live(x)
    import gzip, os
    here = os.path.join(os.path.dirname(__file__), "..", "..", "cmd", "outpost", "testdata")
    cases = [
        ("offsite.eml", MAIL_EML.encode(), "When does the offsite bus leave, and who sent the email?", ["07:45", "renee"]),
        ("ship.msg", gzip.decompress(open(os.path.join(here, "mail-ship.msg.gz"), "rb").read()), "Which loading gate does the shipment use, and how many pallets?", ["7", "14"]),
        ("inbox.mbox", MAIL_MBOX.encode(), "In the mailbox, what is the new Wi-Fi password, and who sent that message?", ["lantern-58", "oskar"]),
    ]
    bad = []
    for name, data, q, words in cases:
        try:
            _, _, a = new_chat(x, "read " + name, q + " Answer from the attached email, in a few words.", docs=[doc(name, data)])
        except AssertionError as e:
            bad.append(f"{name}: {str(e)[:100]}")
            continue
        if not has(text_of(a), *words):
            bad.append(f"{name}: {text_of(a)[:80]!r}")
    assert not bad, f"{len(bad)} of {len(cases)} emails failed: " + "; ".join(bad)


def _tar_gz(files):
    import tarfile, gzip
    b = io.BytesIO()
    with tarfile.open(fileobj=b, mode="w") as t:
        for name, data in files:
            i = tarfile.TarInfo(name)
            i.size = len(data)
            t.addfile(i, io.BytesIO(data))
    return gzip.compress(b.getvalue())


@check("live.read-archives", "live")
def read_archives(x):
    """A .tar.gz with a README and a nested folder, and a single gzip-compressed log (.log.gz), one chat each."""
    need_live(x)
    import gzip
    tgz = _tar_gz([("release/README.md", b"# Harbor tool\nVersion 3.8. Install with make install.\n"),
                   ("release/config/defaults.toml", b"[net]\nlisten_port = 5193\n"),
                   ("release/bin/harbor", b"\x7fELF\x02\x01\x01binary")])
    log = gzip.compress(b"09:12 INFO start\n09:13 WARN slow disk\n09:14 ERROR job 8812 failed: quota exceeded\n")
    cases = [
        ("harbor-3.8.tar.gz", tgz, "Which port does the default config listen on, and what version is the tool?", ["5193", "3.8"]),
        ("worker.log.gz", log, "Which job failed, and why?", ["8812", "quota"]),
    ]
    bad = []
    for name, data, q, words in cases:
        try:
            _, _, a = new_chat(x, "read " + name, q + " Answer from the attached file, in a few words.", docs=[doc(name, data)])
        except AssertionError as e:
            bad.append(f"{name}: {str(e)[:100]}")
            continue
        if not has(text_of(a), *words):
            bad.append(f"{name}: {text_of(a)[:80]!r}")
    assert not bad, f"{len(bad)} of {len(cases)} archives failed: " + "; ".join(bad)


@check("live.read-webp", "live")
def read_webp(x):
    need_live(x)
    from .live_util import BADGER_WEBP
    _, _, a = new_chat(x, "read webp", "What word is written in this picture? Reply with the word only.",
                       images=[{"name": "sign.webp", "data": "".join(BADGER_WEBP)}], node=vision_node(x))
    expect(a, "badger")


@check("live.read-bmp-tiff", "live")
def read_bmp_tiff(x):
    """BMP and TIFF pictures (cmd/outpost/testdata/badger.{bmp,tif}.gz) are turned into PNG for the vision model, one chat each."""
    need_live(x)
    import base64, gzip, os
    here = os.path.join(os.path.dirname(__file__), "..", "..", "cmd", "outpost", "testdata")
    node = vision_node(x)
    bad = []
    for name in ("badger.bmp", "badger.tif"):
        data = gzip.decompress(open(os.path.join(here, name + ".gz"), "rb").read())
        _, _, a = new_chat(x, "read " + name, "What word is written in this picture? Reply with the word only.",
                           images=[{"name": name, "data": base64.b64encode(data).decode()}], node=node)
        if not has(text_of(a), "badger"):
            bad.append(f"{name}: {text_of(a)[:80]!r}")
    assert not bad, "; ".join(bad)


@check("live.make-docx", "live")
def make_docx_new(x):
    """A Word file made from scratch: Run code writes out/letter.docx and Outpost hands it back."""
    a, files = _edit(x, "make docx", OFFICE + "Write a short Word letter to out/letter.docx: a heading \"Welcome, Ines\", then a paragraph saying "
                     "her desk is number 42 on floor 3.", [])
    _, data = pick(files, ".docx")
    t = zip_text(data, "word/")
    assert has(t, "welcome", "ines", "42"), f"the letter lacks the heading or the desk number: {t[:300]!r}"
    need_valid_office(x, "letter.docx", data)


@check("live.make-xlsx", "live")
def make_xlsx_new(x):
    """A spreadsheet made from a CSV: Run code writes out/report.xlsx with the rows and a total."""
    src = "region,sales\nNorth,120\nSouth,95\nEast,210\n"
    a, files = _edit(x, "make xlsx", OFFICE + "Turn sales.csv into an Excel workbook out/report.xlsx with the same rows and a last row Total "
                     "with the sum of sales.", [doc("sales.csv", src)])
    _, data = pick(files, ".xlsx")
    t = zip_text(data, "xl/")
    assert has(t, "north", "east", "total"), f"the workbook lacks the rows: {t[:300]!r}"
    # As in live.edit-xlsx: the total may be the number or a formula over the three sales (openpyxl saves no result).
    formula = re.search(r"SUM\(\s*\$?B\$?[12]\s*:\s*\$?B\$?4\s*\)|B2\s*\+\s*B3\s*\+\s*B4", t, re.I)
    assert "425" in t or formula, f"the workbook lacks the total 425 (as a number or a SUM of the sales): {t[:300]!r}"
    if "425" not in t:
        x.lab.say("info", "  the total is a formula with no saved result: a viewer that does not recalculate shows it empty")
    need_valid_office(x, "report.xlsx", data)


@check("live.edit-odt-to-md", "live")
def odt_to_md(x):
    """Convert between formats: an OpenDocument file to Markdown."""
    from .live_util import make_odt
    a, files = _edit(x, "odt to md", "Convert minutes.odt to Markdown: the first line becomes a # heading and the rest stay as paragraphs. "
                     "Write it to out/minutes.md.", [doc("minutes.odt", make_odt(["Board minutes", "The budget was approved.", "Next meeting in June."]))])
    _, data = pick(files, ".md")
    t = data.decode("utf-8", "replace")
    assert "# Board minutes" in t and "approved" in t and "June" in t, f"the Markdown lacks the heading or the text: {t[:300]!r}"
