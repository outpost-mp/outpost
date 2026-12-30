#!/usr/bin/env python3
"""Days-long soak of a throwaway cluster, in short slices: steady chats, API calls, files and tasks, with restarts,
updates and rollbacks for part of each day, looking for slow leaks, stuck work and lost data.

    OUTPOST_LAB_CLUSTER=lab2 OUTPOST_LAB_URL=... OUTPOST_LAB_TOKEN=... python3 testing/lab_soak.py
    python3 testing/lab_soak.py --report      # only judge and print what the slices so far recorded

It CHANGES the cluster: it makes and deletes chats, projects and tasks named "lab-soak ...", restarts the controller
and the nodes, and moves them between versions. It refuses to run unless OUTPOST_LAB_CLUSTER is "lab2".
.gitea/workflows/lab-soak.yml starts a slice every 30 minutes while the repository variable OUTPOST_SOAK is "on".

While OUTPOST_SOAK is "releases" the cluster follows the stable releases instead: a new one is installed and gets the
smoke, inspect and features checks (testing/lab_smoke.py, tiers read, account and write), and then slices run for one day.
Until the next release nothing happens. OUTPOST_SOAK_RELEASES=1 is that mode by hand.

One slice (OUTPOST_SOAK_MINUTES, default 20):
  1. gives way at once when another job waits for the same runner, and looks again every 30 s while it works
  2. reads the idle numbers: goroutines, heap, memory and open files of the controller and of each node (GET /metrics),
     chats, tasks and disk space
  3. OUTPOST_SOAK_WORKERS (3) people at once: chats with follow-ups, Stop, Regenerate, edits, deletes mid-answer, API
     streams read to the end or dropped half way, live pages opened and dropped, projects with files, commands, one task
  4. in the rough hours (00:00 to 06:00 UTC) it also breaks something in the middle: node restart, model unload and
     load, Unload while the node is away (it must be refused and forget nothing), node or controller rollback and update, update of everything to the newest release, in turn. The other 18 hours have no restart, so a slow leak shows
  5. lets everything settle, then checks: every node online and listed once, model ready, nothing still running or
     answering, no error reports or crashes in the logs, the kept chats still there word for word, and no process
     restarted that this script did not restart

Every slice adds one line to the state file (~/.cache/outpost-soak/<cluster>.jsonl on the runner; OUTPOST_SOAK_STATE).
It holds numbers and check results only. A task that failed, was interrupted or got stuck has its error, its parts and its last
steps written to the job log before it is deleted, without addresses, logins or tokens (scrub()). A leak is judged over one process's life: at least 8 hours of idle readings,
clearly and steadily rising (see leaks()).

Environment, besides OUTPOST_LAB_URL, _TOKEN and _FINGERPRINT (testing/lab_smoke.py):
  OUTPOST_LAB_PASSWORD    optional: the admin password; adds the live pages and the search of the logs
  OUTPOST_SOAK_MODE       steady, rough or auto (default: by the hour)
  OUTPOST_SOAK_BREAK      rough only: one break by name instead of the next in turn
  OUTPOST_SOAK_SETTLE     seconds to wait before the idle reading at the end (default 75)
  OUTPOST_LAB_RAN         optional file: what this run tested: "soak", "release", "look" (for a new release), or empty when it gave
                          way (testing/lab_issue.py reads it)
  OUTPOST_SOAK_ACTIONS_URL, _TOKEN  the runner's own Gitea repository API and job token, to see waiting jobs
Exit code 0 when all is well or the slice gave way, 1 when a check failed.
"""
import http.cookiejar
import io
import json
import os
import random
import re
import statistics
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
import zipfile

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)

NAME = "lab-soak"
CANARIES = 3            # chats kept for the whole soak and compared word for word
ANSWER_LIMIT = 420      # seconds one answer may take with everything busy; longer counts as stuck
SERIES = {              # metric suffix: least growth that counts, in its own unit
    "goroutines": 25,
    "heap_bytes": 24 << 20,
    "resident_bytes": 64 << 20,
    "open_files": 20,
}
# what a Load is asked with, as the node's saved settings name them
LOAD_KEYS = ("name", "ctx", "gpu_layers", "threads", "cache_type", "flash_attn", "draft", "parallel", "cpu_moe")
BREAKS = ["update", "node-restart", "unload", "node-rollback", "ctl-rollback", "unload-away"]
SOAK_DAY = 24 * 3600    # how long a new release is soaked in "releases" mode
RETRY = 6 * 3600        # before an update that failed is tried again
PROMPTS = [
    "Name three uses for a paper clip.",
    "Write a short paragraph about how rain forms.",
    "Explain what a hash map is in two sentences.",
    "Write a Python function that adds two numbers.",
    "List five fruits and one fact about each.",
]
LONG = "Write a detailed essay of about 800 words on how suspension bridges carry their load, with headings."


# ---------- judging what was recorded (no network; tested in lab_unit_test.py) ----------

def leaks(slices):
    """Findings for every number that keeps rising in one process's life. Each slice has "idle": {process: {"start": t,
    metric: value}} read before its load began, and "at". One life is the readings with the same start; only lives still going are judged, or one
    finding would keep every later slice red.

    A reading counts from an hour after the start (caches fill first). It takes 8 hours and 12 readings; then the median
    of the last quarter must be above the first quarter's by a fifth and by the metric's least growth, and also the
    middle must lie between them: a step up that then stays flat (a cache that filled) is not a leak."""
    newest = next((s["idle"] for s in reversed(slices) if s.get("idle")), {})
    lives = {}
    for s in slices:
        for who, m in (s.get("idle") or {}).items():
            start = m.get("start")
            if not start or s["at"] - start < 3600 or start != (newest.get(who) or {}).get("start"):
                continue
            for metric in SERIES:
                if m.get(metric):
                    lives.setdefault((who, start, metric), []).append((s["at"], m[metric]))
    out = []
    for (who, start, metric), pts in sorted(lives.items()):
        pts.sort()
        hours = (pts[-1][0] - pts[0][0]) / 3600
        if len(pts) < 12 or hours < 8:
            continue
        q = len(pts) // 4
        vals = [v for _, v in pts]
        first, late = statistics.median(vals[:q]), statistics.median(vals[-q:])
        mid = statistics.median(vals[q:-q])
        grown = late - first
        if grown < SERIES[metric] or late < first * 1.2:
            continue
        if not first + grown * 0.2 <= mid <= first + grown * 0.8:
            continue
        out.append(f"{who}: {metric} keeps rising, {show(metric, first)} to {show(metric, late)} over {hours:.0f} h "
                   f"without a restart ({show(metric, grown / hours)} an hour)")
    return out


def show(metric, v):
    return f"{v / (1 << 20):.1f} MB" if metric.endswith("bytes") else f"{v:.1f}".rstrip("0").rstrip(".")


def parse_metrics(text):
    """{process: {"start":, metric:}} from GET /metrics. Processes are "controller" and "node <name>"."""
    out = {}
    for line in text.splitlines():
        m = re.match(r'outpost_(controller|node_agent)_(\w+?)(?:\{node="((?:[^"\\]|\\.)*)"\})? (\S+)$', line)
        if not m:
            continue
        who = "controller" if m[1] == "controller" else "node " + m[3]
        name = "start" if m[2] == "start_time_seconds" else m[2]
        if name == "start" or name in SERIES:
            out.setdefault(who, {})[name] = float(m[4])
    return out


