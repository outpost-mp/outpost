"""Checks the task set itself, without a model: every reference answer must pass all of its hidden checks, and the starting
files (or an empty project) must fail at least one. Tasks whose tools (node, go, uv) are missing here are skipped.

    python3 testing/task_grade/selftest.py [task ...]
"""
import json
import os
import shutil
import subprocess
import sys
import tempfile
from concurrent.futures import ThreadPoolExecutor

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import tasks  # noqa: E402


def grade(files, check):
    d = tempfile.mkdtemp(prefix="taskgrade-")
    try:
        with open(os.path.join(d, "grade.py"), "w", encoding="utf-8") as f:
            f.write(tasks.grade_script(tasks.zip_files(files), check))
        r = subprocess.run([sys.executable, "grade.py"], cwd=d, capture_output=True, text=True, timeout=900)
        lines = [l for l in r.stdout.splitlines() if l.startswith("GRADE ")]
        if not lines:
            return {"error": (r.stderr or r.stdout)[-400:], "cases": []}
        return json.loads(lines[-1][6:])
    finally:
        shutil.rmtree(d, ignore_errors=True)


def problems(t):
    out = []
    g = grade(t.reference(), t.check)
    if g.get("error"):
        return [f"{t.id}: {g['error']}"]
    out += [f"{t.id}: the reference answer fails {n!r}: {why}" for n, ok, why in g["cases"] if not ok]
    b = grade(t.seed, t.check)
    if b.get("error"):
        out.append(f"{t.id}: {b['error']}")
    elif all(ok for _, ok, _ in b["cases"]):
        out.append(f"{t.id}: the unchanged starting files already pass")
    if len(g["cases"]) < 4:
        out.append(f"{t.id}: only {len(g['cases'])} cases")
    return out


def main(only):
    bad, skipped, todo = [], [], []
    for t in tasks.load(only):
        miss = [n for n in t.needs if not shutil.which(n)]
        if miss:
            skipped.append(f"{t.id} (no {', '.join(miss)})")
            continue
        todo.append(t)
    with ThreadPoolExecutor(os.cpu_count() or 2) as pool:
        for t, p in zip(todo, pool.map(problems, todo)):
            print(("FAIL " if p else "ok   ") + t.id, flush=True)
            bad += p
    for b in bad:
        print(b)
    if skipped:
        print("skipped: " + ", ".join(skipped))
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
