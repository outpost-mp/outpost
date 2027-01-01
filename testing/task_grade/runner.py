"""Runs tasks of the set (tasks/*.task) through a real Outpost and grades what comes out. Used by testing/grade_tasks.py
(by hand) and by the lab suite's tier "tasks" (testing/lab_checks/tasks.py).

A task is sent the way a person would: the request (and the starting files as an attached .zip), the plan approved as it is,
the planner's questions answered with its own recommendation, follow-ups sent when a round is done. Then the result is
downloaded and its hidden checks run on a node that allows commands; the models never see them. A graded task is deleted;
one that could not be graded is kept, because it may have cost money. A controller that stops answering is waited for.
"""
import http.client
import io
import json
import os
import sys
import time
import zipfile

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import tasks as taskset  # noqa: E402

ENDED = ("done", "failed", "cancelled", "interrupted")
MARK = "task-grade: "  # starts every task's title, so that it can be found; the models never see it
GRADED = "task-grade, graded: "  # the title once the task is graded: only such a task is ever deleted
AWAY = (0, 429, 502, 503, 504)  # no answer, or "not now"
LOST_WAIT = 6 * 3600  # seconds: how long to wait for a controller that does not answer (a network drop, a restart)


class Lost(Exception):
    """The cluster went away or refused the task: no score, not a wrong answer."""


def nodes(state):
    out = {}
    for n in state.get("nodes") or []:
        h = n.get("hello") or {}
        out[n["id"]] = {"id": n["id"], "name": n.get("name") or n["id"], "online": bool(n.get("online")), "exec": bool(n.get("exec_enabled")), "os": h.get("os", ""),
                        "tools": [t.get("name") for t in h.get("tools") or []], "build": h.get("agent_version") or "",
                        "model": (n.get("heartbeat") or {}).get("loaded_model") or "", "labels": n.get("labels") or []}
    return out


def label_problem(ns, label):
    """Why no task with this node label could run now, "" when one could."""
    if any(n["online"] and label in n["labels"] for n in ns.values()):
        return ""
    there = sorted({x for n in ns.values() if n["online"] for x in n["labels"]})
    return (f"no online node has the label {label!r}, so every task would wait. --label picks nodes, it does not name the run (use --out for that). "
            f"Labels of online nodes: {', '.join(there) or 'none'}")


def grading_node(ns, needs):
    """A Linux (else macOS) node that allows commands and has the task's tools, or ''."""
    for want in ("linux", "darwin"):
        for n in ns.values():
            if n["online"] and n["exec"] and n["os"] == want and all(t in n["tools"] for t in ["python", *needs]):
                return n["id"]
    return ""


def multipart(payload, zip_bytes):
    b = "task-grade-" + os.urandom(12).hex()
    head = f'--{b}\r\nContent-Disposition: form-data; name="payload"\r\n\r\n{json.dumps(payload)}\r\n--{b}\r\nContent-Disposition: form-data; name="files"; filename="start.zip"\r\nContent-Type: application/zip\r\n\r\n'
    return head.encode() + zip_bytes + f"\r\n--{b}--\r\n".encode(), f"multipart/form-data; boundary={b}"