def parse_trouble(text):
    """Counts of things that should not happen by themselves, from GET /metrics: crashed model servers, programs killed
    for lack of memory, connections lost for no planned reason. They start at 0 with the controller."""
    out = {}
    for line in text.splitlines():
        m = re.match(r'outpost_node_(out_of_memory|model_server_crashes|disconnects)_total\{node="((?:[^"\\]|\\.)*)"(?:,reason="(\w+)")?\} (\S+)$', line)
        if m and m[3] not in ("planned", "sleep"):
            out[f"node {m[2]}: {m[1].replace('_', ' ')}" + (f" ({m[3]})" if m[3] else "")] = float(m[4])
    return out


def restarted(before, after, expected):
    """Processes with another start time than before that nobody here restarted."""
    return [who for who, m in after.items() if who not in expected and before.get(who, {}).get("start") and m.get("start")
            and abs(m["start"] - before[who]["start"]) > 2]


def version_key(v):
    """1.5.11-dev.305 < 1.5.11-dev.306 < 1.5.11, compared as numbers."""
    base, _, pre = (v or "0").lstrip("v").partition("-")
    return [int(x) for x in re.findall(r"\d+", base)], [int(x) for x in re.findall(r"\d+", pre)] or [1 << 60]


def others_waiting(jobs, own_run):
    """Why this slice should give way: another job waits for this runner. A waiting soak slice counts too (it takes over),
    so slices that piled up behind a long job do not each run in full. Jobs for another runner (the Windows or Mac one,
    perhaps asleep) do not count."""
    for j in jobs:
        if str(j.get("run_id")) != str(own_run) and (j.get("status") or "") in ("waiting", "queued", "pending") and "lab-runner" in (j.get("labels") or []):
            return f"job {j.get('name') or j.get('id')} of run {j.get('run_id')} is waiting for the runner"
    return ""


def next_break(asked, st, turn):
    """The break for this slice and the turn after it. A newer release goes first, out of turn: it may fix what the slices
    keep finding, and on a busy runner its turn can be days away."""
    if asked:
        return asked, turn + 1
    if st and (st.get("controller_update_to") or any(n.get("update_to") for n in st.get("nodes") or [])):
        return "update", turn
    return BREAKS[turn % len(BREAKS)], turn + 1


def release_due(slices, version, newer, now):
    """What a run in "releases" mode does: "update" (to `newer`, the release waiting to be installed), "check" (this version
    was never checked, or its checks failed: up to three more times), "soak" (its day is not over, or its newest slice
    failed: up to a second day) or "rest"."""
    tried = next((s for s in reversed(slices) if "tried" in s), {})
    if newer and not (tried.get("tried") == newer and now - tried["at"] < RETRY):
        return "update"
    last = next((s for s in reversed(slices) if "release" in s), None)
    if not last or version_key(version) > version_key(last["release"]):
        return "check"
    checks = [s for s in slices if s.get("release") == last["release"]]
    if last.get("failures") and len(checks) < 4 and now - last["at"] >= RETRY:
        return "check"
    since, start = now - checks[0]["at"], checks[0]["at"]
    slice_ = next((s for s in reversed(slices) if "counts" in s and s["at"] >= start), {})
    return "soak" if since < SOAK_DAY or slice_.get("failures") and since < 2 * SOAK_DAY else "rest"


def upgrade_hours(at):
    """Ubuntu installs its daily package upgrades between 06:00 and 07:00 UTC plus the time they take, and needrestart then
    restarts every service whose libraries changed, the node included (lab2, 2026-12-23: 4 clean restarts in 3 minutes)."""
    return 6 <= time.gmtime(at).tm_hour < 8


def bad_log_lines(text):
    """Lines that mean a crash or a frozen lock, not ordinary errors (breaking things makes plenty of those)."""
    pat = re.compile(r"panic[:( ]|fatal error:|http: panic serving|watchdog: |DATA RACE|SIGSEGV|too many open files|out of memory", re.I)
    return [l.strip()[:300] for l in text.splitlines() if pat.search(l)]


# What must not reach the job log from a task's own texts: addresses, logins and tokens.
PRIVATE = [(re.compile(p, f), to) for p, f, to in (
    (r"\b[a-z][a-z0-9+.-]*://[^\s\"'<>)\]]+", re.I, "[url]"),
    (r"[\w.+-]+@[\w-]+(?:\.[\w-]+)*", 0, "[login]"),
    (r"(/home/|/Users/|[A-Za-z]:\\+Users\\+)[^/\\\s:\"']+", 0, r"\1[user]"),
    (r"(?<![\w.])(?:\d{1,3}\.){3}\d{1,3}(?::\d+)?(?!\.?\w)", 0, "[address]"),
    (r"(?<![\w:])(?=[0-9a-f:]*::|(?:[0-9a-f]{0,4}:){4}|[0-9:]*[a-f])(?:[0-9a-f]{0,4}:){2,7}[0-9a-f]{0,4}(?:%\w+)?(?![\w:])", re.I, "[address]"),
    (r"\b(lookup|host) [^\s:]+", 0, r"\1 [host]"),
    (r"\b[\w-]+(?:\.[\w-]+)*\.(?:local|lan|home|internal|arpa|ts\.net)\b(?::\d+)?", re.I, "[host]"),
    (r"\b(bearer|token|password|passwd|secret|key)([=:]\s*|\s+(?=\S*\d))\S+", re.I, r"\1\2[secret]"),
    (r"\b(?=[\w-]*\d)(?=[\w-]*[A-Za-z])[\w-]{24,}", 0, "[secret]"),
)]


def scrub(text, secrets=(), limit=300):
    """One line of at most `limit` characters (the end of a longer one) without addresses, logins or tokens."""
    text = " ".join(str(text or "").split())
    for x in secrets:
        if x:
            text = text.replace(x, "[secret]")
    for pat, to in PRIVATE:
        text = pat.sub(to, text)
    return text if len(text) <= limit else "..." + text[-limit:]


def task_report(t):
    """Lines that say why a task ended as it did: its error, its parts, its tests and its last steps."""
    out = [f"status {t.get('status')}, error: {t.get('error') or '(none given)'}"]
    for x in (t.get("subtasks") or [])[:12]:
        line = f"part {x.get('id')} {x.get('status')}, {x.get('attempts') or 0} attempts"
        if x.get("node_name"):
            line += f", on {x['node_name']}"
        for k, label in (("error", "error"), ("review_note", "review")):
            if x.get(k):
                line += f", {label}: {x[k]}"
        out.append(line)
    for k in ("test", "build"):
        if t.get(k + "_status"):
            out.append(f"{k} {t[k + '_status']}: {t.get(k + '_output') or ''}")
    out += [f"step {e.get('level')}: {e.get('text')}" for e in (t.get("events") or [])[-15:]]
    return out


def load_state(path):
    out = []
    try:
        with open(path) as f:
            for line in f:
                try:
                    out.append(json.loads(line))
                except ValueError:
                    pass  # a line cut off when the runner was stopped
    except FileNotFoundError:
        pass
    return out


