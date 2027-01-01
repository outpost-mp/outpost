#!/usr/bin/env python3
"""Fills the network model folder with a list of models and checks that each one works on this cluster.

CHANGES THE CLUSTER: downloads models to the controller's "Download here" network folder, and for each model loads it on
one idle node, asks it a few questions with known answers, unloads it, deletes the node's copy (unless it was there
before) and loads the node's own model back. Uses no Claude. Runs for hours or days; stop it with Ctrl-C or kill (it puts the
node back first) and start it again: models with a result are skipped.

  OUTPOST_LAB_URL=... OUTPOST_LAB_TOKEN=... OUTPOST_LAB_FINGERPRINT=... python3 testing/model_library.py LIST.json

LIST.json is a list of models, checked in this order (model_library_*.json: first_batch is a part of all; more and later add to it):
  {"name": "qwen3.5-0.8b-q8_0", "type": "Chat", "gb": 0.9, "repo": "owner/name", "files": ["x.gguf"], "mmproj": "mmproj.gguf"}
"catalog_id" may stand in place of repo, files and mmproj. "check": false downloads a model without loading it. Types:
Chat, Code, Vision, Translation, Embedding, Reranker, "Speech to text", Decision, Picture, Video. A model that is not in the catalog is added to Outpost with the type given here. For
Picture, "Picture edit" and Video "name" is the id of a model that Outpost offers (docs/images-generation.md) and nothing else is
needed. One whose license asks to be accepted is downloaded only: a person accepts it on the New image page, never this script.
Look at the files these models make: they are saved in the folder "pictures" beside the results.

Variables (the first three as in lab_smoke.py):
  OUTPOST_LIBRARY_STATE      results file, default model-library-results.json beside the list; a .md table is written next to it
  OUTPOST_LIBRARY_ONLY       names to do, comma separated (default all); a name given here is checked again
  OUTPOST_LIBRARY_NODES      node names to use (default all); OUTPOST_LIBRARY_SKIP_NODES names to leave alone
  OUTPOST_LIBRARY_PATIENCE   minutes without a download or a check after which it ends, default 0: it waits for ever
  OUTPOST_LIBRARY_DOWNLOADS  downloads at once, default 2
  OUTPOST_LIBRARY_CHECKS     models checked at once, each on a node of its own, default 4
  OUTPOST_LIBRARY_BIG_GB     models of this size or more download only in OUTPOST_LIBRARY_HOURS, default 60
  OUTPOST_LIBRARY_HOURS      local hours for those, default 23-7
  OUTPOST_LIBRARY_KEEP_FREE  GB to leave free in the folder, default 500
  OUTPOST_LIBRARY_PROJECT    id of an Outpost project that gets the progress page (model-library.md) in its Artifacts, at least every 10 minutes
  OUTPOST_LIBRARY_LOAD_TIMEOUT  seconds for a copy and load, default 7200
  OUTPOST_LIBRARY_TIDY=0     do not wait at the end to delete the last helper models from the nodes; the next start does
  OUTPOST_LAB_FAKE_MODEL=1   the rig's stand-in model: any answer passes
A result is "works", "weak" (it runs, and at least half of its answers are right, but too few), "fails" (it does not start, or its answers
are mostly wrong or empty) or "stored" (downloaded only). A weak or failing model was tried on a second node where one could be used.
Exit code 0 when every model of the list has a result and none failed.
"""
import base64
import json
import os
import re
import shutil
import signal
import struct
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
import zlib

FAKE = os.environ.get("OUTPOST_LAB_FAKE_MODEL") == "1"
POLL = float(os.environ.get("OUTPOST_LAB_POLL", "5"))
AUX = ("Embedding", "Reranker", "Speech to text", "Decision")
KINDS = {"Embedding": "embedding", "Reranker": "rerank", "Speech to text": "speech", "Decision": "decision"}  # as POST /api/models takes them
PICTURES = ("Picture", "Picture edit", "Video")
HELPER_IDLE = 360  # seconds after its last question when a helper model's server has stopped for certain (embedIdle in node_embed.go)
ANSWER_LIMIT = 1800  # seconds for one answer; without one by then the model is too slow there, and asking again would not help
QUIZ_LIMIT = 1200  # seconds after which a slow model that got everything right so far is not asked the rest
ROOM = 10e9  # bytes left free on a node's disk after a copy


class Failed(Exception):
    """The model gave a clear bad result."""


class Weak(Failed):
    """It runs and answers, and at least half of the answers are right, but not enough of them."""


class NotNow(Exception):
    """The model could not be tried: no result is kept, and it is tried again later."""


# ---------- grading (no cluster needed; tested in lab_unit_test.py) ----------

def has(text, *words):
    """Whether one of the words stands in the text as a whole word."""
    t = text.lower()
    return any(re.search(r"(?<!\w)" + re.escape(w.lower()) + r"(?!\w)", t) for w in words)


CHAT = [
    ("What is 17 + 26? Answer with the number only.", ["43"]),
    ("What is the capital of Australia? Answer with one word.", ["canberra"]),
    ("Which is the larger number, 9.9 or 9.11? Answer with the number only.", ["9.9"]),
    ("A train leaves at 14:20 and the trip takes 95 minutes. When does it arrive? Answer with the time only, like 08:15.", ["15:55", "3:55"]),
    ("Here is a note: 'The blue key opens the shed. The red key opens the garage.' Which key opens the garage? Answer with the colour only.", ["red"]),
]
TRANSLATE = [
    ("German", "The house is big and old.", [["haus"], ["groß", "gross"], ["alt"]]),
    ("French", "The cat drinks milk.", [["chat"], ["boit"], ["lait"]]),
    ("Spanish", "Tomorrow I will buy bread.", [["mañana"], ["pan"]]),
    ("Italian", "The book is on the table.", [["libro"], ["tavolo", "tavola"]]),
    ("Portuguese", "My brother lives in Lisbon.", [["irmão"], ["lisboa"]]),
]
READ_ASKS = ["OCR", "Free OCR.", "Convert this page to docling.", "Return the plain text of this page."]
SPEED_ASK = "Write about 120 words about how bread is made."
CODE_ASK = ("Write a Python function `merge_ranges(ranges)` that takes a list of (start, end) integer pairs in any order and returns a "
            "sorted list of tuples in which ranges that overlap or touch at an endpoint are merged. (1, 3) and (3, 5) become (1, 5). "
            "Do not change the input. Answer with one Python code block and nothing else.")
CODE_TEST = """
assert merge_ranges([]) == []
assert [tuple(x) for x in merge_ranges([(5, 7), (1, 3), (2, 4)])] == [(1, 4), (5, 7)]
assert [tuple(x) for x in merge_ranges([(1, 3), (3, 5)])] == [(1, 5)]
assert [tuple(x) for x in merge_ranges([(1, 10), (2, 3), (11, 12)])] == [(1, 10), (11, 12)]
a = [(4, 5), (1, 2)]; merge_ranges(a); assert a == [(4, 5), (1, 2)]
print("all-passed")
"""
TOOL = {"type": "function", "function": {"name": "get_weather", "description": "The weather in a city now",
        "parameters": {"type": "object", "properties": {"city": {"type": "string"}}, "required": ["city"]}}}
