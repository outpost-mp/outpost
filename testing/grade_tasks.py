#!/usr/bin/env python3
"""Grades how well the cluster's own models do real project tasks: about 30 requests, each checked by hidden tests.

    python3 testing/grade_tasks.py run [--tasks a,b] [--planner NODE] [--out FILE] [--keep DIR] [--minutes 60] [--label NODE-LABEL] [--again]
    python3 testing/grade_tasks.py run --keep DIR --request-check ...       also measure the check against the request
    python3 testing/grade_tasks.py request-check DIR [--tasks a,b] [--model NAME] [--no-think] [--out FILE]
                                                              the same for tasks saved earlier with --keep
    python3 testing/grade_tasks.py request-check-report FILE [FILE ...]
    python3 testing/grade_tasks.py report FILE [FILE ...]     compare result files, task by task
    python3 testing/grade_tasks.py list

Needs OUTPOST_LAB_URL, OUTPOST_LAB_TOKEN and OUTPOST_LAB_FINGERPRINT, as testing/lab_smoke.py. Results go to --out (default
task-grades.jsonl), one line per task as it ends; a run started again with the same file goes on where it stopped (--again
runs everything once more). --label is a NODE label as on the Nodes page, not a name for the run: only nodes that carry it do
the work, and nothing starts when no online node has it. --keep saves each task and its files for a closer look.
--request-check measures a check that Outpost does not have yet (testing/task_grade/request_check.py): it changes no result,
uses only models that are loaded, and writes to --out of its own command or DIR/request-checks.jsonl. The set, the checks and
how to add a task: testing/task_grade/README.md.
"""
import json
import os
import re
import sys
import urllib.error
import urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path[:0] = [HERE, os.path.join(HERE, "task_grade")]
import prompt_eval  # noqa: E402  (setup(): address, token and pinned certificate)
import request_check  # noqa: E402
import runner  # noqa: E402
import tasks as taskset  # noqa: E402


class Http:
    def __init__(self, base, token, ctx):
        self.base, self.token, self.ctx = base, token, ctx

    def raw(self, method, path, body=None, timeout=60, data=None, ctype="application/json"):
        if data is None and body is not None:
            data = json.dumps(body).encode()
        req = urllib.request.Request(self.base + path, data=data, method=method, headers={"Authorization": "Bearer " + self.token})
        if data is not None:
            req.add_header("Content-Type", ctype)
        try:
            with urllib.request.urlopen(req, timeout=timeout, context=self.ctx) as r:
                return r.status, r.headers.get("Content-Type", ""), r.read()
        except urllib.error.HTTPError as e:
            return e.code, "", e.read()
        except (urllib.error.URLError, OSError) as e:
            return 0, "", json.dumps({"error": str(e)}).encode()

    def call(self, method, path, body=None, timeout=60):
        code, _, raw = self.raw(method, path, body, timeout)
        try:
            return code, json.loads(raw or b"null")
        except ValueError:
            return code, None


def read(path):
    if not os.path.exists(path):
        return []
    with open(path, encoding="utf-8") as f:
        return [json.loads(line) for line in f if line.strip()]


def latest(recs):
    """The last record of each task; a task that was not scored gives way to an earlier score."""
    out = {}
    for r in recs:
        if r["class"] != "not scored" or r["task"] not in out:
            out[r["task"]] = r
    return out


def report(paths):
    sets = [latest(read(p)) for p in paths]
    for p, s in zip(paths, sets):
        print(f"== {p}\n   " + "\n   ".join(runner.summary(list(s.values()))))
        print("   planner and workers: " + ", ".join(sorted({m for r in s.values() for m in [r.get("planner", ""), *r.get("models", [])] if m})))
        print("   builds: " + ", ".join(sorted({n for r in s.values() for n in [f"controller {r['controller']}", *r.get("nodes", [])]})))
    names = sorted({t for s in sets for t in s})
    print()
    for t in names:
        row = [f"{r['class']} {r.get('passed', 0)}/{r.get('cases', 0)}" if (r := s.get(t)) else "-" for s in sets]
        print(f"{t:22} " + " | ".join(f"{c:32}" for c in row).rstrip())
    return 0