def summary(slices):
    runs = [s for s in slices if "counts" in s]
    if not runs:
        return ["soak so far: no slice finished yet"]
    total = {}
    for s in runs:
        for k, v in s["counts"].items():
            total[k] = total.get(k, 0) + v
    lines = [f"soak so far: {len(runs)} slices since {stamp(runs[0]['at'])}, "
             f"{sum(1 for s in runs if s.get('failures'))} with a failed check, "
             f"{sum(1 for s in slices if s.get('skipped'))} skipped for other jobs; "
             + ", ".join(f"{k} {v}" for k, v in sorted(total.items()))]
    last = runs[-1].get("idle") or {}
    for who, m in sorted(last.items()):
        life = [s for s in runs if ((s.get("idle") or {}).get(who) or {}).get("start") == m.get("start")]
        first = life[0]["idle"][who]
        up = (runs[-1]["at"] - m.get("start", runs[-1]["at"])) / 3600
        lines.append(f"  {who}, up {up:.1f} h: " + ", ".join(
            f"{k} {show(k, first[k])} -> {show(k, m[k])}" for k in SERIES if m.get(k) and first.get(k)))
    return lines


def stamp(t):
    return time.strftime("%Y-%m-%d %H:%M UTC", time.gmtime(t))


# ---------- the slice ----------