class Runner:
    """user: where tasks are made (its call and raw); admin: may run commands on nodes. Both have
    call(method, path, body, timeout) -> (code, json) and raw(method, path, data=, ctype=) -> (code, type, bytes)."""

    def __init__(self, user, admin, say, planner="auto", minutes=60, keep="", review=None, label=""):
        self.user, self.admin, self.say, self.planner, self.minutes, self.keep, self.review, self.label = user, admin, say, planner, minutes, keep, review, label
        self.every = 5
        self.gone = False  # a whole LOST_WAIT went by without an answer: the calls after it do not wait again

    def through(self, send, what, failed):
        """send() until the controller answers, for LOST_WAIT at most. Returns (what send returned, seconds waited); failed(error)
        stands in for what send returns when it raises instead."""
        start, said = time.time(), False
        while True:
            try:
                res = send()
            except (OSError, http.client.HTTPException) as e:
                res = failed(e)
            waited = time.time() - start
            away = res[0] in AWAY
            if not away or waited >= LOST_WAIT or self.gone:
                self.gone = away
                return res, waited
            if waited >= 60 and not said:
                said = True
                self.say("warn", f"the controller does not answer ({what}); waiting up to {LOST_WAIT / 3600:.0f} h")
            time.sleep(15)

    def call(self, who, method, path, body=None, timeout=60):
        return self.through(lambda: who.call(method, path, body, timeout), f"{method} {path}", lambda e: (0, str(e)))[0]

    def raw(self, method, path, **kw):
        return self.through(lambda: self.user.raw(method, path, **kw), f"{method} {path}", lambda e: (0, "", str(e).encode()))[0]

    def ok(self, who, method, path, body=None, timeout=60):
        """A call that must work."""
        code, res = self.call(who, method, path, body, timeout)
        if code != 200:
            raise Lost(f"{method} {path} returned {code}: {str(res)[:200]}")
        return res

    def sweep(self):
        """Deletes the graded tasks that are still there. Others, such as those of a killed run, are only named."""
        for t in self.ok(self.user, "GET", "/api/tasks") or []:
            title = t.get("title") or ""
            if title.startswith(GRADED):
                self.drop(t["id"])
            elif title.startswith(MARK):
                self.say("warn", f"task {t['id']} ({title[len(MARK):]}) was never graded: kept, delete it by hand when it is not needed")

    def drop(self, tid):
        """Deletes a graded task."""
        self.user.call("POST", f"/api/tasks/{tid}/cancel", {})
        for _ in range(10):
            code, _ = self.user.call("DELETE", f"/api/tasks/{tid}")
            if code in (200, 404):
                return
            time.sleep(3)
        self.say("warn", f"task {tid} could not be deleted (HTTP {code})")

    def create(self, t):
        req = {"prompt": t.prompt, "planner": self.planner}
        if self.review is not None:
            req["review"] = self.review
        if self.label:
            req["node_label"] = self.label
        try:  # never sent twice: that would make, and pay for, a second task
            if t.seed:
                data, ctype = multipart(req, taskset.zip_files({"start/" + k: v for k, v in t.seed.items()}))  # Outpost takes off one shared top folder: ours, not the project's
                code, _, raw = self.user.raw("POST", "/api/tasks", data=data, ctype=ctype)
                res = json.loads(raw or b"null")
            else:
                code, res = self.user.call("POST", "/api/tasks", req)
        except (OSError, http.client.HTTPException, ValueError) as e:
            code, res = 0, str(e)
        if code == 0:
            raise Lost(f"no answer when the task was sent ({str(res)[:200]}): it may have been made all the same, look in Outpost")
        if code != 200:
            raise Lost(f"the task was refused ({code}): {str(res)[:200]}")
        self.call(self.user, "POST", f"/api/tasks/{res['id']}/meta", {"title": MARK + t.id})
        return res["id"]

    def follow(self, tid, t, rec):
        """Answers what the task asks until it ends; sends the follow-ups. Returns the task as it ended."""
        end, left, answered = time.time() + self.minutes * 60 * (1 + len(t.followups)), list(t.followups), set()
        last = time.time()
        while True:
            now = time.time()
            if now - last > 60:
                end += now - last  # the time without the controller, in whatever call, does not count against the task
            last = now
            if now >= end:
                break
            d = self.ok(self.user, "GET", f"/api/tasks/{tid}")
            st = d.get("status")
            if st == "awaiting_approval":
                rec["fallback_plan"] = bool((d.get("plan") or {}).get("fallback")) or rec["fallback_plan"]
                self.user.call("POST", f"/api/tasks/{tid}/approve", {})
            elif st == "awaiting_answers":
                rec["questions"] += 1
                qs = next((m["questions"] for m in reversed(d.get("messages") or []) if m.get("kind") == "questions"), [])
                self.user.call("POST", f"/api/tasks/{tid}/answers", {"answers": {q["id"]: q.get("recommended") or (q.get("options") or [""])[:1] for q in qs}})
            elif st in ENDED:
                if st == "done" and left:
                    # Not through ok(): a message that arrived though its answer was lost must not start a second round.
                    # The next turn of this loop waits for the controller and looks whether the task has it.
                    if any(m.get("text") == left[0] for m in d.get("messages") or []):
                        left.pop(0)
                        continue
                    code, res = self.user.call("POST", f"/api/tasks/{tid}/messages", {"text": left[0]})
                    if code == 200:
                        left.pop(0)
                    elif code not in AWAY:
                        raise Lost(f"the follow-up was refused ({code}): {str(res)[:200]}")
                    time.sleep(2)
                    continue
                if st == "interrupted" and d.get("auto_resume"):
                    time.sleep(self.every)
                    continue
                return d
            for m in d.get("messages") or []:
                if m.get("pending") and m["id"] not in answered:
                    code, _ = self.call(self.user, "POST", f"/api/tasks/{tid}/agent-answer", {"id": m["id"], "answer": "Use your best judgement and go on."})
                    if code not in AWAY:
                        answered.add(m["id"])
                        rec["questions"] += 1
            time.sleep(self.every)
        self.user.call("POST", f"/api/tasks/{tid}/cancel", {})
        time.sleep(3)
        return {**self.ok(self.user, "GET", f"/api/tasks/{tid}"), "timed_out": True}

    def fresh_nodes(self):
        return nodes(self.ok(self.user, "GET", "/api/state"))

    def grade(self, t, project_zip, state_nodes, check=""):
        """Runs the task's hidden checks, or another check, on a project. Returns its cases: [name, passed, why not]."""
        nid = grading_node(state_nodes, t.needs)
        if not nid:
            raise Lost("no node that allows commands has " + ", ".join(["python", *t.needs]))
        script = taskset.grade_script(project_zip, check or t.check)
        for _ in range(3):  # a controller that restarted has forgotten the job: the checks cost nothing, so they start again
            for _ in range(20):  # the node may be at its job limit for a moment
                code, res = self.call(self.admin, "POST", f"/api/nodes/{nid}/jobs", {"command": "python3 grade.py", "input_name": "grade.py",
                                      "input_text": script, "timeout_s": 900})
                if code != 409:
                    break
                time.sleep(15)
            if code != 200:
                raise Lost(f"the checks could not start: {code} {str(res)[:200]}")
            job, last = res["job_id"], time.time()
            end = last + 1000
            while True:
                code, j = self.call(self.admin, "GET", f"/api/jobs/{job}")
                if code != 200 or j.get("status") not in ("dispatched", "running"):
                    break
                now = time.time()
                if now - last > 60:
                    end += now - last
                last = now
                if now >= end:
                    break
                time.sleep(2)
            if code != 404:
                break
        if code != 200:
            raise Lost(f"the checks could not be read: {code} {str(j)[:200]}")
        out = "".join(c.get("data", "") for c in j.get("chunks") or []) or (j.get("exec_output") or {}).get("stdout_tail", "")
        line = [l for l in out.splitlines() if l.startswith("GRADE ")]
        if not line:
            raise Lost(f"the checks gave no result ({j.get('status')}): {out[-300:]}")
        g = json.loads(line[-1][6:])
        if g.get("error"):
            raise Lost(g["error"])
        return g["cases"]

    def run(self, t):
        """Runs and grades one task. Returns its record."""
        try:
            state = self.ok(self.user, "GET", "/api/state")
        except Lost as e:
            return {"task": t.id, "kind": t.kind, "lang": t.lang, "level": t.level, "class": "not scored", "why": str(e)[:300]}
        ns = nodes(state)
        rec = {"task": t.id, "kind": t.kind, "lang": t.lang, "level": t.level, "at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "controller": state.get("version"),
               "questions": 0, "fallback_plan": False}
        if not grading_node(ns, t.needs):
            return {**rec, "class": "not scored", "no_tool": True, "why": "no node that allows commands has " + ", ".join(["python", *t.needs])}
        t0, tid, graded = time.time(), "", False
        try:
            tid = self.create(t)
            d = self.follow(tid, t, rec)
            rec["minutes"] = round((time.time() - t0) / 60, 1)
            rec.update(facts(d, ns))
            code, _, z = self.raw("GET", f"/api/tasks/{tid}/download")
            if code in AWAY:
                raise Lost(f"the result could not be downloaded ({code})")
            if code != 200:
                z = self.files(tid, d)
            if self.keep:
                os.makedirs(self.keep, exist_ok=True)
                with open(os.path.join(self.keep, t.id + ".json"), "w") as f:
                    json.dump(d, f, indent=1)
                with open(os.path.join(self.keep, t.id + ".zip"), "wb") as f:
                    f.write(z)
            cases = self.grade(t, z, ns)
            rec["passed"], rec["cases"] = sum(1 for c in cases if c[1]), len(cases)
            rec["failed"] = [[c[0], c[2]] for c in cases if not c[1]]
            rec["class"] = verdict(rec)
            graded = True
            if rec["class"] != "right":
                rec["left"] = leftovers(d, z, t.seed)
        except Lost as e:
            rec.update({"class": "not scored", "why": str(e)[:300]})
        finally:
            if graded:
                try:  # tried once, so that the score is not held back; a task that keeps its old title is kept
                    self.user.call("POST", f"/api/tasks/{tid}/meta", {"title": GRADED + t.id})
                    self.drop(tid)
                except (OSError, http.client.HTTPException) as e:
                    self.say("warn", f"task {tid} could not be deleted: {e}")
            elif tid:
                rec["kept"] = tid
                self.say("warn", f"{t.id} was not graded: its task {tid} is kept")
        return rec

    def files(self, tid, d):
        """What a task that did not finish left behind (there is no .zip of it)."""
        from urllib.parse import quote
        out = {}
        for f in d.get("files") or []:
            code, _, b = self.raw("GET", f"/api/tasks/{tid}/file?path={quote(f['path'])}")
            if code in AWAY:
                raise Lost(f"{f['path']} could not be downloaded ({code})")
            if code == 200:
                out[f["path"]] = b
        b = io.BytesIO()
        with zipfile.ZipFile(b, "w") as z:
            for k, v in out.items():
                z.writestr(k, v)
        return b.getvalue()