def check_kept(checker, t, folder, out, say):
    """Measures the check on a task saved in folder, and writes the record to out."""
    planner = ""
    try:
        with open(os.path.join(folder, t.id + ".json"), encoding="utf-8") as f:
            planner = (json.load(f).get("planner") or "").removeprefix("node:")
    except (OSError, ValueError):
        pass  # only the .zip is needed
    try:
        with open(os.path.join(folder, t.id + ".zip"), "rb") as f:
            z = f.read()
    except OSError as e:
        rec = {"task": t.id, "error": str(e)}
    else:
        rec = checker.check(t, z, planner)
    with open(out, "a", encoding="utf-8") as f:
        f.write(json.dumps(rec) + "\n")
    say("info", "request check: " + request_check.line(rec))
    return rec


def main(argv):
    opt = lambda name, default="": argv[argv.index(name) + 1] if name in argv and argv.index(name) + 1 < len(argv) else default
    if argv[:1] == ["report"] and len(argv) > 1:
        return report(argv[1:])
    if argv[:1] == ["list"]:
        for t in taskset.load():
            print(f"{t.id:22} {t.lang:11} {t.kind:9} {t.level:7} {t.prompt.splitlines()[0][:90]}")
        return 0
    if argv[:1] == ["request-check-report"] and len(argv) > 1:
        recs = [r for p in argv[1:] for r in read(p)]
        for m in sorted({(r.get("model", "-"), r.get("think", True)) for r in recs}):
            some = [r for r in recs if (r.get("model", "-"), r.get("think", True)) == m]
            print("\n".join([f"== {m[0]}{'' if m[1] else ', without thinking'}", *map(request_check.line, some), *request_check.summary(some), ""]))
        return 0
    if argv[:1] != ["run"] and not (argv[:1] == ["request-check"] and len(argv) > 1 and os.path.isdir(argv[1])) or "--request-check" in argv and not opt("--keep"):
        print(__doc__, file=sys.stderr)
        return 2
    base, token, ctx = prompt_eval.setup()
    api, say, out = Http(base, token, ctx), lambda level, s: print(f"[{level}] {s}", flush=True), opt("--out", "task-grades.jsonl")
    only = [x for x in opt("--tasks").split(",") if x]
    if argv[0] == "request-check":
        r, out = runner.Runner(api, api, say), opt("--out", os.path.join(argv[1], "request-checks.jsonl"))
        checker = request_check.Checker(r, opt("--model"), "--no-think" not in argv)
        there = [t for t in taskset.load(only) if os.path.exists(os.path.join(argv[1], t.id + ".zip"))]
        print("\n" + "\n".join(request_check.summary([check_kept(checker, t, argv[1], out, say) for t in there])))
        return 0
    planner, label = opt("--planner", "auto"), re.sub("[ _]", "-", opt("--label").strip().lower())  # as Outpost writes labels
    ns = runner.nodes(api.call("GET", "/api/state")[1] or {}) if planner != "auto" or label else {}
    if label and (wrong := runner.label_problem(ns, label)):  # every task would wait for such a node until its time is up
        print(wrong, file=sys.stderr)
        return 2
    if planner != "auto":
        hit = [n["id"] for n in ns.values() if n["name"] == planner]
        if not hit:
            print(f"no node is called {planner}", file=sys.stderr)
            return 2
        planner = "node:" + hit[0]
    r = runner.Runner(api, api, say, planner, int(opt("--minutes", "60")), opt("--keep"), label=label)
    r.sweep()
    done = {} if "--again" in argv else {k: v for k, v in latest(read(out)).items() if v["class"] != "not scored"}
    recs, checks, checker = [], [], request_check.Checker(r, opt("--model"), "--no-think" not in argv) if "--request-check" in argv else None
    for t in taskset.load(only):
        if t.id in done:
            recs.append(done[t.id])
            continue
        rec = r.run(t)
        recs.append(rec)
        with open(out, "a", encoding="utf-8") as f:
            f.write(json.dumps(rec) + "\n")
        say("info", runner.line(rec))
        if checker and rec["class"] != "not scored":  # after the score is written: it cannot be lost here
            checks.append(check_kept(checker, t, opt("--keep"), os.path.join(opt("--keep"), "request-checks.jsonl"), say))
    if checks:
        print("\nThe check against the request:\n" + "\n".join(request_check.summary(checks)))
    print("\n" + "\n".join(runner.summary(recs)))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