class Soak:
    def __init__(self, lab):
        self.lab = lab
        self.end = 0
        self.counts, self.lock = {}, threading.Lock()
        self.failures = []
        self.broken = []        # [start, end or None] of each break, on time.time()
        self.stop_early = ""
        self.expected = set()   # processes this slice restarts itself
        self.session = None
        self.trouble = {}
        self.quiet = False      # no new work while an update waits for the node to be idle
        self.pending = ""       # file: see remember()

    # ---- small helpers ----

    def count(self, what):
        with self.lock:
            self.counts[what] = self.counts.get(what, 0) + 1

    def fail(self, text):
        with self.lock:
            self.failures.append(text)
        self.lab.say("FAIL", text)

    def call(self, method, path, body=None, timeout=30):
        return self.lab.call(method, path, body, timeout=timeout)

    def state(self):
        code, st = self.call("GET", "/api/state")
        return st if code == 200 and isinstance(st, dict) else None

    def was_broken(self, since):
        """True when a break overlapped the time from since to now (with a minute for things to come back)."""
        return any(a <= time.time() and (b is None or b + 60 >= since) for a, b in self.broken)

    def left(self):
        return 0 if self.stop_early else self.end - time.time()

    def until(self, fn, secs, step=2):
        stop = time.time() + secs
        while time.time() < stop:
            v = fn()
            if v:
                return v
            time.sleep(step)
        return None

    # ---- what the load does ----

    def answer(self, cid, before, since, what, limit=ANSWER_LIMIT):
        """Waits for the answer after message `before`. Returns it, or None when it failed (already reported)."""
        def done():
            code, ch = self.call("GET", f"/api/chats/{cid}")
            ms = (ch or {}).get("messages") or [] if code == 200 else []
            return code == 200 and not ch.get("busy") and len(ms) > before + 1 and ms[-1].get("role") == "assistant" and ms[-1]
        a = self.until(done, limit)
        if not a:
            self.fail(f"{what}: chat {cid} had no answer after {limit} s (stuck)")
            self.call("POST", f"/api/chats/{cid}/stop", {})
            return None
        err, text = a.get("error") or "", (a.get("text") or "").strip()
        if err:
            if text:
                self.fail(f"{what}: a failed answer kept {len(text)} characters as if they were good: {err[:160]}")
            elif self.was_broken(since):
                self.count("answers cut by a break")
            else:
                self.fail(f"{what}: the answer failed with nothing broken: {err[:200]}")
            return None
        if not text:
            self.count("blank answers")
        self.count("answers")
        return a

    def new_chat(self, text, what):
        since = time.time()
        code, res = self.call("POST", "/api/chats", {"text": text, "node": "auto"}, timeout=60)
        if code != 200 or not isinstance(res, dict) or not res.get("id"):
            if not self.was_broken(since):
                self.fail(f"{what}: starting a chat returned {code}: {str(res)[:160]}")
            return None
        self.call("POST", f"/api/chats/{res['id']}/meta", {"title": f"{NAME} {what}"})
        return res["id"]

    def drop_chat(self, cid):
        since = time.time()
        # A controller that is restarting answers nothing; the chat must still go once it is back.
        gone = self.until(lambda: self.call("DELETE", f"/api/chats/{cid}")[0] in (200, 404), 180)
        if not gone and not self.was_broken(since):
            self.fail(f"chat {cid} could not be deleted")

    def do_chat(self, rnd):
        since = time.time()
        cid = self.new_chat(rnd.choice(PROMPTS), "chat")
        if not cid:
            return
        try:
            n = 0
            a = self.answer(cid, n, since, "chat")
            for _ in range(rnd.randint(0, 2)):
                if not a or self.left() <= 0:
                    return
                n = len((self.call("GET", f"/api/chats/{cid}")[1] or {}).get("messages") or [])
                since = time.time()
                code, res = self.call("POST", f"/api/chats/{cid}/messages", {"text": "Say that in other words."}, timeout=60)
                if code != 200:
                    if not self.was_broken(since):
                        self.fail(f"follow-up: sending returned {code}: {str(res)[:160]}")
                    return
                a = self.answer(cid, n, since, "follow-up")
            if a and rnd.random() < 0.4:
                self.redo(cid, a, rnd)
        finally:
            self.drop_chat(cid)

    def redo(self, cid, a, rnd):
        ms = (self.call("GET", f"/api/chats/{cid}")[1] or {}).get("messages") or []
        if len(ms) < 2:
            return
        since = time.time()
        if rnd.random() < 0.5:
            what, path, body, n = "regenerate", "regenerate", {"msg_id": a["id"]}, len(ms) - 2
        else:
            what, path, n = "edit", "edit", len(ms) - 2
            body = {"msg_id": ms[-2]["id"], "text": rnd.choice(PROMPTS)}
        code, res = self.call("POST", f"/api/chats/{cid}/{path}", body, timeout=60)
        if code == 200:
            self.answer(cid, n, since, what)
        elif not self.was_broken(since):
            self.fail(f"{what} returned {code}: {str(res)[:160]}")

    def do_stop(self, rnd):
        since = time.time()
        cid = self.new_chat(LONG, "stop")
        if not cid:
            return
        try:
            time.sleep(rnd.uniform(0.5, 6))
            if rnd.random() < 0.4:
                self.count("chats deleted while answering")
                return
            self.call("POST", f"/api/chats/{cid}/stop", {})
            idle = self.until(lambda: (lambda c, ch: c == 200 and not ch.get("busy"))(*self.call("GET", f"/api/chats/{cid}")), 60, 1)
            if idle:
                self.count("stops")
            elif not self.was_broken(since):
                self.fail(f"stop: chat {cid} was still answering 60 s after Stop")
        finally:
            self.drop_chat(cid)

    def do_stream(self, rnd):
        """An API program streaming an answer; about half hang up in the middle."""
        since, drop = time.time(), rnd.random() < 0.5
        body = {"model": "auto", "stream": True, "max_tokens": 200, "messages": [{"role": "user", "content": LONG if drop else rnd.choice(PROMPTS)}]}
        req = urllib.request.Request(self.lab.BASE + "/v1/chat/completions", json.dumps(body).encode(),
                                     {"Authorization": "Bearer " + self.lab.TOKEN, "Content-Type": "application/json"})
        try:
            with urllib.request.urlopen(req, timeout=ANSWER_LIMIT, context=self.lab.CTX) as r:
                last, n = b"", 0
                for line in r:
                    if line.strip():
                        last, n = line.strip(), n + 1
                    if drop and n >= 5:
                        self.count("streams dropped half way")
                        return
            if last == b"data: [DONE]":
                self.count("streams")
            elif not self.was_broken(since):
                self.fail(f"API stream ended without [DONE] after {n} lines: {last[:160]!r}")
        except (urllib.error.URLError, OSError, ValueError) as e:
            if not self.was_broken(since):
                detail = e.read()[:160] if isinstance(e, urllib.error.HTTPError) else ""
                self.fail(f"API stream failed: {e} {detail}")

    def do_pages(self, rnd):
        """Someone looking around: the pages' reads, and a live page opened and left again."""
        since = time.time()
        for p in ("/api/state", "/api/chats?project=all", "/api/projects", "/api/tasks", "/api/models", "/api/storage", "/api/node-history"):
            code, res = self.call("GET", p)
            if code != 200 and not self.was_broken(since):
                self.fail(f"GET {p} returned {code}: {str(res)[:160]}")
        if self.session:
            try:
                with self.session.open(urllib.request.Request(self.lab.BASE + "/api/state/events"), timeout=20) as r:
                    r.read(200)
            except (urllib.error.URLError, OSError, ValueError) as e:
                if not self.was_broken(since):
                    self.fail(f"the live state page failed: {e}")
        self.count("page rounds")
        time.sleep(rnd.uniform(1, 4))

    def do_project(self, rnd):
        since = time.time()
        code, p = self.call("POST", "/api/projects", {"name": f"{NAME} project"})
        if code != 200 or not isinstance(p, dict) or not p.get("id"):
            if not self.was_broken(since):
                self.fail(f"making a project returned {code}: {str(p)[:160]}")
            return
        text = "\n".join(str(rnd.random()) for _ in range(500))
        c1, res = self.call("POST", f"/api/projects/{p['id']}/file", {"path": "notes/a.txt", "content": text})
        c2, got = self.read_text(f"/api/projects/{p['id']}/file?path=notes/a.txt")
        if c1 == 200 and c2 == 200:
            if got != text:
                self.fail("a project file came back different from what was saved")
            self.count("projects")
        elif not self.was_broken(since):
            self.fail(f"project file: save returned {c1}, read {c2}: {str(res)[:120]}")
        if not self.until(lambda: self.call("DELETE", f"/api/projects/{p['id']}")[0] in (200, 404), 180):
            self.fail("a project could not be deleted")

    def do_command(self, rnd):
        since = time.time()
        n = next((n for n in (self.state() or {}).get("nodes") or [] if n.get("online") and n.get("exec_enabled")), None)
        if not n:
            return self.do_pages(rnd)
        code, res = self.call("POST", f"/api/nodes/{n['id']}/jobs", {"command": "echo soak && sleep 1", "timeout_s": 60})
        if code == 409:  # at its job limit
            return time.sleep(2)
        jid = (res or {}).get("job_id") or (res or {}).get("id")
        if code != 200 or not jid:
            if not self.was_broken(since):
                self.fail(f"starting a command returned {code}: {str(res)[:160]}")
            return
        j = self.until(lambda: (lambda c, j: c != 200 or (j.get("status") not in ("running", "dispatched", "queued") and j))(*self.call("GET", f"/api/jobs/{jid}")), 180)
        if j is None:
            self.fail(f"command {jid} was still running after 180 s (its limit is 60 s)")
        elif isinstance(j, dict) and j.get("status") not in ("succeeded", "done", "ok") and not self.was_broken(since):
            self.fail(f"a command that only prints ended as {j.get('status')}: {str(j.get('error') or '')[:160]}")
        else:
            self.count("commands")

    def do_task(self):
        """One task a slice, planned by the node's own model. A tiny model plans badly; what counts is that the task never
        sits in a working state for ever."""
        since = time.time()
        n = next((n for n in (self.state() or {}).get("nodes") or [] if n.get("online")), None)
        if not n:
            return
        code, res = self.call("POST", "/api/tasks", {"prompt": "Write hello.py that prints hello.", "planner": "node:" + n["id"]}, timeout=60)
        if code != 200:
            if not self.was_broken(since):
                self.fail(f"starting a task returned {code}: {str(res)[:160]}")
            return
        tid, approved = res["id"], False
        self.call("POST", f"/api/tasks/{tid}/meta", {"title": f"{NAME} task"})  # so sweep() finds it if this slice dies
        last, moved = ("", ""), time.time()
        try:
            while self.left() > 0:
                code, ts = self.call("GET", "/api/tasks")
                t = next((t for t in ts if t.get("id") == tid), None) if code == 200 and isinstance(ts, list) else None
                if t:
                    status = t.get("status") or ""
                    if (status, t.get("updated")) != last:
                        last, moved = (status, t.get("updated")), time.time()
                    if status == "awaiting_approval" and not approved:
                        self.call("POST", f"/api/tasks/{tid}/approve", {})
                        approved = True
                    elif status in ("done", "failed", "cancelled", "interrupted"):
                        self.count(f"tasks {status}")
                        if status in ("failed", "interrupted"):
                            self.log_task(tid)
                        return
                    elif t.get("needs_you"):
                        self.count("tasks with a question")
                        return
                if time.time() - moved > ANSWER_LIMIT:
                    self.fail(f"a small task did nothing for {ANSWER_LIMIT} s while '{last[0]}' (stuck): {self.task_state(tid)}")
                    self.log_task(tid)
                    return
                time.sleep(4)
            self.count("tasks stopped at the end of a slice")
        finally:
            self.call("POST", f"/api/tasks/{tid}/cancel", {})
            if not self.until(lambda: self.call("DELETE", f"/api/tasks/{tid}")[0] in (200, 404), 180):
                self.fail("a task could not be deleted")

    def log_task(self, tid):
        """Writes to the log why a task ended badly, before it is deleted. Only the log: the state file keeps numbers."""
        code, t = self.call("GET", f"/api/tasks/{tid}")
        if code != 200 or not isinstance(t, dict):
            self.lab.say("info", f"task {tid}: why it ended could not be read, its page returned {code}")
            return
        base = getattr(self.lab, "BASE", "")
        secrets = (getattr(self.lab, "TOKEN", ""), os.environ.get("OUTPOST_LAB_PASSWORD", ""),
                   base, base and urllib.parse.urlparse(base).hostname)
        for line in task_report(t):
            self.lab.say("info", f"task {tid}: {scrub(line, secrets, 600)}")

    def task_state(self, tid):
        """What a stuck task was at, for the log: the task itself is deleted when the slice ends."""
        code, t = self.call("GET", f"/api/tasks/{tid}")
        if code != 200 or not isinstance(t, dict):
            return f"its page returned {code}"
        parts = [f"{x.get('id')} {x.get('status')}" for x in t.get("subtasks") or []]
        busy = [n.get("name") or n["id"] for n in (self.state() or {}).get("nodes") or [] if (n.get("heartbeat") or {}).get("inference_busy")]
        return f"task {tid}, parts: {', '.join(parts) or 'none'}; nodes writing: {', '.join(busy) or 'none'}"

    def worker(self, seed):
        rnd = random.Random(seed)
        acts = [self.do_chat] * 5 + [self.do_stream] * 3 + [self.do_stop] * 2 + [self.do_pages] * 2 + [self.do_project, self.do_command]
        while self.left() > 30:
            if self.quiet:
                time.sleep(1)
                continue
            act = rnd.choice(acts)
            try:
                act(rnd)
            except Exception as e:  # a bug in this script must not end the slice silently
                self.fail(f"{act.__name__}: {type(e).__name__}: {e}")
                time.sleep(5)

    # ---- versions: a slice cut off between a rollback and its update must not leave the cluster on the old one ----

    def remember(self, node, version, st):
        """Notes what to go back to before a rollback: node is an id, or "" for the controller."""
        with open(self.pending, "w") as f:
            json.dump({"node": node, "version": version, "hold": (st.get("github_updates") or {}).get("hold", "")}, f)

    def put_back(self):
        """Finishes a rollback that was cut off, or this slice's own. True when nothing is left to do."""
        try:
            with open(self.pending) as f:
                want = json.load(f)
        except FileNotFoundError:
            return True
        except ValueError:
            want = {}
        node, version, st = want.get("node"), want.get("version"), self.state() or {}
        if version and not self.on_version(node, version, 1, newer=True):
            if not any(version_key(r.get("version")) >= version_key(version) for r in st.get("releases") or []):
                self.fail(f"the cluster should go back to {version} after a rollback, but the controller no longer holds that release")
                os.remove(self.pending)
                return True
            res = [0, None]

            def ask():
                res[0], res[1] = self.call("POST", f"/api/nodes/{node}/update" if node else "/api/controller/update", {}, timeout=60)
                return res[0] == 200
            self.quiet = True  # refused while the node has jobs, as the rollback is
            started = self.until(ask, ANSWER_LIMIT, 3)
            self.quiet = False
            if not started or not self.on_version(node, version, newer=True):
                self.fail(f"{'the node' if node else 'the controller'} did not get back to {version} ({res[0]}: {str(res[1])[:160]})")
                return False
        # A rollback stops automatic installs of the version it left; put that back as it was.
        if self.call("POST", "/api/github-updates/hold", {"version": want.get("hold", "")})[0] != 200:
            return False
        os.remove(self.pending)
        return True

    # ---- breaks ----

    def do_break(self, name):
        st = self.state()
        n = next((n for n in (st or {}).get("nodes") or [] if n.get("online")), None)
        if not n:
            self.fail(f"{name}: no node is online before the break")
            return
        nid, model = n["id"], (n.get("heartbeat") or {}).get("loaded_model") or ""
        who = "node " + (n.get("name") or "")
        self.lab.say("info", f"break: {name}")
        span = [time.time(), None]
        self.broken.append(span)
        try:
            if name == "node-restart":
                self.expected.add(who)
                self.post(f"/api/nodes/{nid}/restart", name)
                time.sleep(10)
            elif name == "unload":
                prefs = n.get("load_prefs") or {}
                if not prefs.get("name"):
                    self.lab.say("skip", "unload: the node has no saved load settings to load the model with again")
                    return
                self.post(f"/api/nodes/{nid}/unload", name)
                time.sleep(5)
                self.load_again(nid, name, prefs)
            elif name == "unload-away":
                prefs = n.get("load_prefs") or {}
                if not prefs.get("name"):
                    self.lab.say("skip", "unload-away: the node has no saved load settings to keep")
                    return
                self.expected.add(who)
                if not self.unload_while_away(nid, model, prefs):
                    return
            elif name == "node-rollback":
                self.expected.add(who)
                if not self.switch_node(nid, n):
                    return
            elif name == "update":
                if not self.update_all(st):
                    self.lab.say("skip", "update: nothing newer than what runs now")
            elif name == "ctl-rollback":
                self.expected.add("controller")
                self.switch_controller(st)
            if not self.ready(nid, model, 600):
                self.fail(f"{name}: the node was not back with {model or 'its model'} within 10 minutes")
            else:
                self.count(f"break {name}")
                self.lab.say("ok", f"{name}: node and model back after {int(time.time() - span[0])} s")
        finally:
            span[1] = time.time()

    def unload_while_away(self, nid, model, prefs):
        """Presses Unload while the node is away for a restart. It must be refused, and the node must keep its model and
        its saved load settings (PR 1219: a refused Unload forgot them). False when the break could not be done."""
        def node():
            return next((n for n in (self.state() or {}).get("nodes") or [] if n["id"] == nid), None)
        if not self.post(f"/api/nodes/{nid}/restart", "unload-away"):
            return False
        if not self.until(lambda: (lambda n: n and not n.get("online"))(node()), 30, 0.2):
            self.lab.say("skip", "unload-away: the node was never seen offline during its restart")
            self.ready(nid, model, 600)
            return False
        code, res = self.call("POST", f"/api/nodes/{nid}/unload", {}, timeout=60)
        if code == 200:  # it had connected again in between: a real Unload, so load it as before
            self.lab.say("skip", "unload-away: the node was back before the Unload reached the controller")
            self.load_again(nid, "unload-away", prefs)
            self.ready(nid, model, 600)
            return False
        if code != 409:
            self.fail(f"unload-away: Unload on the offline node returned {code}: {str(res)[:200]}")
        if not self.ready(nid, model, 600):
            return True  # do_break reports that the model is not back
        now = (node() or {}).get("load_prefs") or {}
        lost = [k for k in LOAD_KEYS if (prefs.get(k) or None) != (now.get(k) or None)]
        if lost:
            self.fail("unload-away: the refused Unload changed the node's saved load settings: "
                      + ", ".join(f"{k} {prefs.get(k)!r} is now {now.get(k)!r}" for k in lost))
        return True

    def load_again(self, nid, what, prefs):
        # a waiting chat may have asked for the model first; ready() checks it afterwards
        self.post(f"/api/nodes/{nid}/load", what, {k: prefs[k] for k in LOAD_KEYS if prefs.get(k)}, fine="already setting up a model")

    def post(self, path, what, body=None, fine=None):
        """Sends a request that must work. fine: words of a refusal (409) that is no fault."""
        code, res = self.call("POST", path, body or {}, timeout=60)
        if code == 409 and fine and fine in str(res):
            return True
        if code != 200:
            self.fail(f"{what}: {path.rsplit('/', 1)[1]} returned {code}: {str(res)[:200]}")
        return code == 200

    def ready(self, nid, model, secs):
        def ok():
            n = next((n for n in (self.state() or {}).get("nodes") or [] if n["id"] == nid), None)
            hb = (n or {}).get("heartbeat") or {}
            return n and n.get("online") and not n.get("restarting") and (not model or hb.get("loaded_model") == model and hb.get("inference_ready"))
        return self.until(ok, secs, 3)

    def on_version(self, nid, want, secs=600, newer=False):
        """Waits for the controller (nid "") or a node to run `want`, or with newer also anything above it."""
        def good(v):
            return v == want or newer and bool(v) and version_key(v) >= version_key(want)

        def ok():
            st = self.state() or {}
            if not nid:
                return good(st.get("version"))
            return any(n["id"] == nid and n.get("online") and good((n.get("hello") or {}).get("agent_version")) for n in st.get("nodes") or [])
        return self.until(ok, secs, 3)

    def update_all(self, st):
        """Updates everything to the newest release, as the Updates bar does. False when there is nothing newer."""
        self.call("POST", "/api/github-updates/check", {}, timeout=120)
        st = self.until(lambda: (lambda s: s if s and (s.get("controller_update_to") or any(n.get("update_to") for n in s.get("nodes") or [])) else None)(self.state()), 180, 5)
        if not st:
            return False
        want = max([r.get("version") for r in st.get("releases") or [] if r.get("platform") == st.get("platform")] or [st["version"]], key=version_key)
        self.lab.say("info", f"update: everything from {st['version']} to {want}")
        self.expected.update(["controller"] + ["node " + (n.get("name") or "") for n in st["nodes"]])
        res = [0, None]

        def ask():  # refused while the node has jobs
            res[0], res[1] = self.call("POST", "/api/update-everything", {}, timeout=60)
            return res[0] == 200
        self.quiet = True
        started = self.until(ask, ANSWER_LIMIT, 3)
        self.quiet = False
        if not started:
            self.fail(f"update: refused for {ANSWER_LIMIT} s with no new work coming in ({res[0]}: {str(res[1])[:200]})")
        else:
            for nid in [n["id"] for n in st["nodes"] if n.get("online")] + [""]:
                if not self.on_version(nid, want, 900, newer=True):
                    self.fail(f"update: {'a node' if nid else 'the controller'} was not on {want} after 15 minutes")
                    return True
            self.count("updates of everything")
        return True

    def switch_node(self, nid, n):
        """Rolls the node back and updates it again. False when it never left its version."""
        now, back = (n.get("hello") or {}).get("agent_version"), (n.get("hello") or {}).get("rollback_to")
        if not back:
            self.lab.say("skip", "node-rollback: no older version is kept on the node")
            return False
        self.remember(nid, now, self.state() or {})
        res = [0, None]

        def ask():  # refused (409) while the node has jobs, answers included
            res[0], res[1] = self.call("POST", f"/api/nodes/{nid}/rollback", {}, timeout=60)
            return res[0] == 200
        self.quiet = True
        started = self.until(ask, ANSWER_LIMIT, 3)
        self.quiet = False
        if not started:
            self.fail(f"node rollback to {back} was refused for {ANSWER_LIMIT} s with no new work coming in ({res[0]}: {str(res[1])[:160]})")
            self.put_back()
            return False
        if not self.on_version(nid, back):
            self.fail(f"the node was not on {back} 10 minutes after its rollback")
        else:
            self.count("node rollbacks")
        if self.put_back():
            self.count("node updates")
        return True

    def switch_controller(self, st):
        now, back = st.get("version"), st.get("controller_rollback_to")
        if not back:
            self.lab.say("skip", "ctl-rollback: no older version is kept on the controller")
            return
        if st.get("transfers"):
            self.lab.say("skip", "ctl-rollback: files are moving; a restart would cut them off")
            return
        self.remember("", now, st)
        if not self.post("/api/controller/rollback", "ctl-rollback"):
            return
        if not self.on_version("", back):
            self.fail(f"the controller was not on {back} 10 minutes after its rollback")
        else:
            self.count("controller rollbacks")
            time.sleep(20)  # let the nodes reconnect to the old version for a moment, with chats running
        if self.put_back():
            self.count("controller updates")

    # ---- readings and checks ----

    def read_text(self, path):
        req = urllib.request.Request(self.lab.BASE + path, headers={"Authorization": "Bearer " + self.lab.TOKEN})
        try:
            with urllib.request.urlopen(req, timeout=30, context=self.lab.CTX) as r:
                return r.status, r.read().decode(errors="replace")
        except urllib.error.HTTPError as e:
            return e.code, ""
        except (urllib.error.URLError, OSError, ValueError):
            return 0, ""

    def read_idle(self):
        """The lowest of several readings over a minute: garbage and a passing request are not a leak. The counts of
        parse_trouble are left in self.trouble."""
        best = {}
        for i in range(5):
            if i:
                time.sleep(min(12, number("OUTPOST_SOAK_SETTLE", 75) / 6))
            code, text = self.read_text("/metrics")
            got = parse_metrics(text) if code == 200 else {}
            if code == 200:
                self.trouble = parse_trouble(text)
            for who, m in got.items():
                b = best.setdefault(who, dict(m))
                for k, v in m.items():
                    b[k] = min(b.get(k, v), v)
        return best

    def size(self):
        """Counts and disk use, for the record."""
        out = {}
        for key, path in (("chats", "/api/chats?project=all"), ("tasks", "/api/tasks")):
            code, res = self.call("GET", path)
            if code == 200 and isinstance(res, list):
                out[key] = len(res)
        code, s = self.call("GET", "/api/storage?refresh=1", timeout=60)
        if code == 200:
            out["disk"] = {k: v for k, v in (s.get("parts") or {}).items()}
        return out

    def check_canaries(self, kept):
        """The chats kept since the first slice must be there, unchanged. Returns the ones to keep from now on."""
        ok, lost = {}, []
        for cid, want in kept.items():
            code, ch = self.call("GET", f"/api/chats/{cid}")
            if code != 200:
                time.sleep(10)
                code, ch = self.call("GET", f"/api/chats/{cid}")
            if code == 404:
                lost.append(cid)
            elif code != 200:
                self.fail(f"kept chat {cid} could not be read ({code}); looking again in the next slice")
                ok[cid] = want
            elif chat_text(ch) != want:
                self.fail(f"kept chat {cid} changed: it had {len(want)} characters, now {len(chat_text(ch))}")
            else:
                ok[cid] = want
        if lost:
            self.fail(f"{len(lost)} of {len(kept)} kept chats are gone (expected once if the cluster was rolled back to a snapshot): {', '.join(lost)}")
        while len(ok) < CANARIES:
            since = time.time()
            cid = self.new_chat(PROMPTS[len(ok) % len(PROMPTS)], "kept chat, do not delete")
            if not cid or not self.answer(cid, 0, since, "kept chat"):
                if cid:
                    self.drop_chat(cid)
                break
            ok[cid] = chat_text(self.call("GET", f"/api/chats/{cid}")[1])
        return ok

    def sweep(self, keep):
        """Deletes what an interrupted slice left behind."""
        n = 0
        for path, title in (("/api/chats", "title"), ("/api/projects", "name"), ("/api/tasks", "title")):
            code, res = self.call("GET", path + ("?project=all" if path == "/api/chats" else ""))
            for it in res if code == 200 and isinstance(res, list) else []:
                if (it.get(title) or "").startswith(NAME) and it.get("id") not in keep:
                    if path == "/api/tasks":
                        if it.get("status") in ("failed", "interrupted"):
                            self.log_task(it["id"])
                        self.call("POST", f"{path}/{it['id']}/cancel", {})
                    self.call("DELETE", f"{path}/{it['id']}")
                    n += 1
        if n:
            self.lab.say("info", f"removed {n} items an earlier slice left behind")

    def check_settled(self, nodes_before, seen):
        """Nothing may still be at work once the load has ended."""
        def busy():
            st = self.state()
            if not st:
                return ["the controller does not answer"]
            out = [f"job {j.get('id')} is {j.get('status')}" for j in st.get("jobs") or [] if j.get("status") in ("running", "dispatched", "queued")]
            for n in st.get("nodes") or []:
                hb = n.get("heartbeat") or {}
                if n.get("online") and hb.get("inference_busy"):
                    out.append(f"{n.get('name')} says {hb['inference_busy']} answers are still running")
            code, chats = self.call("GET", "/api/chats?project=all")
            out += [f"chat {c['id']} is still answering" for c in chats or [] if isinstance(c, dict) and c.get("busy")] if code == 200 else []
            return out
        if not self.until(lambda: not busy(), 180, 5):
            for b in busy()[:6]:
                self.fail(f"three minutes after the load ended: {b}")
        st = self.state() or {}
        names = [n.get("name") for n in st.get("nodes") or []]
        if len(names) != len(set(names)) or len(names) > nodes_before:
            self.fail(f"the node list grew from {nodes_before} to {len(names)} (a duplicate?)")
        for n in st.get("nodes") or []:
            hb = n.get("heartbeat") or {}
            if not n.get("online"):
                self.fail(f"{n.get('name')} is offline")
            elif hb.get("loaded_model") and not hb.get("inference_ready"):
                self.fail(f"{n.get('name')}: {hb['loaded_model']} is not ready: {hb.get('llama_error') or 'no reason given'}")
        for note in map(str, st.get("recovered") or []):
            if note in seen:  # shown until someone dismisses it
                continue
            seen.setdefault(note)
            self.fail(f"the controller repaired something at its last start: {note[:200]}")

    def sign_in(self):
        pw = os.environ.get("OUTPOST_LAB_PASSWORD", "")
        if not pw:
            return
        self.session = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPSHandler(context=self.lab.CTX),
                                                   urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
        try:
            self.as_admin("/api/login", {"password": pw})
        except (urllib.error.URLError, OSError, ValueError) as e:
            self.fail(f"signing in failed: {e}")
            self.session = None

    def as_admin(self, path, body):
        req = urllib.request.Request(self.lab.BASE + path, json.dumps(body).encode(), {"Content-Type": "application/json"})
        with self.session.open(req, timeout=120) as r:
            return r.read()

    def check_logs(self, seen):
        """Crashes in the logs that no earlier slice reported. `seen` (text, oldest first) is added to."""
        if not self.session:
            return
        try:
            z = zipfile.ZipFile(io.BytesIO(self.as_admin("/api/diagnostics", {"node_logs": True, "tray_logs": False})))
        except (urllib.error.URLError, OSError, ValueError, zipfile.BadZipFile) as e:
            # A rollback to a version that kept sign-ins another way signs this session out; the next slice reads the logs.
            self.lab.say("warn", f"the logs could not be read: {e}")
            return
        for f in z.namelist():
            if os.path.basename(f).startswith("freeze-") and f not in seen:
                seen.setdefault(f)
                self.fail(f"the controller froze and restarted itself: {f}")
            elif f.endswith(".log"):
                for line in bad_log_lines(z.read(f).decode(errors="replace")):
                    if line not in seen:
                        seen.setdefault(line)
                        self.fail(f"{f}: {line}")

    # ---- giving way ----

    def waiting(self):
        base, tok, own = (os.environ.get("OUTPOST_SOAK_ACTIONS_" + k, "") for k in ("URL", "TOKEN", "RUN"))
        if not base or not tok:
            return ""
        req = urllib.request.Request(f"{base}/actions/jobs?status=queued&limit=50", headers={"Authorization": "token " + tok})
        try:
            with urllib.request.urlopen(req, timeout=15) as r:
                return others_waiting((json.load(r) or {}).get("jobs") or [], own)
        except (urllib.error.URLError, OSError, ValueError) as e:
            if not getattr(self, "told", False):
                self.told = True
                self.lab.say("warn", f"cannot see whether other jobs wait for this runner ({e}); running the slice as planned")
            return ""

    def watch_queue(self):
        while self.left() > 0:
            why = self.waiting()
            if why:
                self.stop_early = why
                self.lab.say("info", f"giving way: {why}")
                return
            time.sleep(30)


