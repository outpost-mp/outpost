"""Tier tasks: real project tasks on the cluster's own models, graded by hidden checks (testing/task_grade).

Makes tasks in the standing test account (live_users.py), so the owner gets no notifications, and deletes them again. Each
takes minutes on the loaded models, about 30 of them several hours, so the tier is hand-started and works in parts:
OUTPOST_LAB_TIERS=tasks OUTPOST_LAB_ROWS=project-task-grades. OUTPOST_LAB_TASKS (comma-separated ids) limits the run to those
tasks, OUTPOST_LAB_TASK_PLANNER names the node that plans (default: Auto), OUTPOST_LAB_TASK_PARALLEL tasks run side by side
(default 3; they share the nodes, so minutes per task compare only between runs with the same number), and no task is started
after OUTPOST_LAB_TASK_MINUTES (default 90, so the last ones end within a runner's usual 3 hours); what was left out is printed as the list for the next part. Every result is written
to OUTPOST_LAB_TASK_GRADES (default task-grades.jsonl) as it comes in; read it with testing/grade_tasks.py report.
The scores are figures to compare, not a pass mark: the check fails only when a task could not be scored, and not when that is
because no node has the tools it needs.
"""
import json
import os
import sys
import threading
import time
from concurrent.futures import ThreadPoolExecutor

from . import check, Skip

sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "task_grade"))
import runner  # noqa: E402
import tasks as taskset  # noqa: E402


@check("tasks.grade", "tasks")
def grade(x):
    from .live_users import as_user
    from .live_util import need_exec, need_live
    x.need_real_model()
    need_exec(x)
    todo = taskset.load([t.strip() for t in os.environ.get("OUTPOST_LAB_TASKS", "").split(",") if t.strip()])
    planner = os.environ.get("OUTPOST_LAB_TASK_PLANNER", "").strip() or "auto"
    if planner != "auto":
        hit = [n for n in runner.nodes(x.state).values() if n["name"] == planner]
        if not hit:
            raise AssertionError(f"OUTPOST_LAB_TASK_PLANNER: no node is called {planner}")
        planner = "node:" + hit[0]["id"]
    need_live(x)  # tasks and chats load no model during the run
    r = runner.Runner(as_user(x), x, x.lab.say, planner, minutes=75)
    r.sweep()
    x.later(r.sweep, "delete the graded tasks")
    end = time.time() + 60 * float(os.environ.get("OUTPOST_LAB_TASK_MINUTES", "") or 90)
    recs, left, lock = [], [], threading.Lock()

    def one(t):
        if time.time() > end:
            left.append(t.id)
            return
        rec = r.run(t)
        with lock:
            recs.append(rec)
            with open(os.environ.get("OUTPOST_LAB_TASK_GRADES", "task-grades.jsonl"), "a", encoding="utf-8") as f:
                f.write(json.dumps(rec) + "\n")
            x.lab.say("info", runner.line(rec))
    with ThreadPoolExecutor(int(os.environ.get("OUTPOST_LAB_TASK_PARALLEL", "") or 3)) as pool:
        list(pool.map(one, todo))
    for s in runner.summary(recs):
        x.lab.say("info", s)
    if left:
        x.lab.say("info", "out of time; for the next part: OUTPOST_LAB_TASKS=" + ",".join(left))
    if recs and all(q["class"] == "not scored" for q in recs):
        raise Skip("no task could be scored: " + recs[0]["why"])
    lost = [f"{q['task']} ({q['why'][:80]})" for q in recs if q["class"] == "not scored" and not q.get("no_tool")]
    assert not lost, "not scored: " + "; ".join(lost)


LONG_TASK = os.path.join(os.path.dirname(os.path.abspath(__file__)), "fix_rounds")


@check("tasks.fix-rounds", "tasks")
def fix_rounds(x):
    """A task hard enough to need fix rounds (fix_rounds/test_ledger.py: a ledger module with strict rounding, limits and layout,
    checked by 15 tests). It fails when answers that were cut off at the length limit kept the fixing from finishing
    (PR 1222). A model that gets it right at once proves nothing, and the log says so."""
    from .live_projects import _project, _wait_task
    from .live_util import need_exec, need_live
    need_live(x)
    need_exec(x)
    pid = _project(x, "fix rounds")
    with open(os.path.join(LONG_TASK, "test_ledger.py"), encoding="utf-8") as f:
        x.ok("POST", f"/api/projects/{pid}/file", {"path": "test_ledger.py", "content": f.read()})
    prompt = (f"{x.name}: write ledger.py, a small bookkeeping module with a class Ledger and an exception LedgerError, so that "
              "every test in test_ledger.py passes. Work out the behaviour from the tests, use decimal arithmetic, and do not "
              "change the test file. Run the tests with: python3 -m unittest test_ledger")
    code, res = x.call("POST", "/api/tasks", {"prompt": prompt, "project": pid, "planner": "auto"}, timeout=120)
    assert code in (200, 201), f"POST /api/tasks returned {code}: {str(res)[:200]}"
    tid = res["id"]
    try:
        t = _wait_task(x, tid, minutes=90)
    finally:  # also when the wait ends badly: why it did is in the task's events
        t = x.ok("GET", f"/api/tasks/{tid}")
        notes = [e.get("text", "") for e in t.get("events") or [] if e.get("level") in ("warn", "error")]
        for n in notes[-8:]:
            x.lab.say("info", "  task: " + n[:200])
    cut = [n for n in notes + [t.get("error") or ""] if "ran out of room" in n or "cut off" in n]
    rounds, tests = t.get("fix_rounds") or 0, t.get("test_status") or ""
    x.lab.say("info", f"  task {t.get('status')}, tests {tests or 'not run'}, {rounds} fix round(s), {len(cut)} notes of a cut-off answer")
    good = t.get("status") == "done" and tests == "passed"
    assert good or not cut, f"answers cut off at the length limit and the task did not get there (tests {tests or 'not run'}): {cut[-1][:200]}"
    if not good:
        x.lab.say("warn", "  the model did not solve the task, but no answer was cut off: that is the model, not this check")
    elif not rounds:
        x.lab.say("warn", "  solved without a fix round, so long fixes were not tried this time")