SEARCH = [  # question, the text that answers it; the others are the wrong texts
    ("How do I reset my password?", "Open Settings, choose Account, and press Forgot password to get a reset link by email."),
    ("When does the library close on Sunday?", "On Sundays the reading rooms are open from noon until five in the afternoon."),
    ("What does a cat eat?", "Domestic felines are carnivores and live mostly on meat and fish."),
    ("How is steel protected from rust?", "Coating iron alloys with zinc, called galvanising, keeps them from corroding."),
    ("Who painted the Mona Lisa?", "Leonardo da Vinci worked on the famous portrait in Florence from about 1503."),
    ("What is the boiling point of water at sea level?", "At normal air pressure the liquid turns to steam at 100 degrees Celsius."),
    ("How long should I boil an egg?", "For a firm yolk leave it in the simmering pot for nine to ten minutes."),
    ("Why is the sky blue?", "Air molecules scatter short wavelengths of sunlight more strongly than long ones."),
    ("How can I make my bread rise more?", "Give the dough more time in a warm place, and check that the yeast is fresh."),
    ("What should I do if the engine overheats?", "Pull over, switch the car off, and let it cool before you open the radiator cap."),
]
SPOKEN = ["The meeting moves to Thursday at noon in the large room.",
          "Please water the plants on the balcony every second evening.",
          "The old bridge was closed because the river had risen after the storm."]
DECIDE = [  # state, instructions, options, the right one
    ("The customer writes: my parcel arrived broken and I want my money back.", "Choose the team for this message.", ["refunds", "sales", "jobs"], "refunds"),
    ("The customer writes: do you have open positions for drivers?", "Choose the team for this message.", ["refunds", "sales", "jobs"], "jobs"),
    ("The customer writes: how much are 200 chairs for our office?", "Choose the team for this message.", ["refunds", "sales", "jobs"], "sales"),
    ("The room is 14 degrees. The target is 21 degrees.", "Choose what the heating should do.", ["heat", "off"], "heat"),
    ("The room is 26 degrees. The target is 21 degrees.", "Choose what the heating should do.", ["heat", "off"], "off"),
    ("The message: You won a prize! Send your bank PIN now to claim it.", "Is this message spam?", ["yes", "no"], "yes"),
    ("The message: Hi Sam, lunch at 12:30 tomorrow as usual?", "Is this message spam?", ["yes", "no"], "no"),
    ("The review: Terrible, it broke after one day.", "Choose the mood of the review.", ["positive", "negative"], "negative"),
    ("The review: I love it, best purchase this year.", "Choose the mood of the review.", ["positive", "negative"], "positive"),
    ("The light is red.", "You are driving a car. Choose what to do.", ["stop", "drive"], "stop"),
]


def code_of(text):
    """The last code block of an answer, or the whole answer when it has none."""
    blocks = re.findall(r"```[\w+-]*[ \t]*\n(.*?)```", text, re.S)
    return blocks[-1] if blocks else text


def word_errors(said, heard):
    """How many words were added, dropped or changed, as a share of the words said."""
    a, b = (re.findall(r"[a-z0-9]+", t.lower()) for t in (said, heard))
    row = list(range(len(b) + 1))
    for i, x in enumerate(a, 1):
        prev, row[0] = row[0], i
        for j, y in enumerate(b, 1):
            prev, row[j] = row[j], min(row[j] + 1, row[j - 1] + 1, prev + (x != y))
    return row[-1] / max(1, len(a))


FONT = {"2": "0e11010204081f", "4": "02060a121f0202", "7": "1f010204080808", "9": "0e11110f01020c"}


def png(w, h, dot):
    """A PNG of w by h with the colour dot(x, y) gives."""
    raw = b"".join(b"\0" + b"".join(bytes(dot(x, y)) for x in range(w)) for y in range(h))

    def part(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data))
    return b"\x89PNG\r\n\x1a\n" + part(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 2, 0, 0, 0)) + part(b"IDAT", zlib.compress(raw)) + part(b"IEND", b"")


def test_pictures():
    """[(PNG, question, right words)]: a number to read, circles to count, a colour and shape."""
    white, black, red, blue = (255, 255, 255), (0, 0, 0), (220, 30, 30), (30, 60, 220)

    def number(x, y):
        i, gx, gy = (x - 48) // 84, (x - 48) % 84 // 12, (y - 78) // 12
        if x < 48 or i > 3 or not 0 <= gy < 7 or gx > 4:
            return white
        return black if bytes.fromhex(FONT["7294"[i]])[gy] >> (4 - gx) & 1 else white

    def circles(x, y):
        return red if any((x - cx) ** 2 + (y - cy) ** 2 < 45 ** 2 for cx, cy in ((90, 80), (290, 90), (190, 200))) else white

    def square(x, y):
        return blue if 120 < x < 280 and 60 < y < 220 else white
    return [(png(384, 240, number), "Which number is written in this picture? Answer with the number only.", ["7294"]),
            (png(384, 280, circles), "How many circles are in this picture? Answer with the number only.", ["3", "three"]),
            (png(400, 280, square), "What colour is the square in this picture? Answer with one word.", ["blue"])]


def picture_problem(data):
    """What is wrong with a PNG a picture model made: damaged or all one colour; "" when neither. Reads the raw bytes only."""
    if data[:8] != b"\x89PNG\r\n\x1a\n":
        return "the file is not a PNG"
    pos, body = 8, b""
    while pos + 8 <= len(data):
        size, kind = struct.unpack(">I4s", data[pos:pos + 8])
        if kind == b"IDAT":
            body += data[pos + 8:pos + 8 + size]
        pos += size + 12
    try:
        raw = zlib.decompress(body)
    except zlib.error:
        return "the file is damaged"
    return "the picture is one flat colour" if len(zlib.compress(raw)) < len(raw) / 200 else ""


def key(m):
    """The model's name in Outpost's library and on nodes."""
    return ("img-" if m["type"] in PICTURES else "") + m["name"]


def picture_fits(view):
    """The nodes of GET /api/images/models as choose_node reads them. While a node could draw with its graphics card alone,
    the slower ones are left out, and so are processors while any card could: they take hours."""
    nodes = view.get("nodes") or []
    stays = {"offline", "paused", "busy", "a game is running"}  # what passes by itself; any other reason is a no

    def no(n):
        return n.get("fit") == "no" or not n.get("can_run") and not any((n.get("why") or "").startswith(x) for x in stays)
    speed = {"vram": 5, "split": 3, "ram": 1}
    best = max([speed.get(n.get("fit"), 0) for n in nodes if not no(n)] or [0])
    return [{"node_id": n["id"], "fit": "no" if no(n) or speed.get(n["fit"], 0) < best else n["fit"], "online": n.get("online"),
             "build_note": n.get("why") or "another node is much faster", "rating": speed.get(n.get("fit"), 0), "tps": n.get("vram") or 0} for n in nodes]