def leftovers(d, z, seed, most=20000):
    """What a wrong task was planned as and wrote, so the cause can be found after the task is deleted: at most `most` characters."""
    out = {"plan": [[s["id"], s.get("files"), s.get("depends_on"), s.get("instructions", "")[:1500]] for s in (d.get("plan") or {}).get("subtasks") or []],
           "test_output": (d.get("test_output") or "")[-1500:], "files": {}}
    with zipfile.ZipFile(io.BytesIO(z)) as arc:
        for i in arc.infolist():
            text = arc.read(i).decode("utf-8", "replace") if i.file_size < most else ""
            if text and text not in seed.values() and "\x00" not in text:
                out["files"][i.filename] = text[:most]
                most = max(0, most - len(text))
    return out


def facts(d, ns):
    """What the task itself says about how it went."""
    ev = [e.get("text", "") for e in d.get("events") or []]
    count = lambda *w: sum(1 for e in ev if any(x in e for x in w))
    subs = d.get("subtasks") or []
    planner = (d.get("planner") or "").removeprefix("node:")
    plan = next((m["time"] for m in d.get("messages") or [] if m.get("kind") == "plan"), "")
    return {"status": "timed out" if d.get("timed_out") else d.get("status"), "tests": d.get("test_status") or "", "fix_rounds": d.get("fix_rounds") or 0, "tries": d.get("tries") or [], "best_try": d.get("try_best") or 0,
            "planner": (ns.get(planner) or {}).get("model", planner), "models": sorted({s["model"] for s in subs if s.get("model")}),
            "nodes": sorted({f"{n['name']} {n['build']}".strip() for n in ns.values() if n["id"] == planner or any(s.get("node") == n["id"] for s in subs)}),
            "subtasks": len(subs), "attempts": sum(s.get("attempts") or 0 for s in subs), "by_planner": sum(1 for s in subs if s.get("by_planner")),
            "review_fixes": sum(1 for s in subs if s.get("review_fixed")), "plan_retries": count("Asking the planner again"), "plan_seconds": seconds(d.get("created"), plan),
            "test_command": (d.get("plan") or {}).get("test_command") or "", "error": (d.get("error") or "")[:300],
            "warnings": [e.get("text", "")[:200] for e in d.get("events") or [] if e.get("level") in ("warn", "error")][-12:]}