def chat_text(ch):
    return "\n".join(f"{m.get('role')}: {m.get('text')}" for m in (ch or {}).get("messages") or [])


def number(name, default):
    try:
        return float(os.environ.get(name, "") or default)
    except ValueError:
        return float(default)


def rough_now(t):
    mode = os.environ.get("OUTPOST_SOAK_MODE", "") or "auto"
    if mode in ("steady", "rough"):
        return mode == "rough"
    return time.gmtime(t).tm_hour < 6


def ran(what):
    """Tells testing/lab_issue.py what this run tested: a run that did nothing must not close an issue."""
    if os.environ.get("OUTPOST_LAB_RAN"):
        with open(os.environ["OUTPOST_LAB_RAN"], "w") as f:
            f.write(what)


def follow_release(s, path, old, st):
    """The first half of a run in "releases" mode. None when a slice should follow, else the exit code."""
    code, res = s.call("POST", "/api/github-updates/check", {}, timeout=900)  # it downloads the programs too
    if code != 200:
        s.fail(f"the controller could not look for a new release ({code}: {str((res or {}).get('error', res))[:200]})")
        return finish(path, s, {"at": time.time()}, old)
    st = s.until(lambda: (lambda x: x if x and waiting_release(x) else None)(s.state()), 60, 5) or s.state() or st
    newer = waiting_release(st)
    due = release_due(old, st.get("version"), newer, time.time())
    if due == "soak":
        return None
    if due == "rest":
        s.lab.say("info", f"{st.get('version')} has been checked and soaked; nothing to do until the next release")
        return 0
    ran("look release")
    if due == "update":
        s.update_all(st)
        for n in st.get("nodes") or []:
            model = (n.get("heartbeat") or {}).get("loaded_model") or ""
            if n.get("online") and not s.failures and not s.ready(n["id"], model, 600):
                s.fail(f"update: a node was not back with {model or 'its model'} within 10 minutes")
        if s.failures:
            return finish(path, s, {"at": time.time(), "tried": newer}, old)
    version = (s.state() or {}).get("version") or newer
    s.lab.say("info", f"checking {version}")
    # The schedule started this run, and lab_smoke.py refuses tier write on a schedule. That rule protects the main cluster;
    # this script runs only against the throwaway one.
    env = {k: v for k, v in os.environ.items() if k != "GITHUB_EVENT_NAME"}
    env.update(OUTPOST_LAB_STAGES="smoke,inspect,features", OUTPOST_LAB_TIERS="read,account,write", OUTPOST_LAB_ROWS="")
    try:
        code = subprocess.run([sys.executable, os.path.join(HERE, "lab_smoke.py")], env=env, timeout=45 * 60).returncode
    except subprocess.TimeoutExpired:
        code = "45 minutes without an end"
    if code != 0:
        s.fail(f"the checks on {version} failed ({code}); the reasons are above")
    return finish(path, s, {"at": time.time(), "release": version}, old)