def build_number(node):
    """The llama.cpp build of a node as a number; 0 for a version name or none, as on machines that need an older build."""
    m = re.match(r"b(\d+)", str((((node.get("hello") or {}).get("runtime")) or {}).get("build") or ""))
    return int(m[1]) if m else 0


def in_hours(span, hour):
    a, b = (int(x) for x in span.split("-"))
    return a <= hour < b if a < b else hour >= a or hour < b


def choose_node(model, nodes, fits, held=()):
    """(node, why not): the best idle node for this model. nodes and fits are as /api/state and /api/models give them."""
    whys, best = [], None
    fit_of = {f["node_id"]: f for f in fits or []}
    size = model["bytes"]
    for n in nodes:
        name, hb, hello = n.get("name"), n.get("heartbeat") or {}, n.get("hello") or {}
        on_disk = key(model) in {m.get("name") for m in hello.get("models") or []}
        f, st = fit_of.get(n.get("id")), hb.get("storage") or {}
        limit, used = (n.get("storage_limit_gb") or 0) * 2 ** 30, st.get("total") or 0
        why = ""
        if n.get("id") in held:
            why = "failed there already"
        elif not n.get("online"):
            why = "offline"
        elif hb.get("paused"):
            why = "paused"
        elif n.get("lending_to") or n.get("pool_names"):
            why = "in a memory pool"
        elif hb.get("engine") or hello.get("attach"):
            why = "runs another model server"
        elif n.get("running_jobs") or hb.get("running_jobs") or hb.get("inference_busy") or n.get("benching") or hb.get("gpu_yielding"):
            why = "busy"
        elif f is not None and f.get("fit") == "no":
            why = f.get("build_note") or "too big for it"
        elif f is None and model["type"] not in AUX:
            why = "no fit known"
        elif hb.get("loaded_model") and (n.get("load_prefs") or {}).get("name") != hb["loaded_model"]:
            why = "its own model could not be put back"
        elif not on_disk and st.get("disk_free", 0) < size + ROOM:
            why = "not enough free disk"
        elif not on_disk and limit and used + size > limit:
            why = "over its storage limit, so Outpost would delete its other models"
        if why:
            whys.append(f"{name}: {why}")
            continue
        rank = ((f or {}).get("rating") or 0, (f or {}).get("tps") or 0, on_disk, not hb.get("loaded_model"), st.get("disk_free", 0))
        if best is None or rank > best[0]:
            best = (rank, n)
    return (best[1], "") if best else (None, "; ".join(whys) or "no nodes")


def table(todo, done, now=(), stored=0):
    """The page people follow: totals, what is going on now, then one row for each model."""
    rows = ["| Model | Type | GB | Result | Node | tok/s | Expected | Load, s | Details |", "| --- | --- | --- | --- | --- | --- | --- | --- | --- |"]
    for m in todo:
        r = done.get(m["name"]) or {"result": "waiting"}
        cells = [m["name"], m["type"], m.get("gb"), r["result"], r.get("node"), r.get("tps"), r.get("expected_tps"), r.get("load_s"), r.get("detail")]
        rows.append("| " + " | ".join("" if c is None else str(c).replace("|", "/").replace("\n", " ")[:300] for c in cells) + " |")
    n = {k: sum((done.get(m["name"]) or {}).get("result") == k for m in todo) for k in ("works", "weak", "fails", "stored")}
    return (f"# Model library check\n\n**{stored} of {len(todo)} downloaded.** {n['works']} work, {n['weak']} run but answer weakly, {n['fails']} fail, "
            f"{n['stored']} stored without a check, {len(todo) - sum(n.values())} waiting. Updated {time.strftime('%Y-%m-%d %H:%M')}.\n\n"
            + "".join(f"- {line}\n" for line in now or ["Nothing is running now."]) + "\n" + "\n".join(rows) + "\n")


# ---------- the cluster ----------

class Interruptible:
    """The lab module, except that a call ends when the run is halted, also one that waits long for an answer: Ctrl-C reaches
    only the main thread, and the checks run in others. Inside cleaning() calls go through, so that a node can be put back."""
    def __init__(self, lab, halt):
        self.lab, self.halt, self.here = lab, halt, threading.local()

    def __getattr__(self, name):
        return getattr(self.lab, name)

    def cleaning(self, on):
        self.here.cleaning = on

    def call(self, method, path, body=None, timeout=30):
        if getattr(self.here, "cleaning", False) or threading.current_thread() is threading.main_thread():
            return self.lab.call(method, path, body, timeout=timeout)
        if self.halt.is_set():
            raise KeyboardInterrupt
        if timeout <= 120:
            return self.lab.call(method, path, body, timeout=timeout)
        got = []
        t = threading.Thread(target=lambda: got.append(self.lab.call(method, path, body, timeout=timeout)), daemon=True)
        t.start()
        while t.is_alive():
            if self.halt.is_set():
                raise KeyboardInterrupt
            t.join(0.5)
        return got[0] if got else (0, {"error": "the call ended without an answer"})