def seconds(a, b):
    from datetime import datetime
    if not a or not b:
        return None
    # Go writes up to nine digits of a second, which fromisoformat does not read on older Pythons
    p = lambda s: datetime.fromisoformat(s[:19])
    try:
        return int((p(b) - p(a)).total_seconds()) if a[19:].lstrip(".0123456789") == b[19:].lstrip(".0123456789") else None
    except ValueError:
        return None


def verdict(r):
    if r["passed"] == r["cases"]:
        return "right"
    if r["status"] == "timed out":
        return "too slow"
    if r["status"] != "done":
        return "no plan" if not r["subtasks"] else "not finished"
    return {"passed": "wrong, own tests pass", "failing": "wrong, own tests fail"}.get(r["tests"], "wrong, not tested")


CLASSES = ("right", "wrong, own tests pass", "wrong, own tests fail", "wrong, not tested", "not finished", "no plan", "too slow")


def summary(recs):
    """Lines for people: the share of right tasks, of passed checks, and how the others went wrong."""
    done = [r for r in recs if r["class"] != "not scored"]
    if not done:
        return ["nothing was scored"]
    n = len(done)
    right = sum(r["class"] == "right" for r in done)
    share = sum(r["passed"] / r["cases"] for r in done) / n
    out = [f"{right} of {n} tasks right ({100 * right // n}%); on average {100 * share:.0f}% of a task's checks passed; {sum(r['minutes'] for r in done) / n:.0f} minutes a task"]
    out.append("; ".join(f"{c}: {k}" for c in CLASSES if (k := sum(r["class"] == c for r in done))))
    for key in ("level", "kind", "lang"):
        vals = sorted({r[key] for r in done})
        out.append(f"by {key}: " + ", ".join(f"{v} {sum(r['class'] == 'right' for r in done if r[key] == v)}/{sum(r[key] == v for r in done)}" for v in vals))
    lost = [r for r in recs if r["class"] == "not scored"]
    if lost:
        out.append("not scored: " + "; ".join(f"{r['task']} ({r['why'][:80]})" for r in lost))
    return out


def line(r):
    if r["class"] == "not scored":
        return f"{r['task']}: not scored: {r['why']}"
    s = f"{r['task']}: {r['class']}, {r['passed']}/{r['cases']} checks, {r['minutes']} min, {r['subtasks']} subtasks, {r['attempts']} attempts, {r['fix_rounds']} fix rounds"
    return s + "".join(f"\n      {n}: {why[:160]}" for n, why in r["failed"])