def waiting_release(st):
    return st.get("controller_update_to") or next((n["update_to"] for n in st.get("nodes") or [] if n.get("online") and n.get("update_to")), "")


def run(path):
    import lab_smoke as lab
    releases = os.environ.get("OUTPOST_SOAK_RELEASES") == "1"
    ran("")
    lab.pin_certificate()
    old = load_state(path)
    last = next((s for s in reversed(old) if "counts" in s), {})
    s = Soak(lab)
    s.pending = path + ".pending"
    os.makedirs(os.path.dirname(path) or ".", exist_ok=True)
    why = s.waiting()
    if why:
        lab.say("info", f"giving way before starting: {why}")
        save(path, old, {"at": time.time(), "skipped": why})
        # A queue that never empties would otherwise stop the soak without anyone noticing.
        idle_h = (time.time() - last["at"]) / 3600 if last else 0
        if idle_h > 24 and not releases:
            lab.say("FAIL", f"no slice has run for {idle_h:.0f} hours: every one gave way")
            return 1
        return 0
    ran("soak")
    t0 = time.time()
    minutes = number("OUTPOST_SOAK_MINUTES", 20)
    st = s.until(s.state, 60, 5)
    if not st:
        s.fail("the controller does not answer")
        return finish(path, s, {"at": t0, "counts": {}, "idle": {}, **{k: last[k] for k in ("kept", "seen", "turn", "version") if k in last}}, old)
    rough = rough_now(t0)
    kept, seen = last.get("kept") or {}, dict.fromkeys(last.get("seen") or [])
    if os.path.exists(s.pending):
        lab.say("info", "the last slice was cut off after a rollback; going back to the newer version first")
        s.expected.update(["controller"] + ["node " + (n.get("name") or "") for n in st.get("nodes") or []])
        s.put_back()
    if releases:
        ran("look")
        code = follow_release(s, path, old, st)
        if code is not None:
            return code
        ran("look soak")
    lab.say("info", f"{'rough' if rough else 'steady'} slice of {minutes:g} min on controller {st.get('version')}, "
                    f"{len(st.get('nodes') or [])} node(s)")
    s.sweep(set(kept))
    idle = s.read_idle()
    trouble = s.trouble
    if not idle:
        lab.say("warn", "this version does not report its own memory and goroutines (GET /metrics), so no leak can be seen")
    version = (s.state() or st).get("version")
    if last.get("version") == version:
        for who in restarted(last.get("after") or {}, idle, s.expected):
            if upgrade_hours(t0):  # a crash still shows in the crash counts and the logs, which are checked every slice
                lab.say("warn", f"{who} restarted between two slices, at the hour of the system's package upgrades")
            else:
                s.fail(f"{who} restarted by itself between two slices")
    s.sign_in()
    kept = s.check_canaries(kept)
    s.end = time.time() + 60 * minutes
    threads = [threading.Thread(target=s.worker, args=(f"{t0}-{i}",), daemon=True) for i in range(int(number("OUTPOST_SOAK_WORKERS", 3)))]
    threads.append(threading.Thread(target=s.do_task, daemon=True))
    threads.append(threading.Thread(target=s.watch_queue, daemon=True))
    for t in threads:
        t.start()
    turn = last.get("turn", 0)
    if rough and s.left() > 60:
        time.sleep(min(90, s.left() / 4))
        if not s.stop_early:
            name, turn = next_break(os.environ.get("OUTPOST_SOAK_BREAK", ""), s.state(), turn)
            s.do_break(name)
    for t in threads:
        t.join(max(1, s.end - time.time()) + ANSWER_LIMIT + 180)
    if any(t.is_alive() for t in threads):
        s.fail("part of the load never came to an end")
    # Giving way must be quick, so then only what can be read at once is checked.
    time.sleep(5 if s.stop_early else number("OUTPOST_SOAK_SETTLE", 75))
    s.check_settled(len(st.get("nodes") or []), seen)
    after = s.read_idle() if not s.stop_early else {}
    if after and not rough:  # a break causes some of these
        for what, n in s.trouble.items():
            if n > trouble.get(what, 0):
                s.fail(f"{what} went up by {n - trouble.get(what, 0):g} with nothing broken on purpose")
    for who in restarted(idle, after, s.expected):
        s.fail(f"{who} restarted by itself during the slice (a crash?)")
    kept = s.check_canaries(kept)
    s.check_logs(seen)
    if s.session:
        try:
            s.as_admin("/api/logout", {})
        except (urllib.error.URLError, OSError, ValueError):
            pass
    now = s.state() or {}
    return finish(path, s, {"at": t0, "minutes": round((time.time() - t0) / 60, 1), "mode": "rough" if rough else "steady", "version": now.get("version") or version,
                            "gave_way": s.stop_early, "counts": s.counts, "idle": idle, "after": after, "size": s.size(), "turn": turn,
                            "kept": kept, "seen": list(seen)[-300:]}, old)