class Library:
    def __init__(self, lab, todo, path):
        self.halt = threading.Event()
        self.lab, self.todo, self.path = Interruptible(lab, self.halt), todo, path
        self.active, self.crash, self.left_lock = {}, None, threading.Lock()  # active: node id -> (thread, model name)
        self.checks = max(1, int(os.environ.get("OUTPOST_LIBRARY_CHECKS") or 4))
        self.lock, self.stop = threading.Lock(), threading.Event()
        self.done, self.downloads = {}, {}
        if os.path.exists(path):
            with open(path, encoding="utf-8") as f:
                self.done = json.load(f)
        only = names("OUTPOST_LIBRARY_ONLY")
        self.queue = [m for m in todo if (m["name"].lower() in only if only else m["name"] not in self.done)]
        self.held, self.said, self.newest, self.counted = {}, {}, 0, {}
        self.patience = float(os.environ.get("OUTPOST_LIBRARY_PATIENCE") or 0) * 60
        # Copies a node could not delete yet, "node id/model" -> when they were used last. A file, so that a new start knows them.
        self.left_path, self.left = path + ".left", {}
        if os.path.exists(self.left_path):
            with open(self.left_path, encoding="utf-8") as f:
                self.left = json.load(f)
        self.parallel = int(os.environ.get("OUTPOST_LIBRARY_DOWNLOADS") or 2)
        self.big, self.hours = float(os.environ.get("OUTPOST_LIBRARY_BIG_GB") or 60), os.environ.get("OUTPOST_LIBRARY_HOURS") or "23-7"
        self.keep_free = float(os.environ.get("OUTPOST_LIBRARY_KEEP_FREE") or 500) * 1e9
        self.load_timeout = int(os.environ.get("OUTPOST_LIBRARY_LOAD_TIMEOUT") or 7200)
        self.checking, self.now, self.stored, self.sample, self.published = {}, [], 0, {}, 0.0
        self.project = os.environ.get("OUTPOST_LIBRARY_PROJECT", "").strip()

    def ok(self, method, path, body=None, timeout=60):
        code, res = self.lab.call(method, path, body, timeout=timeout)
        if code == 0:
            raise NotNow(f"the controller did not answer: {(res or {}).get('error')}")
        if code not in (200, 202):
            raise Failed(f"{path.split('?')[0]} returned {code}: {(res or {}).get('error', res)}")
        return res

    def once(self, key, text, level="info"):
        """Says a thing that stays true for hours only when it changes."""
        if self.said.get(key) != text:
            self.said[key] = text
            self.lab.say(level, text)

    def library(self):
        res = self.ok("GET", "/api/models")
        fits = res.get("fits") or {}
        return {m["name"]: {**m, "fits": fits.get(m["name"]) or []} for m in res.get("models") or []}

    def record(self, m, result, **more):
        r = {"result": result, "type": m["type"], "gb": m.get("gb"), "at": time.strftime("%Y-%m-%d %H:%M"), **more}
        with self.lock:
            self.done[m["name"]] = r
            if m in self.queue:
                self.queue.remove(m)
            with open(self.path + ".tmp", "w", encoding="utf-8") as f:
                json.dump(self.done, f, indent=1)
            os.replace(self.path + ".tmp", self.path)
        self.lab.say("ok" if result != "fails" else "FAIL", f"{m['name']}: {result}. {more.get('detail', '')}")
        self.publish()

    def look(self, lib):
        """Notes what is downloading now and how fast, for the page."""
        now, sample, lines = time.time(), {}, []
        for m in self.todo:
            r = lib.get(key(m)) or {}
            if r.get("status") not in ("downloading", "paused"):
                continue
            got, total = r.get("bytes_done") or 0, r.get("bytes_total") or 0
            sample[m["name"]] = (now, got)
            t0, b0 = self.sample.get(m["name"], (now, got))
            speed = f", {(got - b0) / (now - t0) / 1e6:.0f} MB/s" if now > t0 and got > b0 else ""
            lines.append(f"{'Downloading' if r['status'] == 'downloading' else 'Paused'}: {m['name']}, {100 * got / total if total else 0:.0f}% of {total / 1e9:.1f} GB{speed}")
        self.sample, self.now = sample, lines
        self.stored = sum((lib.get(key(m)) or {}).get("status") == "ready" for m in self.todo)

    def publish(self, every=0):
        """Writes the page beside the results and into the project; every: not sooner than this many seconds after the last time."""
        with self.lock:
            if time.time() - self.published < every:
                return
            self.published = time.time()
            text = table(self.todo, self.done, list(self.checking.values()) + self.now, self.stored)
            path = os.path.splitext(self.path)[0] + ".md"
            with open(path + ".tmp", "w", encoding="utf-8") as f:
                f.write(text)
            os.replace(path + ".tmp", path)
        if self.project:
            try:
                self.upload("model-library.md", text)
            except (OSError, ValueError) as e:
                self.once("upload", f"the page was not uploaded to the project: {e}", "warn")

    def upload(self, name, text):
        cut = "outpost" + os.urandom(12).hex()
        body = (f'--{cut}\r\nContent-Disposition: form-data; name="files"; filename="{name}"\r\n'
                f"Content-Type: text/markdown\r\n\r\n{text}\r\n--{cut}--\r\n").encode()
        self.raw("POST", f"/api/projects/{self.project}/artifacts", body, "multipart/form-data; boundary=" + cut).close()

    def raw(self, method, path, body=None, kind="application/json", timeout=60):
        h = {"Authorization": "Bearer " + self.lab.TOKEN, "Content-Type": kind}
        return urllib.request.urlopen(urllib.request.Request(self.lab.BASE + path, body, h, method=method), timeout=timeout, context=self.lab.CTX)

    # ----- downloads -----

    def folder(self):
        sh = next((s for s in self.ok("GET", "/api/model-shares").get("shares") or [] if s.get("downloads")), None)
        if sh is None or sh.get("state") != "ok":
            raise NotNow("no network folder is ticked Download here and reachable; without one the models would fill the controller's disk")
        return sh

    def feed(self):
        """Starts downloads, a few at a time, in the order of the list. Called again and again from its own thread."""
        lib, st = self.library(), self.ok("GET", "/api/state")
        self.look(lib)
        self.publish(every=600)
        if st.get("restart_hold"):
            return self.once("feed", "the controller waits for transfers so that it can restart: no new downloads until it has")
        with self.lock:
            want = list(self.queue)
        # Counted over the whole library: the owner's own downloads share the line too.
        room = self.parallel - sum(r.get("status") in ("downloading", "resolving") for r in lib.values())
        coming = sum(max(0, (r.get("bytes_total") or 0) - (r.get("bytes_done") or 0)) for r in lib.values() if r.get("status") in ("downloading", "resolving"))
        for m in want:
            if room <= 0:
                return
            r = lib.get(key(m))
            if r and r.get("status") == "failed" and self.downloads.get(m["name"], 0) < 3:
                self.ok("POST", f"/api/models/{quote(key(m))}/retry", {})
            elif r and r.get("status") == "paused" and "restart" in (r.get("error") or ""):
                self.ok("POST", f"/api/models/{quote(key(m))}/resume", {})
            elif r or self.downloads.get(m["name"], 0) >= 3:
                continue
            elif (m.get("gb") or 0) >= self.big and not in_hours(self.hours, time.localtime().tm_hour):
                self.once("hours", f"{m['name']} and other models of {self.big:.0f} GB or more wait for the hours {self.hours}")
                continue
            else:
                sh = self.folder()
                if (sh.get("free") or 0) - coming - (m.get("gb") or 0) * 1e9 < self.keep_free:
                    raise NotNow(f"folder {sh['name']} would have less than {self.keep_free / 1e9:.0f} GB free")
                body = {"catalog_id": m["catalog_id"]} if m.get("catalog_id") else {"repo": m.get("repo"), "files": m.get("files"), "mmproj": m.get("mmproj") or "",
                                                                                                    "name": m["name"], "kind": KINDS.get(m["type"], "chat")}
                try:
                    if m["type"] in PICTURES:
                        self.ok("POST", f"/api/images/models/{quote(m['name'])}/store", {})
                        res = self.library().get(key(m)) or {}
                    else:
                        res = self.ok("POST", "/api/models", {**body, "storage": "controller"})
                except Failed as e:
                    self.record(m, "fails", detail=f"download refused: {e}")
                    continue
                if res.get("share") != sh["id"]:
                    self.ok("DELETE", f"/api/models/{quote(key(m))}")
                    raise NotNow("the download did not go to the network folder, so it was removed again")
                self.lab.say("info", f"{m['name']}: downloading {m.get('gb')} GB")
            self.downloads[m["name"]] = self.downloads.get(m["name"], 0) + 1
            coming += (m.get("gb") or 0) * 1e9
            room -= 1

    def feeder(self):
        while not self.stop.is_set():
            try:
                self.feed()
            except (Failed, NotNow) as e:
                self.once("feed", f"downloads: {e}", "warn")
            except Exception as e:  # noqa: BLE001: this thread must outlive any surprise answer
                self.once("feed", f"downloads: {type(e).__name__}: {e}", "warn")
            self.stop.wait(max(POLL, 1) * 3)

    # ----- checking one model -----

    def next_model(self):
        """The next downloaded model with a free node: (model, library record, node), or None."""
        lib, st = self.library(), self.ok("GET", "/api/state")
        if st.get("restart_hold"):
            return self.once("next", "the controller is about to restart: no new checks until it has")
        nodes = [n for n in st.get("nodes") or [] if may_use(n) and n["id"] not in self.active]
        under_check = {name for _, name in self.active.values()}
        self.newest = max([build_number(n) for n in st.get("nodes") or []] or [0])
        views = {}
        for m in list(self.queue):
            if m["name"] in under_check:
                continue
            r = lib.get(key(m))
            if r and r.get("status") == "failed" and self.downloads.get(m["name"], 0) >= 3:
                self.record(m, "fails", detail="download failed: " + (r.get("error") or "no detail"))
            if not r or r.get("status") != "ready":
                continue
            if m.get("check") is False:
                self.record(m, "stored", detail="downloaded, not loaded")
                continue
            want = KINDS.get(m["type"])
            if want and not m.get("catalog_id") and not r.get(want):  # added as another type: Outpost would start it as a chat model
                try:
                    self.ok("POST", f"/api/models/{quote(key(m))}/kind", {"kind": want})
                except Failed as e:
                    self.once("kind " + m["name"], f"{m['name']}: its type could not be set: {e}", "warn")
            m["bytes"] = r.get("bytes_total") or int((m.get("gb") or 0) * 1e9)
            if m["type"] in PICTURES:
                views = views or {v["id"]: v for v in self.ok("GET", "/api/images/models").get("models") or []}
                r["view"] = v = views.get(m["name"]) or {}
                if not nodes:
                    continue
                if not v.get("accepted"):
                    self.record(m, "stored", detail="downloaded, not checked: its license has to be accepted on the New image page first")
                    continue
                r["fits"] = picture_fits(v)
            n, why = choose_node(m, nodes, r.get("fits"), self.held.get(m["name"], ()))
            if n:
                return m, r, n
            if nodes and all(f.get("fit") == "no" for f in r.get("fits") or [{}]):
                self.record(m, "stored", detail="no node can run it: " + why)
                continue
            if not self.active:  # otherwise it changes with every check
                self.once(m["name"], f"{m['name']} waits for a node. {why}")
        return None

    def ask(self, model, content, max_tokens=3000, **more):
        """One chat answer: (text, message, tokens a second). An answer that used up its tokens while thinking is a failure."""
        body = {"model": model, "stream": False, "store": False, "temperature": 0, "seed": 1, "max_tokens": max_tokens,
                "chat_template_kwargs": {"enable_thinking": False}, "messages": [{"role": "user", "content": content}], **more}
        since = time.monotonic()
        code, res = self.lab.call("POST", "/v1/chat/completions", body, timeout=ANSWER_LIMIT)
        if code == 0 and time.monotonic() - since >= ANSWER_LIMIT - 10:
            raise Failed(f"no answer within {ANSWER_LIMIT // 60} minutes")
        if code == 0:
            raise NotNow(f"the chat was cut off: {(res or {}).get('error')}")
        if code != 200:
            raise Failed(f"chat returned {code}: {str((res or {}).get('error', res))[:300]}")
        msg = ((res.get("choices") or [{}])[0]).get("message") or {}
        return msg.get("content") or "", msg, (res.get("timings") or {}).get("tokens_per_second") or 0

    def quiz(self, name, asks, need):
        """asks: [(content, test of the answer)]. Returns (details, median speed); fails below need right answers."""
        right, wrong, speeds, since = 0, [], [], time.monotonic()
        for i, (content, good) in enumerate(asks, 1):
            text, _, tps = self.ask(name, content)
            speeds += [tps] if tps else []
            if text.strip() and (FAKE or good(text)):
                right += 1
            else:
                wrong.append(f"{i}: {text.strip()[-60:]!r}" if text.strip() else f"{i}: no answer")
            if 2 <= i < len(asks) and not wrong and time.monotonic() - since > QUIZ_LIMIT:
                return f"{right} of {i} right, the other {len(asks) - i} not asked because it is slow here", sorted(speeds)[len(speeds) // 2] if speeds else 0
        detail = f"{right} of {len(asks)} right" + (" (wrong: " + "; ".join(wrong) + ")" if wrong else "")
        if right < need:
            raise (Weak if 2 * right >= len(asks) else Failed)(detail)
        return detail, sorted(speeds)[len(speeds) // 2] if speeds else 0

    def try_model(self, m, node, **body):
        return self.ok("POST", f"/api/models/{quote(m['name'])}/try", {"node": node["id"], **body}, timeout=self.load_timeout)

    def check_loaded(self, m, sees=False):
        """Every check of its type, also after a weak one, so that one run tells all there is to know: (details, speed)."""
        name, kind = m["name"], m["type"]
        if kind == "Document reader":
            return self.check_reader(name)
        if kind == "Translation":
            asks = [(f"Translate into {lang}. Answer with the translation only.\n\n{text}",
                     lambda t, w=words: all(has(t, *any_of) for any_of in w)) for lang, text, words in TRANSLATE]
        else:
            asks = [(q, lambda t, w=w: has(t, *w)) for q, w in CHAT]
        checks = [("", lambda: self.quiz(name, asks, 4)[0])]
        if kind == "Code":
            checks += [("", lambda: self.check_code(name)), ("", lambda: self.check_tool(name))]
        if kind == "Vision" or sees or m.get("mmproj"):
            pics = [([{"type": "text", "text": q}, {"type": "image_url", "image_url": {"url": "data:image/png;base64," + base64.b64encode(p).decode()}}],
                     lambda t, w=w: has(t, *w)) for p, q, w in test_pictures()]
            checks.append(("pictures ", lambda: self.quiz(name, pics, 3 if kind == "Vision" else 2)[0]))
        said, weak = [], False
        for label, check in checks:
            try:
                said.append(label + check())
            except Weak as e:
                weak = True
                said.append(f"{label}{e}")
            except Failed as e:
                raise Failed("; ".join([*said, f"{label}{e}"])) from None
        # The answers above are a word or two, too short for a speed.
        tps = self.ask(name, SPEED_ASK, 200)[2]
        if weak:
            raise Weak("; ".join(said) + (f"; {tps:.1f} tok/s" if tps else ""))
        return "; ".join(said), tps

    def check_reader(self, name):
        """A model that only turns pages into text: no questions to it, and each maker has its own words for the request."""
        pic, _, words = test_pictures()[0]
        image = {"type": "image_url", "image_url": {"url": "data:image/png;base64," + base64.b64encode(pic).decode()}}
        said, tps = "", 0
        for ask in READ_ASKS:
            text, _, speed = self.ask(name, [{"type": "text", "text": ask}, image], 500)
            said, tps = text.strip()[-80:] or said, speed or tps
            if text.strip() and (FAKE or any(w in re.sub(r"(?<=\d) (?=\d)", "", text) for w in words)):  # "7 2 9 4" is read right too
                return f"reads the number in a picture (asked: {ask!r})", tps
        raise Failed(f"does not read the number in a picture: {said!r}" if said else "no answer to a picture")

    def check_code(self, name):
        text, _, _ = self.ask(name, CODE_ASK)
        return self.run_code(code_of(text) + CODE_TEST)

    def check_tool(self, name):
        _, msg, _ = self.ask(name, "What is the weather in Oslo right now? Use the tool.", tools=[TOOL])
        calls = msg.get("tool_calls") or []
        try:
            good = calls[0]["function"]["name"] == "get_weather" and has(json.loads(calls[0]["function"]["arguments"])["city"], "oslo")
        except (IndexError, KeyError, TypeError, ValueError):
            good = False
        if not good and not FAKE:
            raise (Weak if calls or msg.get("content") else Failed)(f"no proper tool call: {str(calls or msg.get('content'))[:200]}")
        return "tool call right"

    def run_code(self, code):
        """Runs the model's function with its tests as a command on a node that allows commands, inside that node's
        sandbox: never on this machine, which holds the token and maybe other secrets."""
        n = next((n for n in self.ok("GET", "/api/state").get("nodes") or [] if may_use(n) and n.get("online") and n.get("exec_enabled")
                  and (n.get("hello") or {}).get("os") == "linux" and not (n.get("heartbeat") or {}).get("paused")), None)
        if n is None:
            return "function not run (no Linux node to use allows commands)"
        jid = self.ok("POST", f"/api/nodes/{n['id']}/jobs", {"command": "python3 -I check.py", "input_name": "check.py", "input_text": code, "timeout_s": 60})["job_id"]
        end = time.time() + 180
        while time.time() < end:
            j = self.ok("GET", f"/api/jobs/{jid}")
            if j.get("status") not in ("queued", "dispatched", "running"):
                out = j.get("exec_output") or {}
                if "all-passed" in (out.get("stdout_tail") or "") or FAKE:
                    return "function passes its tests"
                if out.get("exit_code") in (None, 126, 127):  # the command itself did not run
                    return f"function not run on {n['name']} ({str(j.get('error') or out.get('stderr_tail') or 'no output')[:120]})"
                raise Weak("its function is wrong: " + ((out.get("stderr_tail") or "").strip().splitlines() or ["no output"])[-1][:200])
            time.sleep(POLL)
        raise NotNow("the test of its function did not end within 3 minutes")

    def check_aux(self, m, node):
        if m["type"] == "Speech to text":
            clips = spoken_clips()
            errs = [word_errors(line, self.try_model(m, node, audio=base64.b64encode(wav).decode())["text"]) for line, wav in clips]
            worst = sum(errs) / len(errs)
            detail = f"{100 * worst:.0f}% of the words wrong"
            good, half = worst <= 0.1, worst <= 0.5
        elif m["type"] == "Decision":
            right = 0
            for state, ask, options, want in DECIDE:
                r = self.try_model(m, node, state=state, instructions=ask, options=[{"key": o} for o in options])
                right += r.get("choice") == want
            detail, good, half = f"{right} of {len(DECIDE)} right", right >= 9, right >= 7  # guessing gets about 5
        else:
            docs, right = [d for _, d in SEARCH], 0
            for i, (q, _) in enumerate(SEARCH):
                s = self.try_model(m, node, query=q, docs=docs)["scores"]
                right += len(s) == len(docs) and max(range(len(s)), key=s.__getitem__) == i
            detail, good, half = f"the right text came first in {right} of {len(SEARCH)}", right >= 9, right >= 5
        if not good and not FAKE:
            raise (Weak if half else Failed)(detail)
        return detail

    def check_picture(self, m, view, node):
        """Puts the model on the node, asks for one file and looks at it."""
        name, end = m["name"], time.time() + self.load_timeout

        def there():
            v = next((v for v in self.ok("GET", "/api/images/models").get("models") or [] if v["id"] == name), {})
            return {n["id"] for n in v.get("nodes") or [] if n.get("has_model")}, {n["id"] for n in v.get("nodes") or [] if n.get("ready")}
        had, ready = there()
        if node["id"] not in ready:
            before = ((self.ok("GET", "/api/state").get("ops") or {}).get(node["id"]) or {}).get("updated")
            self.ok("POST", f"/api/images/models/{quote(name)}/install", {"node": node["id"]})
            while node["id"] not in there()[1]:
                op = (self.ok("GET", "/api/state").get("ops") or {}).get(node["id"]) or {}
                if op.get("state") == "failed" and op.get("updated") != before:
                    raise Failed(f"not installed: {op.get('error') or 'no detail'}")
                if time.time() > end:
                    raise Failed(f"not installed within {self.load_timeout} s")
                time.sleep(POLL)
        body = {"model": name, "prompt": "a red apple on a white table, photo", "count": 1, "seed": 7}
        if view.get("input"):  # it changes a picture (required) or can
            body.update(prompt="make the circles green", image=base64.b64encode(test_pictures()[1][0]).decode())
        g = self.ok("POST", "/api/images", body)
        gid, end = g.get("id") or (g.get("gen") or {}).get("id"), time.time() + 3600
        while time.time() < end:
            g = self.ok("GET", f"/api/images/{gid}")
            it = ((g.get("gen") or g).get("items") or [{}])[0]
            if it.get("node") and it["node"] != node["id"] and it["node"] not in had and it["node"] + "/" + key(m) not in self.left:
                self.left[it["node"] + "/" + key(m)] = time.time()  # Outpost chose another node, which now has a copy too
                self.save_left()
            if it.get("status") in ("failed", "cancelled"):
                raise Failed(f"{it['status']}: {it.get('error') or 'no detail'}")
            if it.get("status") == "done":
                with self.raw("GET", f"/api/images/{gid}/files/0", timeout=300) as r:
                    data = r.read()
                folder = os.path.join(os.path.dirname(os.path.abspath(self.path)), "pictures")
                os.makedirs(folder, exist_ok=True)
                with open(os.path.join(folder, f"{name}.{re.sub('[^a-z0-9]', '', it.get('ext') or '') or 'png'}"), "wb") as f:
                    f.write(data)
                bad = f"the file has only {len(data)} bytes" if len(data) < 1000 else "" if it.get("ext") not in (None, "", "png") else picture_problem(data)
                if bad and not FAKE:
                    raise Failed(bad)
                return {"node": it.get("node_name") or node["name"], "detail": f"made a file of {len(data) / 1e6:.1f} MB in {it.get('seconds') or 0:.0f} s; look at it"}
            time.sleep(POLL)
        self.lab.call("POST", f"/api/images/{gid}/cancel", {})
        raise Failed("no file within an hour")

    def check(self, m, rec, node):
        """Runs one model on one node and always puts the node back."""
        import lab_bench
        import lab_pool
        lab, name = self.lab, key(m)
        had, prefs = lab_pool._loaded(node), node.get("load_prefs") or {}
        was_there = name in {x.get("name") for x in (node.get("hello") or {}).get("models") or []} and node["id"] + "/" + name not in self.left
        self.checking[node["id"]] = f"Checking: {name} on {node['name']}, since {time.strftime('%H:%M')}"
        self.publish(every=60)
        lab.say("info", f"{name}: checking on {node['name']}" + (f" (it had {had} loaded)" if had else ""))
        fit = next((f for f in rec.get("fits") or [] if f.get("node_id") == node["id"]), {})
        out = {"node": node["name"], "expected_tps": round(fit["tps"], 1) if fit.get("tps") and m["type"] not in AUX + PICTURES else None}
        try:
            if m["type"] in PICTURES:
                out.update(self.check_picture(m, rec["view"], node))
            elif m["type"] in AUX:
                out["detail"] = self.check_aux(m, node)
            else:
                if had != name:
                    try:
                        out["load_s"] = round(lab_bench._load(lab, node, {"name": name}, self.load_timeout))
                    except lab_bench.Failed as e:
                        raise Failed(str(e)) from None
                    self.wait_ready(node, name)
                out["detail"], tps = self.check_loaded(m, bool(rec.get("vision")))
                out["tps"] = round(tps, 1) or None
                if tps and fit.get("tps") and not 0.5 <= tps / fit["tps"] <= 2:
                    out["detail"] += f"; speed is far from the {fit['tps']:.1f} tok/s Outpost expected"
        finally:
            lab.cleaning(True)
            try:
                self.put_back(node, name, had, prefs, was_there, m["type"] in AUX + PICTURES)
            finally:
                lab.cleaning(False)
                self.checking.pop(node["id"], None)
        return out

    def wait_ready(self, node, name):
        end = time.time() + 300
        while time.time() < end:
            n = next((x for x in self.ok("GET", "/api/state").get("nodes") or [] if x["id"] == node["id"]), {})
            hb = n.get("heartbeat") or {}
            if hb.get("llama_error"):
                raise Failed("llama.cpp stopped: " + hb["llama_error"][:300])
            if hb.get("loaded_model") == name and hb.get("inference_ready"):
                break
            time.sleep(POLL)
        else:
            raise Failed("loaded, but not ready to answer within 5 minutes")
        # Outpost measures a newly loaded model's speed by itself, which on a slow node takes longer than a chat waits for a free one.
        time.sleep(POLL * 4)
        end = time.time() + 1800
        while time.time() < end:
            n = next((x for x in self.ok("GET", "/api/state").get("nodes") or [] if x["id"] == node["id"]), {})
            if not (n.get("benching") or n.get("running_jobs") or (n.get("heartbeat") or {}).get("inference_busy")):
                return
            time.sleep(POLL * 2)

    def put_back(self, node, name, had, prefs, was_there, helper=False):
        import lab_bench
        import lab_pool
        lab = self.lab
        now = lab_pool._find(lab_pool._state(lab), node["name"]) or {}
        op = lab_pool._op(lab_pool._state(lab), node["id"])
        # Stopped while the model was still being copied or started: Outpost refuses the node's own model until that load is ended.
        # A copy that is "done" is followed by the start, so only a failed one ends it. A helper model runs
        # beside the node's own, so its copy takes nothing away.
        over = {"model.load": ("ready", "failed"), "model.push": ("failed",)}.get(op.get("op"))
        starting = not helper and over is not None and op.get("target") == name and op.get("state") not in over
        slow = ""
        if had != name and (starting or lab_pool._loaded(now) == name):
            try:
                lab_bench._unload(lab, node, 300)
            except lab_bench.Failed as e:
                slow = str(e)  # the answer may only have been late: what counts is how the node ends up
        if not was_there:
            self.left[node["id"] + "/" + name] = time.time()
            self.save_left()
            if not helper:
                for _ in range(6):  # refused while the model is still being let go
                    self.tidy(after=0, only=node["id"] + "/" + name)
                    if node["id"] + "/" + name not in self.left:
                        break
                else:
                    lab.fail(f"{node['name']}: the copy of {name} is still on it")
        # A load that failed leaves the node with its own model, but with the failed one as its load setting, which it would
        # load after a restart. So the setting counts too. A node whose model rests (unloaded while idle) has only the setting.
        own = had or prefs.get("name")
        now = lab_pool._find(lab_pool._state(lab), node["name"]) or {}
        asked = (now.get("load_prefs") or {}).get("name")
        if own and own != name and (had and lab_pool._loaded(now) != had or asked != own):
            lab_pool._reload(lab, node, prefs, node["name"], own)
        elif not own and asked == name:
            self.ok("POST", f"/api/nodes/{node['id']}/unload", {})
        if slow:
            now = lab_pool._find(lab_pool._state(lab), node["name"]) or {}
            back = now.get("online") and lab_pool._loaded(now) != name and (now.get("load_prefs") or {}).get("name") != name
            if back:
                lab.say("warn", f"{node['name']}: {slow}; it is back as it was")
            else:
                lab.fail(f"{node['name']}: {slow}")

    def save_left(self):
        with self.left_lock:
            with open(self.left_path + ".tmp", "w", encoding="utf-8") as f:
                json.dump(dict(self.left), f)
            os.replace(self.left_path + ".tmp", self.left_path)

    def tidy(self, after=HELPER_IDLE, only=""):
        """Deletes the checked copies from the nodes. A helper model's server keeps its file open for some minutes after
        the last question and the node refuses until then, so those wait."""
        for key, since in list(self.left.items()):
            if only and key != only or time.time() - since < after:
                continue
            node, name = key.split("/", 1)
            self.lab.call("DELETE", f"/api/nodes/{node}/models/{quote(name)}")
            time.sleep(POLL)
            n = next((x for x in self.ok("GET", "/api/state").get("nodes") or [] if x.get("id") == node), None)
            if n is None or n.get("online") and name not in {x.get("name") for x in (n.get("hello") or {}).get("models") or []}:
                self.left.pop(key, None)
                self.save_left()

    def tidy_all(self):
        """At the end: waits for the last helper servers to stop, unless told not to."""
        if self.left and os.environ.get("OUTPOST_LIBRARY_TIDY") != "0":
            self.lab.say("info", f"{len(self.left)} copies are left on nodes; waiting up to {HELPER_IDLE * 2 // 60} minutes for their servers to stop")
            end = time.time() + HELPER_IDLE * 2
            while self.left and time.time() < end:
                try:
                    self.tidy()
                except NotNow as e:
                    self.once("tidy", f"clean-up: {e}", "warn")
                time.sleep(max(POLL, 1) * 2)
        for key in self.left:
            self.lab.say("warn", f"still on a node, deleted when this script next runs: {key}")

    def check_one(self, m, rec, node):
        """One model on one node, in a thread of its own."""
        before = len(self.lab.failures)
        try:
            try:
                self.record(m, "works", **self.check(m, rec, node))
            except Failed as e:
                # One bad node must not condemn a model: a second node is asked before it counts as failing.
                held = self.held.setdefault(m["name"], {})
                held[node["id"]] = (f"{node['name']}: {e}", isinstance(e, Weak))
                # Nor must an old llama.cpp: only failures on the newest build in the cluster count towards the two.
                self.counted[m["name"]] = self.counted.get(m["name"], 0) + (build_number(node) >= self.newest)
                if self.counted[m["name"]] < 2 and any(f.get("online") and f.get("fit") != "no" and f["node_id"] not in held for f in rec["fits"]):
                    self.lab.say("warn", f"{m['name']} failed on {node['name']} ({e}); it is tried on another node too")
                else:
                    self.record(m, "weak" if any(w for _, w in held.values()) else "fails", node=node["name"], detail=" / ".join(t for t, _ in held.values()))
            except NotNow as e:
                self.once("run " + node["id"], f"waiting: {e}", "warn")
                self.halt.wait(max(POLL, 1) * 6)
        except KeyboardInterrupt:
            pass  # halted; the node was put back on the way here
        except Exception as e:  # noqa: BLE001: raised again in run
            self.crash = e
            self.halt.set()
        if len(self.lab.failures) > before and not self.halt.is_set():
            self.lab.say("FAIL", "stopping: a node was not put back as it was")
            self.halt.set()

    def ended(self):
        """Forgets the checks that are over: (some ended, some still run)."""
        over = [n for n, (t, _) in self.active.items() if not t.is_alive()]
        for n in over:
            del self.active[n]
        return bool(over), bool(self.active)

    def run(self):
        threading.Thread(target=self.feeder, daemon=True).start()
        since = time.time()
        try:
            while (self.queue or self.active) and not self.halt.is_set():
                try:
                    if any(self.ended()):
                        since = time.time()
                    self.tidy()
                    got = self.next_model() if len(self.active) < self.checks else None
                    if got:
                        m, rec, node = got
                        t = threading.Thread(target=self.check_one, args=got)
                        self.active[node["id"]] = (t, m["name"])
                        t.start()
                        continue
                    if self.now:  # something is downloading
                        since = time.time()
                    if self.patience and time.time() - since > self.patience:
                        self.lab.say("info", f"{len(self.queue)} models are left: nothing could be done for {self.patience / 60:.0f} minutes")
                        return
                    time.sleep(max(POLL, 1) * 2 if not self.active else POLL)
                except NotNow as e:
                    self.once("run", f"waiting: {e}", "warn")
                    time.sleep(max(POLL, 1) * 6)
        finally:
            self.halt.set()
            for t, _ in list(self.active.values()):  # each puts its node back first
                t.join()
            self.active.clear()
            self.stop.set()
            try:
                self.look(self.library())
            except (Failed, NotNow):
                pass  # the page keeps what was known last
            self.publish()
        if self.crash:
            raise self.crash


def may_use(node):
    use, name = names("OUTPOST_LIBRARY_NODES"), (node.get("name") or "").lower()
    return (not use or name in use) and name not in names("OUTPOST_LIBRARY_SKIP_NODES")


def names(var):
    return {x.strip().lower() for x in os.environ.get(var, "").split(",") if x.strip()}


def quote(s):
    return urllib.parse.quote(s, safe="")


def spoken_clips():
    """[(line, 16 kHz WAV)], spoken by this machine's voice program."""
    from lab_checks.live_files import _wav16k
    out = []
    with tempfile.TemporaryDirectory() as d:
        for i, line in enumerate(SPOKEN):
            f = os.path.join(d, f"{i}.wav")
            espeak = shutil.which("espeak-ng") or shutil.which("espeak")
            if shutil.which("say"):
                cmd = ["say", "-o", f, "--data-format=LEI16@16000", "--channels=1", line]
            elif espeak:
                cmd = [espeak, "-w", f, line]
            else:
                raise NotNow("speech models need a voice program on this machine: macOS say, or espeak-ng")
            subprocess.run(cmd, check=True, timeout=60)
            with open(f, "rb") as r:
                out.append((line, _wav16k(r.read())))
    return out


def main():
    if len(sys.argv) != 2 or sys.argv[1].startswith("-"):
        print(__doc__)
        return 2
    with open(sys.argv[1], encoding="utf-8") as f:
        todo = json.load(f)
    seen = set()
    for m in todo:
        bad = not m.get("name") or not m.get("type") or m["name"] in seen
        if bad or m["type"] not in PICTURES and not m.get("catalog_id") and not (m.get("repo") and m.get("files")):
            print(f"this entry needs a name of its own, a type, and a catalog_id or repo and files: {m}", file=sys.stderr)
            return 2
        paths = [f.lower() for f in [*(m.get("files") or []), m.get("mmproj") or ""] if f]
        if len(set(paths)) < len(paths):
            print(f"two files of {m['name']} differ only in capitals: on macOS and Windows one would replace the other", file=sys.stderr)
            return 2
        seen.add(m["name"])
    import lab_smoke as lab
    lab.pin_certificate()
    path = os.environ.get("OUTPOST_LIBRARY_STATE") or os.path.join(os.path.dirname(os.path.abspath(sys.argv[1])), "model-library-results.json")
    lib = Library(lab, todo, path)
    lab.say("info", f"{len(lib.queue)} of {len(todo)} models to do; results in {path}")
    # A program started in the background by a shell script ignores Ctrl-C, and SIGTERM would end it without putting the node back.
    for sig in (signal.SIGINT, signal.SIGTERM):
        signal.signal(sig, signal.default_int_handler)
    try:
        lib.run()
        lib.tidy_all()
    except KeyboardInterrupt:
        lab.say("warn", "stopped; downloads that were started go on in Outpost")
        return 1
    return 1 if lab.failures or lib.queue or any(r["result"] == "fails" for r in lib.done.values()) else 0


if __name__ == "__main__":
    sys.exit(main())