def finish(path, s, rec, old):
    rec["failures"] = s.failures
    save(path, old, rec)
    return report([*old, rec])


def save(path, old, rec):
    """Writes the history with this slice at the end. The kept chats and the reported log lines are needed only from the
    newest full slice, so older lines drop them."""
    full = "counts" in rec
    with open(path + ".new", "w") as f:
        for s in old:
            f.write(json.dumps({k: v for k, v in s.items() if not full or k not in ("kept", "seen")}) + "\n")
        f.write(json.dumps(rec) + "\n")
    os.replace(path + ".new", path)


def report(slices):
    print()
    found = leaks(slices)
    for l in summary(slices):
        print(l)
    failed = [f for s in slices[-1:] for f in s.get("failures") or []] + found
    print()
    if failed:
        print(f"SOAK FAILED, {len(failed)} finding(s):")
        for f in failed:
            print("  - " + f)
        return 1
    print("SOAK OK: this slice passed and nothing keeps rising.")
    return 0


if __name__ == "__main__":
    cluster = os.environ.get("OUTPOST_LAB_CLUSTER", "")
    state_file = os.environ.get("OUTPOST_SOAK_STATE") or os.path.join(os.path.expanduser("~"), ".cache", "outpost-soak", (cluster or "none") + ".jsonl")
    if "--report" in sys.argv[1:]:
        everything = load_state(state_file)
        for one in everything:
            for text in one.get("failures") or []:
                print(f"{stamp(one['at'])}  {text}")
        sys.exit(report(everything))
    if cluster != "lab2":
        print("the soak restarts and rolls back the whole cluster, so it runs only with OUTPOST_LAB_CLUSTER=lab2 (a throwaway cluster)", file=sys.stderr)
        sys.exit(2)
    sys.exit(run(state_file))
